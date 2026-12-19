# R01 상태 조회의 선택적 HTTP 인증

**상태** 채택 · [ADR 0008](../adr/0008-status-http-authentication.md)

**대상** [Issue #56](https://github.com/OZAM0415/Orchestrator/issues/56) · [첫 번째 릴리스 R01](../roadmap/first-release.md#r01--manager와-agent-상태-조회)

[README](../../README.md#상태-조회)와 [통신 계약](communication-contract.md#상태-조회)에 실행 방법과 HTTP 응답을 정리한다. 이 결정은 R01 상태 조회에만 적용한다.

[구조](#구현-구조) · [설정](#설정과-자격-증명) · [노출 정책](#네트워크-노출-정책) · [실행 예시](#실행-예시) · [비교 근거](#오픈소스-비교와-적용-근거) · [전환](#배포-전환) · [검증](#테스트와-완료-조건) · [Issue 변경안](#issue-56-변경안)

## 동작 변경

인증정보를 준비하지 않아도 로컬에서 Agent와 Manager를 실행해 실제 HTTP 상태를 조회한다. 정상 기동한 서비스는 항상 자신의 상태 경로를 등록한다. 외부 노출 여부와 인증 방식을 기동 시 검증하고, 요청 처리 중에는 확정한 방식을 바꾸지 않는다.

| 입력 또는 동작 | 초기 R01 작업본 | ADR 0008 |
| --- | --- | --- |
| 루프백, 관련 설정 전무 | `/healthz`만 등록. 상태 경로 404 | `none`으로 두 상태 경로 사용 가능 |
| Manager에 URL 또는 기한만 설정 | 두 토큰이 없어 기동 실패 | 루프백 기본값과 동일한 노출 정책에서 독립 설정 가능 |
| 서비스별 유효한 토큰만 제공 | Bearer 자동 활성화 | 방식 누락을 기동 오류로 보고 `bearer` 명시 요구 |
| 비루프백 수신 주소, 나머지 미설정 | 생존 확인만 외부에 노출 | 기동 거절. 기존 구성이 자동으로 상태 정보를 공개하지 않도록 함 |
| `/healthz` | 인증 없이 생존 확인 | 동일. 정상 기동한 프로세스에서만 제공 |
| 상태 조회 결과 | Agent 6개 필드와 Worker별 오류 | [기존 상태·오류 계약](communication-contract.md#manager-응답) 유지 |

### 전환 전 코드 분석

아래는 `feat/56-manager-agent-status`의 `f281d3e` 위에 작성된 초기 R01 구현에서 확인한 문제다. 링크는 전환 후 해당 책임을 담당하는 파일로 연결한다.

| 관찰한 지점 | 초기 구현의 제약 |
| --- | --- |
| [Manager 설정](../../cmd/manager/config.go) · [Agent 설정](../../cmd/agent/config.go) | `loadEnvironment`가 토큰 존재로 활성화를 추론한다. Manager는 네 변수 모두 없으면 URL·기한을 채우기 전에 반환한다. `validate`는 토큰이 없으면 빈 수신 주소를 허용한다. 두 지점 모두 토큰 유무에 의존했다. |
| [Manager 기동](../../cmd/manager/main.go) · [Agent 기동](../../cmd/agent/main.go) | `run`이 토큰이 있을 때만 각각 `AgentClient`와 `StatusProvider`를 만든다. 라우트만 항상 등록하면 필요한 객체가 빠진다. |
| [Manager 라우터](../../internal/manager/handler.go) · [Agent 라우터](../../internal/agent/handler.go) | 두 `NewHandler`가 `token != ""` 조건 안에서 `RequireBearer`와 경로를 함께 등록한다. 인증 방식과 API 제공 여부가 결합되어 있다. |
| [공통 HTTP](../../internal/httpauth/bearer.go) | 토큰 문법, 수신 검증, 401 응답, `no-store`와 루프백 주소 판정이 한 파일에 있다. 캐시와 주소 정책은 무인증에도 필요하다. |
| [Agent 클라이언트](../../internal/manager/agent_client.go) | `NewAgentClient`가 Bearer 토큰을 요구하고 `Status`가 Authorization을 직접 만든다. `statusURL`은 모든 비루프백 HTTP를 거절한다. 인증 방식별 발송 동작과 목적지 검증을 분리해야 한다. |

## 구현 구조

프로세스마다 방식 하나를 기동 시 선택한다. Manager는 같은 방식으로 **Manager 수신용**과 **Agent 송신용** 정책을 각각 만든다. 두 Bearer 토큰은 서로 달라야 한다. Agent는 자기 서비스 수신 정책만 만든다. Manager의 수신 인증을 끄고 보호된 Agent를 대신 호출하는 혼합 모드는 제공하지 않는다.

`internal/httpauth`는 Go 표준 라이브러리만 사용한다. 구성은 `cmd`, 수신 인증과 송신 자격은 `httpauth`, 주소 판정과 HTTP 전송은 기존 네트워크 계층, 상태 계산과 응답 해석은 기존 서비스가 담당한다. 기동할 때만 필요한 CLI와 환경변수 처리는 [cmd/internal/serviceconfig](../../cmd/internal/serviceconfig/options.go)에서 공유한다. Go의 internal 규칙에 따라 일반 서비스 패키지가 이 설정 도우미에 의존할 수 없다.

```mermaid
flowchart TD
    CM["cmd/manager · 최종 설정과 조립"] --> M["manager.NewHandler"]
    CM --> C["manager.AgentClient"]
    CA["cmd/agent · 최종 설정과 조립"] --> A["agent.NewHandler"]
    CM --> CFG["cmd/internal/serviceconfig"]
    CA --> CFG
    CFG --> H["internal/httpauth"]
    CM --> H
    CA --> H
    M --> SR["httpserver.StatusRoute"]
    A --> SR
    SR -->|수신 정책| H
    SR -->|거절 응답 작성| R["internal/httpresponse"]
    R --> L["Go 표준 라이브러리"]
    C -->|송신 정책| H
    M -->|StatusClient| C
    C -->|HTTP| A
    C --> S["agentapi.Status"]
    A --> P["agent.StatusProvider"]
    P --> S
    S --> D["domain.AgentInstanceID"]
    H --> L
```

그림의 HTTP 화살표는 프로세스 간 호출이다. 운영 Go 코드에서 Manager가 Agent 구현을 import하지 않는다. 두 `cmd`는 기존 `httpserver.Serve` 및 `logging`을 계속 사용한다. `httpauth`에는 서비스·Core Domain·Store 의존성, 환경변수 조회, 사용자 인가 로직을 두지 않는다.

### Go 계약

기동부와 서비스 사이에 다음 계약을 사용한다.

```go
// internal/httpauth
type Mode string

const (
    None   Mode = "none"
    Bearer Mode = "bearer"
)

func ParseMode(value string) (Mode, error)
func NewInbound(mode Mode, token string) (Inbound, error)
func NewOutbound(mode Mode, token string) (Outbound, error)
func (p Inbound) Mode() Mode
type RejectFunc func(w http.ResponseWriter, r *http.Request, status int, code, message string)
func (p Inbound) Wrap(next http.Handler, reject RejectFunc) (http.Handler, error)
func (p Outbound) Mode() Mode
func (p Outbound) Apply(req *http.Request) error
```

- `Inbound`와 `Outbound`는 비공개 필드로 구성한 불변 값이다. 생성 함수는 지원 방식과 자격 조합을 검사하고 정적 `switch`로 각 동작을 선택한다. `None`은 유효한 명시적 값이다. 빈 `Mode`, 영값 정책, 누락된 의존성은 오류다. 영값으로 라우트 보호를 생략할 수 없다.
- `Inbound`는 현재 Bearer 검증에 필요한 고정 길이 해시만 보관한다. `Wrap`은 업무 처리기와 거절 응답 함수를 모두 요구한다. [StatusRoute](../../internal/httpserver/status.go)가 `RejectFunc`를 전달한다. 거절 시 인증 모듈은 필요한 챌린지를 설정하고 지정한 공개 값으로 함수를 한 번 호출한다. 응답 쓰기 실패와 관계없이 다음 처리기를 호출하지 않는다. [응답 작성과 로그](error-handling.md#http-응답-작성-경계)는 HTTP 경계가 맡는다.
- `Outbound`는 송신에 필요한 Agent용 자격만 보관한다. `Apply`가 호출마다 새로 만든 요청의 헤더를 구성한다. 입력 검증 실패 시 전송하지 않는다.
- `Mode()`는 주소 정책이 실제 사용할 인증 방식과 일치하게 한다. 별도의 `authEnabled` 플래그를 두지 않는다. 생성 직후 검증하고 `NewAgentClient`는 유효하지 않은 정책을 생성 시점에 다시 거절한다.
- 기존 `http.Handler`, `http.RoundTripper`, `manager.StatusClient`와 `agent.AvailabilitySource`로 필요한 교체 지점이 충분하다. 수신·송신을 모두 구현해야 하는 공통 Provider 인터페이스, 런타임 등록소, 외부 인증 서버는 두지 않는다. 새 인증 방식이 들어오면 먼저 패키지 내부의 작은 함수로 동작을 분리한다.

```go
// internal/manager
func NewHandler(in httpauth.Inbound, client StatusClient, logger *slog.Logger, remoteListen bool) (http.Handler, error)
func NewAgentClient(origin string, timeout time.Duration, out httpauth.Outbound,
    authExplicit bool) (*AgentClient, error)

// internal/agent
func NewHandler(in httpauth.Inbound, provider *StatusProvider, logger *slog.Logger, remoteListen bool) (http.Handler, error)
```

기동 시 핸들러 구성 오류를 반환하게 바꾸면 의존성이 빠진 상태로 포트를 열지 않아도 된다. nil 공급자는 구성 오류로 분리하고, 생성된 공급자가 잘못된 가용량을 보고하면 기존의 안전한 500 응답을 유지한다. [NewStatusProvider(nil)](../../internal/agent/status.go)은 실행기 미연결을 표현하는 유효한 공급자를 생성하며 조회 결과는 `NOT_READY`다. `StatusClient`에 타입이 있는 nil 포인터를 전달하지 않도록 기동부에서 구체 생성자 결과를 먼저 확인한다. `StatusProvider`와 `AgentClient`의 수명은 프로세스 단위이며 요청별로 새 토큰이나 새 ID를 만들지 않는다.

### 요청 처리

```mermaid
sequenceDiagram
    participant U as 호출자
    participant M as Manager 수신 정책
    participant W as Workers Handler
    participant C as AgentClient
    participant A as Agent 수신 정책
    participant P as StatusProvider
    U->>M: GET /v1/workers
    alt 수신 정책 위반
        M-->>U: 400 또는 401, 하위 호출 없음
    else 수신 정책 통과
        M->>W: 검증된 HTTP 요청
        W->>C: Status 요청 Context
        C->>C: 전용 요청 생성 후 Outbound.Apply
        alt 송신 정책 적용 실패
            C-->>W: 내부 오류, 전송 없음
            W-->>U: 500
        else 전송 가능
            C->>A: GET /v1/status
            alt Agent 수신 거절
                A-->>C: 400 또는 401
                C-->>W: AgentError
                W-->>U: 200, status null, error_code
            else Agent 수신 허용
                A->>P: Status
                P-->>A: 현재 관찰
                A-->>C: 200 JSON
                C-->>W: 검증한 상태
                W-->>U: 200 workers
            end
        end
    end
```

1. `/healthz`를 인증 경로 밖에 등록한다. 두 상태 경로는 `GET` 패턴으로 항상 등록한다. HEAD는 동일한 정책을 거치고 서버가 본문을 생략한다. 인증 정책을 감싼 핸들러가 GET·HEAD의 성공과 오류 응답에 `Cache-Control: no-store`를 설정한다. 다른 메서드에 대해 `ServeMux`가 직접 반환하는 405는 이 핸들러를 거치지 않는다.
2. `none`에서는 자격이나 사용자 신원을 요구하지 않는다. 다만 상태 경로에 `Authorization`이 하나라도 있으면 빈 값·중복을 포함해 400 `UNEXPECTED_AUTHORIZATION`으로 거절한다. 인증이 적용된 줄 알고 보낸 요청이 조용히 성공하는 일을 줄인다. 헤더를 무시하면 호환성은 좋지만 잘못된 배포를 발견하기 어렵다. 400에는 Bearer challenge를 붙이지 않는다.
3. `bearer`는 기존 헤더 1개, Scheme과 공백 처리, 토큰 대소문자 구분, SHA-256과 `subtle.ConstantTimeCompare` 검사를 재사용한다. 실패 시 현행 401 `UNAUTHORIZED` 및 `WWW-Authenticate: Bearer`를 유지한다. 거절된 요청은 Agent 호출이나 상태 공급자 읽기 전에 끝난다.
4. Manager는 검증된 단일 목적지에 `http.NewRequestWithContext`로 새 GET을 만든다. 호출자 헤더·쿼리·쿠키를 복사하지 않는다. 새 요청에 이미 Authorization이 있으면 내부 조립 오류다. `none`은 자격을 추가하지 않고 `bearer`만 Agent 전용 헤더를 한 번 설정한다. `Apply`는 URL, Host, Context, Transport를 바꾸지 않는다. 전송 직전까지 이 요청의 소유자는 AgentClient다.
5. 기존 `RoundTrip`, 프록시·리다이렉트 금지, TLS 검증, TCP·TLS 및 전체 조회 기한, 본문 16 KiB 제한, 응답 닫기, 유휴 연결 정리와 취소 전파를 유지한다. `agentapi.DecodeStatus`와 Worker 오류 분류를 재사용한다. 인증 실패 시 다른 방식으로 재전송하지 않는다.

| Manager 방식 | Agent 방식 | Manager 수신을 통과한 뒤의 결과 |
| --- | --- | --- |
| none | none | 자격 없는 GET. 정상 상태 또는 기존 Worker 오류 |
| bearer | bearer | Agent 토큰만 송신. 유효하면 정상 조회, 틀리면 `AGENT_AUTH_FAILED` |
| none | bearer | Agent 401 → `AGENT_AUTH_FAILED` |
| bearer | none | 새 Agent가 예상하지 않은 헤더를 400으로 거절 → `AGENT_HTTP_ERROR` |

마지막 두 행 모두 Manager HTTP 200, `reachable=true`, `status=null`이다. 두 프로세스가 서로의 설정을 기동 시 확인하지 않는다. 이 표는 양쪽이 채택된 계약을 구현한 경우에 적용한다. 프록시가 헤더를 제거하거나 구버전이 다른 정책으로 응답하는 경우도 있어 HTTP 200만으로 상대의 인증 정책을 증명할 수 없다.

## 설정과 자격 증명

### 설정 표

[ADR 0005](../adr/0005-configuration-policy.md)의 우선순위는 **명시적 CLI > 환경변수 > YAML > 기본값**이다. 현재 YAML 파일은 읽지 않는다. 현재 `-listen`, `-log-level`, `-log-format`과 서비스별 기본 수신 주소를 유지한다.

| CLI | 환경변수 | 적용 대상 | 기본값 |
| --- | --- | --- | --- |
| `-auth` | `ORCHESTRATOR_AUTH` | 두 프로세스에서 각각 로드 | `none` |
| `-agent-url` | `ORCHESTRATOR_AGENT_URL` | Manager | `http://127.0.0.1:8091` |
| `-agent-timeout` | `ORCHESTRATOR_AGENT_TIMEOUT` | Manager | `2s` |
| `-manager-token-file` (파일 경로) | `ORCHESTRATOR_MANAGER_TOKEN` 또는 `ORCHESTRATOR_MANAGER_TOKEN_FILE` | Manager 수신 | 없음 |
| `-agent-token-file` (파일 경로) | `ORCHESTRATOR_AGENT_TOKEN` 또는 `ORCHESTRATOR_AGENT_TOKEN_FILE` | Manager 송신, Agent 수신 | 없음 |

`ORCHESTRATOR_AUTH`는 프로세스별 환경에 설정한다. Agent는 Manager 전용 옵션과 비밀을 읽지 않는다. 배포 시 Agent에 Manager 비밀을 주입하지 않는다. 비밀 아닌 URL과 기한은 CLI로 임시 변경할 수 있게 한다. URL에 사용자 정보나 토큰을 넣으면 거절하더라도 프로세스 인수에 이미 노출될 수 있어 입력 자체를 금지한다.

### 로딩과 검증 순서

1. `parseConfig`가 `flag.FlagSet`으로 CLI를 읽는다. 도움말은 환경변수·파일 접근 전에 종료한다. [Option.Bind](../../cmd/internal/serviceconfig/options.go)는 [FlagSet.Func](https://pkg.go.dev/flag#FlagSet.Func)로 지정 여부와 원문을 따로 기록한다. 미지정 CLI 값은 환경변수를 덮어쓰지 않는다.
2. Go 플래그 파서는 첫 위치 인수나 `--`에서 멈춘다. 예를 들어 `./manager ignored -auth=bearer`가 무인증으로 기동하지 않도록 남은 인수와 새 인증·파일 경로·Agent URL·기한 플래그의 중복 지정은 CLI 문법 오류로 거절한다. 기존 `-listen`의 유효한 반복은 마지막 값이 우선한다. `-listen -auth=bearer -listen=127.0.0.1:8080`처럼 다음 옵션이 앞 플래그의 값으로 소비되지 않게 `missingValue`가 분리된 값의 선두 하이픈을 거절한다.
3. `loadEnvironment`는 [os.LookupEnv](https://pkg.go.dev/os#LookupEnv)로 명시적인 빈 값과 미설정을 구분한다. 항목별 승자와 출처를 보존한다. 최종 선택된 원시 값만 의미 검증한다. 예를 들어 CLI `-agent-timeout=1s`는 잘못된 하위 환경값보다 우선하며, 명시적 `-auth=`는 환경변수로 되돌리지 않는다. 인증 방식은 정확히 `none`과 `bearer`를 받는다. CLI 파일 경로는 같은 자격의 파일 경로 환경변수보다 우선한다. 경로와 원문은 서로 다른 설정 항목이므로 동시에 지정할 수 없다.
4. `none`은 해당 서비스가 읽는 자격 변수가 하나라도 **존재**하면 실패한다. 빈 값과 파일 경로도 포함한다. `bearer`는 자격별로 한 공급원만 있어야 한다. Manager는 두 자격을 모두 확보한 뒤 실제 값의 동일 여부까지 검사한다. Agent는 Agent 자격 하나만 필요하다. 방식을 토큰 존재로 유추하지 않는다.
5. 기본값을 포함한 수신 주소, Agent 원점과 양의 `time.Duration`을 검증한다. 빈 주소는 거절한다. Manager 기동부는 검증된 단일 방식에서 두 정책을 만들고 명시 여부를 따로 유지한다. `statusURL(origin)`이 주소를 검사하고 정규화한다. `NewAgentClient`가 그 결과를 바탕으로 송신 방식과 명시 여부를 검사한다. 모든 의존성과 라우터를 준비한 뒤에만 수신을 시작한다.
6. 도움말·정상 종료 0, CLI 문법 오류 2, 유효성·자격 파일·기동 오류 1을 유지한다. 새 플래그는 문자열로 수집해 최종 설정에서 의미를 검사한다. `flag.FlagSet`이 잘못된 이름이나 값을 그대로 출력할 수 있으므로 파싱 진단은 내부에서 받아 폐기한다. 도움말과 오류 시 사용법은 등록한 고정 설명과 기본값으로 한 번만 출력한다. 문법 오류 메시지는 고정 문구만 사용한다. 알 수 없는 옵션명, 잔여 인수와 파서의 오류 원문은 출력하지 않는다.

| 유효 입력 예 | 기대 판정 |
| --- | --- |
| 관련 설정 전무 | 기본 수신 주소와 기본 Agent URL·2초를 사용하여 `none` 기동 |
| `ORCHESTRATOR_AUTH=bearer`, CLI `-auth=none`, 자격 없음 | 명시적 CLI 우선. 루프백 `none` 허용 |
| 위와 같으나 자격 존재 | `none`과 자격 충돌로 실패 |
| `-auth=bearer`와 빈 토큰 또는 파일 읽기 오류 | 실패. 다른 공급원으로 전환 금지 |
| Manager에 URL·기한만 유효하게 지정 | 기본 `none`. 원격 목적지라면 아래 추가 조건 적용 |
| Agent Token만 있는 Manager 또는 같은 토큰 둘 | 실패 |
| CLI로 토큰 파일 경로를 지정하고 같은 자격의 원문 환경변수도 설정 | 공급원 충돌로 실패 |

### 비밀 공급 방식

| 방식 | 장점 | 한계와 제안 |
| --- | --- | --- |
| 기존 토큰 환경변수 | 로컬에서 추가 파일 없이 사용 | 프로세스 환경·진단 도구와 자식 프로세스에 노출될 수 있다. 격리된 개발용으로 유지 |
| 토큰 파일 경로 CLI 또는 환경변수 | 경로만 전달하고 비밀 원문은 파일에 둔다 | 파일 권한·마운트와 교체 절차가 필요하다. 분산 테스트와 운영 준비에 권장 |
| 컨테이너 Secret | 서비스마다 필요한 파일만 마운트할 수 있다 | 동일한 파일 로더를 사용한다. 실제 Secret 생성·배포는 별도 운영 작업이다. [Docker Compose 공식 문서](https://docs.docker.com/compose/how-tos/use-secrets/) |

- `*_TOKEN`과 `*_TOKEN_FILE`은 서로 다른 공급원이다. 둘을 동시에 지정하면 값이 같거나 하나가 비어 있어도 실패한다. `none`에서는 파일을 열 필요도 없다.
- 파일 입력은 신뢰하는 배포자가 관리하는 읽기 전용 절대 경로의 일반 파일로 제한한다. 최종 심볼릭 링크·디렉터리·FIFO를 거절하고 연 파일의 종류와 일치를 다시 확인한다. 경로를 제3자가 바꾸지 못하게 관리한다. 소유 계정에만 읽기를 허용하는 권한을 권장한다. 배포 환경의 Secret 마운트 형식과 접근 권한은 별도 검증한다.
- 기동 시 한 번 읽고 즉시 닫는다. 파일 상한은 마지막 줄 끝을 포함해 16 KiB이며 초과 판정에 한 바이트만 더 읽는다. 파일 끝의 LF 또는 CRLF 한 번만 제거한다. 공백·여러 줄·빈 값은 거절한다. 직접 환경값은 줄 끝을 제거하지 않는다. 기존 `ValidBearerToken` 문법을 공통 적용한다. 변경 반영에는 재기동이 필요하다.
- 설정 전체, 인수 목록, 요청 헤더, 파일 경로·내용, 토큰 일부나 해시를 로그에 남기지 않는다. 일반 환경변수에 비밀을 넣으면 권한 있는 환경 조회에서 숨길 수 없으므로 프로세스 환경 노출까지 막아야 하는 환경은 파일 공급만 쓴다. 실제 토큰과 Secret 원본 파일을 저장소에 추가하지 않는다.

## 네트워크 노출 정책

두 프로세스의 설정은 독립적이다. 한 프로세스에서 명시한 방식은 그 프로세스의 수신과 송신에 함께 적용된다. 운영 배포에는 별도의 보안 검토가 필요하다.

| 방향 | 기본 none | 명시적 none | bearer |
| --- | --- | --- | --- |
| 루프백 평문 수신·송신 | 허용 | 허용 | 기존 개발·테스트 범위 허용 |
| 비루프백 평문 수신·송신 | 기동 거절 | 허용하고 방향별 경고 | 항상 거절 |
| HTTPS 송신 | 루프백 IP만 허용 | 원격이면 경고 | 인증서·호스트명 검증 후 허용 |

- 기동부는 `-auth=none` 또는 `ORCHESTRATOR_AUTH=none`의 명시 여부를 최종 방식과 함께 전달한다. 추가 허용 플래그가 없다. 빈 수신 주소, 호스트가 빠진 `:8080`, IP와 `localhost` 외의 수신 호스트는 거절한다. 와일드카드 수신은 비루프백이다. 평문 `localhost`는 `127.0.0.1`로 고정한다.
- 루프백 무인증 상태 경로는 [Go Request.Host](https://pkg.go.dev/net/http#Request)의 호스트가 루프백 IP 또는 `localhost`인지 검사한다. 포트는 선택적이다. 잘못된 Host는 400 `INVALID_HOST`로 거절한다. DNS·Forwarded 헤더를 근거로 예외를 늘리지 않는다. 이 검사는 DNS 재바인딩 위험을 줄인다. Health, Bearer 경로와 비루프백 수신에서 사용하는 Compose 별칭에는 이 제한을 적용하지 않는다.
- Agent 주소는 운영자가 지정한 HTTP(S) 원점 하나다. 루프백 IP와 고정한 평문 `localhost` 외 DNS 이름은 원격으로 분류한다. HTTPS는 인증서 검증에 쓸 이름을 보존한다. 사용자 정보·하위 경로·쿼리·프래그먼트·잘못된 포트는 거절한다. 실제 전송 경로는 `/v1/status`로 고정한다.
- 수신 주소와 Agent URL을 검증할 때 얻은 원격 여부로 각각 한 번씩 `auth.unauthenticated_remote`를 WARN으로 기록한다. 이벤트와 서비스·방향·방식을 기록한다. `-log-level=error`는 WARN을 숨긴다. 루프백은 다른 로컬 프로세스도 접근할 수 있다. 외부에 Manager를 열면 Agent 정보까지 노출된다. 평문 응답 변조와 요청 증폭 위험이 있어 격리망과 방화벽은 운영자가 확인해야 한다.
- [RFC 6750](https://www.rfc-editor.org/rfc/rfc6750.html#section-5.3)의 Bearer 보호 요구를 고려해 평문 루프백은 개발 예외로 제한한다. 현재 서버는 평문만 수신한다. 운영에서는 인증과 HTTPS가 필요하며 프록시, TLS 종료와 신뢰 경계를 별도 결정한다.

### 실행 예시

저장소 루트에서 두 실행 파일을 빈 임시 디렉터리에 만든 뒤 그 디렉터리에서 각 서비스를 별도 터미널로 실행한다. 다음 명령의 마지막 줄에서 경로를 확인할 수 있다.

```bash
bin_dir=$(mktemp -d) &&
  go build -o "$bin_dir/" ./cmd/manager ./cmd/agent &&
  printf '%s\n' "$bin_dir"
```

관련 환경변수를 설정하지 않은 상태에서는 아래와 같이 조회한다.

```bash
./agent
./manager

curl -q --noproxy '*' -fsS http://127.0.0.1:8091/v1/status
curl -q --noproxy '*' -fsS http://127.0.0.1:8080/v1/workers
```

로컬에서 방식을 명시하거나 Manager 기한을 바꿀 수도 있다.

```bash
./agent -auth=none
./manager -auth=none -agent-url=http://127.0.0.1:8091 -agent-timeout=750ms
```

Bearer 예시는 각 프로세스에 필요한 비밀이 파일로 준비돼 있다고 가정한다. Manager와 Agent에 마운트된 Agent 키의 내용은 같아야 한다. Manager 키는 Manager와 허가된 호출자만 읽을 수 있어야 한다.

```bash
# Agent
ORCHESTRATOR_AGENT_TOKEN_FILE=/run/secrets/agent_token ./agent -auth=bearer

# Manager
ORCHESTRATOR_MANAGER_TOKEN_FILE=/run/secrets/manager_token \
ORCHESTRATOR_AGENT_TOKEN_FILE=/run/secrets/agent_token ./manager -auth=bearer
```

동일한 파일을 CLI 경로로 지정할 수 있다.

```bash
./agent -auth=bearer -agent-token-file=/run/secrets/agent_token
./manager -auth=bearer -manager-token-file=/run/secrets/manager_token \
  -agent-token-file=/run/secrets/agent_token
```

`ORCHESTRATOR_AUTH=bearer`로도 선택할 수 있다. 호출자는 [현행 Bearer 호출 예시](../../README.md#상태-조회)처럼 Manager 전용 토큰을 헤더로 보낸다.

격리된 Compose 네트워크에서 두 컨테이너가 비루프백 주소로 요청을 받는 경우 아래처럼 각 서비스에서 무인증을 명시한다. 호스트 공개 포트는 필요하지 않다.

```bash
./agent -listen=0.0.0.0:8091 -auth=none
./manager -listen=0.0.0.0:8080 -auth=none -agent-url=http://agent:8091
```

단일 호스트의 두 프로세스는 기본 루프백을 쓴다. 다중 VM은 격리된 테스트망과 명시적 설정이 확인된 경우에만 이 예외를 검토한다. 공용·운영망에서는 사용하지 않는다. 이 예시는 배포 파일 변경이나 실환경 검증을 의미하지 않는다.

## 오픈소스 비교와 적용 근거

공식 문서와 아래 릴리스 태그의 코드를 대조했다. 각 행의 기본값은 명시한 통신 구간에 한정한다. 제품을 설치하거나 실행한 결과는 포함하지 않는다.

| 프로젝트와 구간 | 기본값과 선택 방법 | 실제 코드, 설정·비밀 관리와 적용 판단 |
| --- | --- | --- |
| Apache Hadoop 3.4.2 · RPC와 웹 콘솔 | RPC는 [simple에서 kerberos로 전환](https://hadoop.apache.org/docs/r3.4.2/hadoop-project-dist/hadoop-common/SecureMode.html)한다. [웹 콘솔](https://hadoop.apache.org/docs/r3.4.2/hadoop-project-dist/hadoop-common/HttpAuthentication.html)은 기본 익명 접근을 허용하며 HTTP 필터의 `simple`·`kerberos`·사용자 Handler를 따로 지정한다. | `core-site.xml`에 필터와 방식을 설정하고 서비스 keytab 및 서명 키 파일의 접근을 제한한다. [AuthenticationFilter.initializeAuthHandler](https://github.com/apache/hadoop/blob/rel/release-3.4.2/hadoop-common-project/hadoop-auth/src/main/java/org/apache/hadoop/security/authentication/server/AuthenticationFilter.java#L157-L199)가 검증기를 선택한다. R01은 경로별 검증만 취하고 요청에서 제공한 사용자명으로 신원을 인정하지 않는다. |
| Apache Spark 4.0.1 · 내부 RPC | [`spark.authenticate`의 기본값은 false](https://spark.apache.org/docs/4.0.1/security.html)다. [NettyRpcEnv](https://github.com/apache/spark/blob/v4.0.1/core/src/main/scala/org/apache/spark/rpc/netty/NettyRpcEnv.scala#L71-L128)가 같은 선택으로 클라이언트와 서버를 구성한다. UI·REST에는 별도 필터가 있다. | [`--conf`와 설정 파일](https://spark.apache.org/docs/4.0.1/configuration.html)을 사용한다. [SecurityManager.initializeAuth](https://github.com/apache/spark/blob/v4.0.1/core/src/main/scala/org/apache/spark/SecurityManager.scala#L346-L400)는 배포 방식에 따라 공유 키 준비를 달리한다. Kubernetes의 환경변수 노출 우려와 파일 공급 선택을 참고해 방식과 비밀 공급을 분리한다. |
| Apache Kafka 4.1.0 · 브로커와 클라이언트 | 기본 [브로커 설정](https://kafka.apache.org/41/configuration/broker-configs/)과 [리스너별 프로토콜](https://kafka.apache.org/41/security/listener-configuration/)을 구분한다. 기본 PLAINTEXT에서 SSL·SASL_PLAINTEXT·SASL_SSL을 선택할 수 있다. | [ChannelBuilders.create](https://github.com/apache/kafka/blob/4.1.0/clients/src/main/java/org/apache/kafka/common/network/ChannelBuilders.java#L110-L188)가 방식별 채널을 조립한다. [SASL과 JAAS](https://kafka.apache.org/41/security/authentication-using-sasl/) 및 [CLI 설정 파일](https://github.com/apache/kafka/blob/4.1.0/tools/src/main/java/org/apache/kafka/tools/TopicCommand.java#L877-L881)을 활용한다. 인증과 전송 보호를 분리한다. 운영에서 평문 비밀번호 전송을 허용하지 않는다. |
| Prometheus v3.17.0 · 수신 웹 서버와 수집 클라이언트 | 서버는 기본 인증 없이 시작하고 [`--web.config.file`](https://prometheus.io/docs/prometheus/latest/configuration/https/)로 Basic 사용자와 TLS를 설정한다. [송신 설정](https://prometheus.io/docs/prometheus/latest/configuration/configuration/)에는 `authorization.credentials_file` 등이 있다. | [서버 조립](https://github.com/prometheus/prometheus/blob/v3.17.0/web/web.go#L758-L796)과 [exporter-toolkit v0.21.0의 ServeHTTP](https://github.com/prometheus/exporter-toolkit/blob/v0.21.0/web/handler.go#L137-L197)를 확인했다. 수신 검증에는 bcrypt 해시를 사용한다. R01도 수신·송신을 분리하되 요청별 파일 재로딩은 도입하지 않는다. |
| NATS Server v2.15.3 · 클라이언트 연결 | [기본 무인증과 토큰·사용자 인증](https://docs.nats.io/learn/security/authentication-basics)을 지원한다. [CLI](https://github.com/nats-io/nats-server/blob/v2.15.3/server/opts.go#L6385-L6387)나 [설정 파일과 환경변수 참조](https://docs.nats.io/reference/config/)를 사용한다. | [configureAuthorization과 checkAuthentication](https://github.com/nats-io/nats-server/blob/v2.15.3/server/auth.go#L318-L446)이 서버 구성과 연결 검증을 분리한다. 커스텀 검사와 [외부 연동](https://docs.nats.io/learn/security/auth-callout)도 가능하다. R01은 익명 허용을 명시하고 비밀 CLI 옵션과 외부 위임은 채택하지 않는다. |
| llama.cpp v1.1.1 · llama-server HTTP | [기본 루프백, 키 미지정](https://github.com/ggml-org/llama.cpp/blob/v1.1.1/tools/server/README.md)으로 시작할 수 있다. [키 설정 코드](https://github.com/ggml-org/llama.cpp/blob/v1.1.1/common/arg.cpp#L3560-L3587)는 `--api-key`·`--api-key-file` 및 `LLAMA_API_KEY`·`LLAMA_ARG_API_KEY_FILE`을 지원한다. | [middleware_validate_api_key](https://github.com/ggml-org/llama.cpp/blob/v1.1.1/tools/server/server-http.cpp#L337-L390)는 공개 생존 경로를 구분하고 키 목록이 비면 검사를 생략한다. R01은 생존 확인 분리와 파일 공급만 참고한다. 선택한 Bearer의 빈 비밀은 기동 오류다. |

### 향후 인증 개발 방향

다음 항목은 R01 구현에서 제외한다. 실제 사용자·서비스 수, 배포 경계와 운영 요구를 확인한 뒤 각각 채택 여부를 결정한다.

| 계층 | 후속 검토 과제 | 해결할 문제 |
| --- | --- | --- |
| 통신 | TLS, mTLS | 도청·변조 방지, 서버 확인, 필요한 경우 양단의 인증서 기반 신원 확인 |
| 자격 운영 | Credential Lifecycle Management | 키·인증서 발급, 안전한 보관, 만료·폐기·교체 및 교체 중 구·신 자격 허용 구간 |
| 서비스 신원 | Identity Management와 다중 Agent | 서비스·Agent별 고유 주체와 자격 매핑, 대상별 신뢰·폐기 범위 분리. 재기동마다 바뀌는 Agent Instance ID를 자격으로 쓰지 않는다. |
| 접근 결정 | Authentication과 Authorization 분리, RBAC | 검증된 주체에 대해 역할별 조회·접수·취소·운영 권한 확인. 사용자별 Job 소유권 검사는 별도 유지 |
| 외부 신원 연동 | OAuth 2.0, OIDC, JWT, Kerberos | 위임된 접근 권한, 사용자 로그인, 토큰 형식 검증, 조직 내부의 티켓 기반 서비스 인증을 각각 구분한다. OIDC는 사용자 진입점, Kerberos는 조직의 KDC와 서비스 주체 운영이 필요한 경우 검토한다. |

### 확장 절차

새 방식은 보호할 경로와 신뢰할 호출자, 비밀 공급·교체, 암호화 전제, 인증 실패 응답부터 정의한다. 그다음 설정 검증과 `httpauth` 생성 분기를 추가하고 필요한 방향의 테스트를 작성한다. 기존 상태 계산이나 응답 모델의 변경이 필요하면 별도의 계약 변경으로 검토한다.

| 후보 | 적용 계층과 추가로 결정할 내용 |
| --- | --- |
| API Key | 헤더 이름과 키 식별·교체 규칙을 수신 검증과 송신 적용에 추가한다. URL 쿼리에 비밀을 싣지 않는다. |
| Basic | [RFC 7617](https://www.rfc-editor.org/rfc/rfc7617.html)의 사용자·비밀번호 처리와 서버의 해시 검증, 송신 비밀 보호 및 TLS가 필요하다. |
| JWT | 토큰 표현과 전달 Scheme을 분리한다. Bearer로 전달하더라도 [알고리즘·발급자·대상](https://www.rfc-editor.org/rfc/rfc8725.html)·만료·키 회전 검증을 별도로 둔다. |
| OAuth 2.0 | [토큰 발급과 사용](https://www.rfc-editor.org/rfc/rfc6749.html)을 구분한다. 송신 토큰 획득·만료·갱신·취소와 수신 측 검증 책임을 설계한 후 필요 시 공급자 인터페이스를 도입한다. |
| mTLS | [TLS 연결 계층](https://pkg.go.dev/crypto/tls#Config)에서 상호 인증한다. 신뢰 루트, 인증서 주체, 갱신과 종료 위치를 정한다. 리스너 전체에 적용하면 `/healthz`에도 영향이 있어 별도 설계가 필요하다. |

인증은 호출 자격을 확인하고, 인가는 확인된 주체가 해당 동작을 수행할 수 있는지 판단한다. TLS는 통신 보호와 상대 인증을 담당한다. 이 설계의 정적 토큰은 개별 사용자 권한을 제공하지 않는다. [ADR 0004](../adr/0004-job-ownership.md)의 Manager 내부 Job API 서비스 인증과 `platform-api`의 사용자별 소유권, [ADR 0007](../adr/0007-state-store-durability.md)의 로컬 관리 권한과 Store READY 승인은 각각 독립적이다. R01의 `none`은 두 상태 경로에만 적용하며 이후 경로에는 등록 시 별도의 접근 정책을 요구한다.

## 구현과 전환 계획

아래 순서로 기존 구현을 전환한다. HTTP 계약과 서비스 설정을 한 브랜치에서 함께 검증한다. 기동부 변경 대상은 `cmd/manager`와 `cmd/agent`다. `cmd/storectl`은 포함하지 않는다.

| 순서 | 대상 파일 | 변경과 검증 |
| --- | --- | --- |
| 1 | `internal/httpauth/{policy,bearer,credential}.go`와 대응 테스트 | 방식·방향 생성, 기존 [Bearer 검사](../../internal/httpauth/bearer.go)와 테스트 이전, 파일 자격 로딩. `LoopbackHost`는 기존 `internal/httpserver`에 남기고 수신·송신 모두 재사용한다. |
| 2 | 공통 `cmd/internal/serviceconfig/options.go`, 양쪽 `cmd/*/config.go`, `config_test.go`, `cli_test.go` | 설정 출처·기본값·명시 여부, 노출 조건과 조합 검증. Agent는 Manager 설정에 의존하지 않는다. |
| 3 | `internal/httpserver/status.go`, `internal/agent/handler.go`, `internal/manager/{handler,agent_client}.go`와 대응 테스트 | `NewHandler`의 조건부 등록 제거, 캐시 정책 분리, `AgentClient.token`을 송신 정책으로 교체하고 `statusURL`의 목적지 검사 유지. `agentapi`와 `StatusProvider.Status`의 의미는 유지한다. |
| 4 | 양쪽 `cmd/*/main.go`와 `main_test.go` | `run`에서 항상 의존성을 생성한다. 준비 실패 시 포트를 열지 않는다. `httpserver.Serve`의 종료 처리와 로깅을 재사용한다. |
| 5 | `internal/manager/workers_integration_test.go`, README, 통신 계약, 로드맵 | 두 서비스 바이너리와 실제 Router로 검증한다. 기본값과 예시를 ADR 0008에 맞춘다. |

### 오류와 관측

- 토큰 미존재·문법 오류·충돌과 파일 오류는 기동 경계에서 한 번 기록한다. 안전한 필드명과 단계만 노출한다. 내부 원인은 `%w` 또는 안전한 `Error()`와 `Unwrap()`을 통해 보존한다. 원문을 포함하는 파서 오류나 `os.PathError`를 그대로 출력하지 않는다.
- 수신 거절은 기존 JSON 오류 형태를 사용한다. 예를 들어 `none`의 헤더 충돌은 `{"error":{"code":"UNEXPECTED_AUTHORIZATION","message":"Unexpected authorization header"}}`이다. Authorization과 요청·응답 원문, 비밀값, 사용자가 제시한 인증 방식을 그대로 로그나 응답에 넣지 않는다.
- 인증 헤더를 적용하지 못하면 `RoundTrip`을 호출하지 않고 Manager가 500 `INTERNAL_ERROR`를 반환한다. 실제 네트워크 오류에는 [Worker 오류 표](communication-contract.md#manager-응답)를 사용한다. 기존 `agent.status.failed`, `workers.failed` 경계와 정상 조회의 무로그 정책을 유지한다.

### 배포 전환

**설정 전체가 누락되면** 루프백 프로세스는 무설정 로컬 개발과 같은 입력을 받아 `none`으로 기동한다. 잘못된 값이나 일부 누락을 거절하는 검사만으로 이 상황을 검출할 수 없다. Bearer가 필요한 배포에서는 비밀과 별개로 실행 설정에 방식을 고정한다. 배포자가 트래픽 유입 전에 양쪽 상태 경로의 무헤더 요청에 각각 401이 오는지 확인해야 한다. `/healthz` 성공이나 Manager에서 받은 Worker 상태만으로 인증 적용을 판단하지 않는다.

1. 배포별 주소와 기존 토큰 공급 여부를 조사한다. 토큰 사용자는 두 프로세스의 환경에 먼저 `ORCHESTRATOR_AUTH=bearer`를 명시하고 기존 개별 토큰을 유지한다. 전환 전 버전은 이 새 환경변수를 읽지 않는다. 새 CLI 플래그는 구버전에서 파싱 오류가 난다.
2. 기존 루프백 Health 전용 배포에서 새 버전은 상태까지 공개한다. 비루프백 Health 전용 배포에서는 기동이 중단될 수 있다. **Health만 유지하는 별도 모드는 제공하지 않는다.** 상태 공개에 동의하지 않는 배포는 업그레이드 전에 별도 접근 정책을 결정한다. 컨테이너의 주소·포트 매핑을 확인하고 무인증 허용을 자동 추가하지 않는다.
3. Bearer 유지 시 Agent부터 교체한다. `/v1/status`와 Manager 교체 후의 `/v1/workers`에서 각각 올바른 헤더의 성공과 헤더 누락·오류의 401을 검사한다. Manager 응답에 유효한 Worker 상태가 있는지 확인한다. 하나라도 실패하면 배포를 중단한다. `none` 전환은 양쪽 구버전과 분리된 환경에서 함께 진행한다. 구버전의 404와 설정 불일치 오류를 근거로 무인증 전환을 시도하지 않는다.
4. 파일 방식 전환과 기존 환경 토큰 제거는 한 번의 재기동에서 처리한다. 롤백은 이전 바이너리와 당시 수신 주소·토큰 공급 방식을 함께 복원한다. 이전 버전에는 파일 공급과 새 CLI가 없으므로 생존 확인 성공만으로 롤백을 완료하지 않는다.

## 테스트와 완료 조건

| 검증 경계 | 정상 대조군과 위반 사례 | 기대 결과 |
| --- | --- | --- |
| 설정 병합 | 완전 미설정, CLI 미지정·명시, 잘못된 하위값을 CLI로 덮기, 빈 최종값, 미지원 모드, 중복 보안 플래그, 위치 인수·`--` 뒤의 옵션 | 기본값·우선순위·종료 코드 확인. 도움말은 비밀을 읽지 않는다. 부모 프로세스의 `ORCHESTRATOR_*`를 격리한다. |
| CLI 진단 | 잘못된 옵션명·값·남은 인수에 테스트 전용 표식을 넣는다. 도움말과 정상 사용법을 대조한다. | 진단·오류에 표식이 없고 사용법은 한 번만 출력된다. 중복 인증·파일 경로 옵션과 남은 인수는 종료 2, 잘못된 방식과 파일 경로은 종료 1 |
| 배포 확인 | Bearer 정상 설정, 비밀만 제거, 방식과 비밀을 모두 제거한 루프백 기동 | 정상 설정은 두 무헤더 요청 모두 401, 비밀만 제거하면 기동 실패, 전체 미설정은 401 검사가 실패해 배포 중단 |
| 자격 | 서로 다른 두 유효 토큰, 토큰만 남은 설정, 동일 값, 한쪽 누락, 빈 파일, LF·CRLF, 파일 크기 경계, 읽기 실패, 파일·환경 중복 | 모호한 설정과 잘못된 파일은 기동 실패. 파일 원문과 경로, 토큰이 로그·오류·응답에 노출되지 않는다. |
| 수신·송신 정책 | `none` 무헤더·예상 밖 헤더, Bearer 누락·중복·오류, 영값 정책, 이미 헤더가 있는 송신 요청 | 올바른 400·401, 하위 호출 0회, 실패 후 재전송 0회. 두 서비스의 토큰 격리 및 `no-store` 확인 |
| 주소와 통신 | 루프백 IPv4·IPv6·localhost, 빈 주소와 와일드카드, Compose 이름, 명시적 none 누락·성공, 인증서 실패, 리다이렉트 | 기본 차단과 명시 경고를 검증한다. 비루프백 평문 Bearer는 예외 없이 거절한다. 원격 주소 검사는 외부 접속 없이 수행한다. 루프백 수신에서 외부 이름을 거절하고 생존 확인과 격리망 Compose 이름에 영향이 없는지 검사한다. |
| 실제 HTTP | 두 방식의 정상 조합과 엇갈린 두 조합, 직접 Agent 조회, Health·HEAD·405, 상태 조회 중 Agent 종료 | `httptest.NewServer` 두 대에 실제 Router·인증·클라이언트·공급자를 연결한다. 방식별 헤더 유무와 호출 수, 6개 상태 필드와 `reachable`을 독립 기대값으로 확인한다. |
| 수명·회귀 | 동시 조회, 취소, TLS 무응답·늦은 연결, 본문 기한·16 KiB 경계, 잘못된 JSON, 정상 종료 | 기존 [HTTP 클라이언트 회귀](../../internal/manager/agent_client_test.go)와 [통합 테스트](../../internal/manager/workers_integration_test.go)를 유지한다. 실제 진입점에서 무설정 상태 조회 성공과 재기동 ID 교체를 확인한다. |

기존 회귀를 변경된 계약에 맞춰 다음과 같이 구성했다. 가짜 Handler만으로 통합 검증을 대체하지 않는다.

- `TestHealthDoesNotRequireStatusOrAuthentication`과 `TestWorkersAccess`에서 무설정 404는 새 200과 전체 본문 검증으로 대체한다. `TestWorkersWithoutCredentials`는 Manager 무인증 성공을 다룬다. 기존 하위 호출 금지 대조군은 생존 확인과 인증 실패에 유지한다. 무설정 성공에는 상태를 반환하는 별도 대조군을 사용해 조회가 한 번만 일어나는지 확인한다.
- [Agent의 TestInvalidProviderReturnsSafeError](../../internal/agent/handler_test.go)에서 nil 공급자는 핸들러 생성 실패로 분리한다. 유효한 공급자가 잘못된 슬롯 수를 반환하면 기존 500과 비노출 검사를 유지한다.
- [Agent의 TestConfigValidateListenAddress](../../cmd/agent/config_test.go)와 [Manager의 TestConfigValidateAcceptsListenAddress](../../cmd/manager/config_test.go)에서 이전 Health 전용 주소 허용 사례를 새 조건별로 나눈다. `TestLoadEnvironment`와 `TestConfigAuthenticatedListenAddress`도 두 방식으로 검사한다. CLI 진단은 알 수 없는 플래그의 원문 출력 기대를 안전한 오류·사용법 검증으로 전환한다.

Go 1.24.0과 개발 환경에서 `gofmt`, `go vet ./...`, `go test -count=1 ./...`, `CGO_ENABLED=1 go test -race -count=1 ./...`, 주요 동시성·취소·기한 반복, 패키지 커버리지와 `go build ./cmd/manager ./cmd/agent`를 확인한다. 문서 링크·공백 검사와 독립 보안 리뷰를 거쳐야 구현 완료로 판단한다. Docker·VM 실환경 및 운영 TLS 수용은 별도다.

실제 바이너리 실습과 코드 설명은 [R01 인증 따라가기](http-authentication-walkthrough.md)를 따른다.

## Issue 56 변경안

[GitHub 원문](https://github.com/OZAM0415/Orchestrator/issues/56)은 변경하지 않았다. 아래는 같은 Issue에 반영할 본문 수정안이다. 기존 Milestone과 상태 응답 계약은 유지한다.

**Title**

`feat(protocol): support configurable authentication for Manager-Agent status queries`

**Background**

초기 R01은 토큰이 없으면 상태 경로를 등록하지 않았다. 로컬에서 상태 조회를 시작하려면 두 서비스별 비밀을 먼저 구성해야 했다. 외부 수신 주소를 사용하는 기존 Health 전용 배포에는 기본값 변경에 따른 정보 노출을 방지할 조건이 필요하다.

**Goal**

기본 루프백 설정으로 Agent 상태와 Manager의 Worker 목록을 조회한다. 두 서비스에 Bearer를 명시하면 구간별로 독립된 토큰을 검증한다.

**Scope**

Manager의 `GET /v1/workers`와 Agent의 `GET /v1/status`, 기동 정책, 상태·오류 모델, 자동 HTTP 연동 검증을 포함한다.

**Tasks**

- [ ] 공통 `internal/httpauth`에서 수신 검증과 송신 자격 적용을 분리한다.
- [ ] CLI와 환경변수를 병합한다. 토큰 파일, 수신 주소와 Agent URL·기한을 검증한다.
- [ ] 프로세스 수명 동안 유지하는 Agent ID와 단일 슬롯 가용 상태를 제공한다.
- [ ] 고정된 Agent에 요청마다 한 번 조회하고 Worker별 통신 오류를 구분한다.
- [ ] 실제 두 진입점에 연결하고 설정 전환 절차를 문서화한다.

**Acceptance Criteria**

- [ ] 새 두 바이너리를 기본 루프백 설정으로 기동하면 인증정보 없이 각 상태 조회와 `/healthz`가 성공한다. 실행기 미연결은 `NOT_READY`다.
- [ ] 명시적 Bearer에서는 서로 다른 두 서비스 토큰을 사용한다. 호출자 인증 실패 시 Agent 호출이 없고 송신에 호출자 토큰이 쓰이지 않는다.
- [ ] `-auth` 또는 `ORCHESTRATOR_AUTH`로 방식을 지정한다. 토큰만 남으면 기동을 거절한다. 토큰 원문은 환경변수에서만 받고, 파일 경로는 CLI 또는 환경변수로 받는다. 두 공급원의 혼용은 거절한다.
- [ ] `none`의 예상하지 않은 Authorization과 루프백의 외부 Host는 상태 경로에서 400이다. `/healthz`와 명시적으로 연 비루프백의 서비스 별칭을 유지한다.
- [ ] 잘못된 설정·영값·인증 오류가 무인증 동작으로 바뀌지 않는다. URL과 기한은 토큰 없이도 설정할 수 있다.
- [ ] 비루프백 무인증은 명시적 `none`과 방향별 경고를 적용한다. Bearer 평문 제한과 TLS 검증을 유지한다.
- [ ] 두 방식과 불일치 조합의 실제 HTTP 검증, 설정·보안·기존 회귀 및 문서 전환을 마친다.
- [ ] 연결 실패 및 응답 헤더 전후 Timeout은 `reachable`로 구분한다. 잘못된 응답, 크기 초과와 인증 불일치는 `status=null` 및 개별 오류 코드로 전달한다.

**Testing**

실제 Router, HTTP Client 및 상태 공급자를 연결해 네 가지 방식 조합, Host·헤더 검증, 장애 응답, 동시 조회, 취소와 시간 제한을 검사한다. 실제 바이너리로 기본 설정과 파일 기반 Bearer를 확인하고 기존 CLI·로깅·정상 종료·도메인·저장소 회귀와 Race Detector를 실행한다.

**Out of Scope**

작업 발송, Job·Attempt API와 Store 연결, 다른 인증 방식 구현, 인증 서버, 배포 TLS 설정 및 인프라 변경을 제외한다.

**References**

ADR 0005·0008, `docs/design/http-authentication.md`, `docs/design/communication-contract.md`, `docs/roadmap/first-release.md`
