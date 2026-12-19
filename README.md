# Orchestrator

Orchestrator는 오래 걸리는 작업을 접수하고, 워커가 수행한 각 실행의 결과를 기록하는 Go 기반 작업 관리 시스템이다. 첫 적용 대상은 텍스트 생성이다. 호출자는 추론이 끝날 때까지 HTTP 연결을 유지할 필요 없이 Job ID로 진행 상황과 결과를 조회한다.

현재 두 서비스의 `GET /healthz`와 상태 조회를 사용할 수 있다. Manager의 `GET /v1/workers`가 Agent의 `GET /v1/status`를 호출한다. 실제 실행기는 아직 연결되지 않아 기본 응답은 `NOT_READY`다. Job 접수와 실행은 [첫 번째 릴리스 로드맵](docs/roadmap/first-release.md)의 후속 단계다.

주요 결정의 배경과 검증 기준은 [아키텍처 결정 기록(ADR)](docs/adr/README.md)에서 확인할 수 있다.

## 로컬 실행

| 실행 설정 | Manager | Agent |
| --- | --- | --- |
| 수신 주소 (`-listen`) | `127.0.0.1:8080` | `127.0.0.1:8091` |
| HTTP 요청 헤더 읽기 제한 | 5초 | 5초 |
| HTTP 정상 종료 유예 | 10초 | 10초 |
| 로그 레벨 (`-log-level`) | `info` | `info` |
| 로그 형식 (`-log-format`) | `text` | `text` |

Go 1.24 이상에서 Manager와 Agent를 각각 별도의 터미널에서 실행한다.

```bash
go run ./cmd/manager
```

```bash
go run ./cmd/agent
```

다른 터미널에서 생존 상태를 확인한다.

```bash
curl -fsS http://127.0.0.1:8080/healthz
curl -fsS http://127.0.0.1:8091/healthz
```

각 서버는 HTTP 200과 `{"status":"ok"}`를 반환한다. 수신 주소를 바꾸려면 `go run ./cmd/agent -listen 127.0.0.1:8092`처럼 `-listen`을 지정한다. `127.0.0.1:0`을 지정하면 OS가 포트를 선택하고, 서버가 시작 로그에 실제 수신 주소를 출력한다.

Manager와 Agent는 `Ctrl+C`(SIGINT) 또는 SIGTERM을 받으면 새 TCP 연결을 받지 않고 진행 중인 HTTP 요청이 끝나기를 최대 10초 기다린다. 대기 중에 종료 신호가 다시 와도 처음 시작한 제한 시간으로 정리를 계속한다. 요청이 모두 끝나면 종료 코드 0을 반환한다. 제한 시간이 지나면 남은 연결을 닫고 오류를 기록한 뒤 종료 코드 1을 반환한다.

### 상태 조회

두 서비스가 기동하면 상태 경로가 항상 등록된다. 기본 루프백에서 별도 설정 없이 요청할 수 있다. 기존에 토큰만 설정했다면 **두 서비스 모두 `-auth=bearer` 또는 `ORCHESTRATOR_AUTH=bearer`를 추가해야 한다.**

```bash
curl -q --noproxy '*' -fsS http://127.0.0.1:8091/v1/status
curl -q --noproxy '*' -fsS http://127.0.0.1:8080/v1/workers
```

**HTTP 200만으로 Agent의 정상 여부를 판단할 수 없다.** `workers[0].status`가 있으면 `accepting`과 `reason`을 확인한다. 실행기 미연결 시 `NOT_READY`다. `status`가 `null`이면 개별 `error_code`를 확인한다. `reachable`은 Agent 응답 헤더 수신 여부다. [응답 예시·오류 코드·16 KiB 응답 제한](docs/design/communication-contract.md#상태-조회)

| CLI | 환경변수 | 의미와 기본값 |
| --- | --- | --- |
| `-auth` | `ORCHESTRATOR_AUTH` | 프로세스별 `none` (기본) 또는 `bearer` |
| `-agent-url` | `ORCHESTRATOR_AGENT_URL` | Manager 전용. 기본 `http://127.0.0.1:8091`. 사용자 정보·하위 경로·쿼리·프래그먼트 없는 HTTP(S) 원점 |
| `-agent-timeout` | `ORCHESTRATOR_AGENT_TIMEOUT` | Manager 전용. 연결부터 본문 읽기까지 양의 기간. 기본 `2s` |
| `-manager-token-file` | `ORCHESTRATOR_MANAGER_TOKEN_FILE` | Manager 수신 토큰 파일의 절대 경로 |
| `-agent-token-file` | `ORCHESTRATOR_AGENT_TOKEN_FILE` | Agent 수신과 Manager 송신에 쓰는 토큰 파일의 절대 경로 |
| 없음 | `ORCHESTRATOR_MANAGER_TOKEN`, `ORCHESTRATOR_AGENT_TOKEN` | 각 파일 대신 사용할 수 있는 토큰 원문. CLI 원문 옵션 없음 |

[ADR 0005](docs/adr/0005-configuration-policy.md)에 따라 명시한 CLI가 같은 환경변수보다 우선한다. 다음 순서는 YAML과 기본값이며 현재 YAML 로더는 없다. 명시적 빈 값과 미지원 방식은 거절한다. 인증과 파일 경로, Agent URL·기한 옵션의 중복과 남는 위치 인수도 허용하지 않는다.

- **none**은 자격 설정 없이 사용한다. 상태 경로에 Authorization 헤더를 보내면 400이다. 루프백 수신에서는 Host가 루프백 IP 또는 `localhost`여야 한다. `/healthz`에는 이 검사를 적용하지 않는다.
- **bearer**는 자격마다 원문 또는 파일 중 하나를 요구한다. Manager에는 서로 다른 두 토큰을, Agent에는 Agent용 토큰만 제공한다. 자격을 누락하거나 공급원이 충돌하면 기동에 실패한다. Bearer 인증 실패 시 401이며 자동으로 무인증 재시도를 하지 않는다.
- **통신 범위**는 로컬 개발 및 격리된 테스트다. 비루프백 무인증 수신이나 Agent 조회에는 해당 프로세스에서 명시적으로 `none`을 선택해야 한다. 원격 방향마다 기동 시 WARN을 기록한다. `0.0.0.0`으로 수신하는 컨테이너도 이 조건을 따른다. 평문 Bearer 통신은 루프백으로 제한한다. 비루프백 Bearer 송신은 인증서를 검증하는 HTTPS만 허용한다. 현재 HTTP 서버에는 TLS 종료 기능이 없다. 운영 배포 전 인증서·프록시·컨테이너 통신과 접근 정책을 별도 검토한다.

파일은 기동 시 한 번 읽는다. 신뢰할 수 있는 디렉터리의 일반 파일에 서비스별로 충분한 길이의 독립적인 난수를 저장한다. 16 KiB 이하이며 마지막 개행 한 번만 허용한다. 최종 심볼릭 링크, 빈 값, 공백과 잘못된 토큰 문법은 거절한다. 파일과 비밀 원문을 Git에 추가하지 않는다. 준비된 파일이 있다면 각각 별도 터미널에서 실행한다.

```bash
go run ./cmd/agent -auth=bearer -agent-token-file=/run/secrets/agent_token
```

```bash
go run ./cmd/manager -auth=bearer -manager-token-file=/run/secrets/manager_token \
  -agent-token-file=/run/secrets/agent_token
```

호출자는 Bash에서 셸 추적을 끄고 Manager 토큰만 헤더로 전달한다.

```bash
set +x
read -rs -p 'Manager token> ' token
printf 'Authorization: Bearer %s\n' "$token" | curl -q --noproxy '*' -fsS -H @- http://127.0.0.1:8080/v1/workers
unset token
```

[직접 실행과 코드 학습](docs/design/http-authentication-walkthrough.md) · [인증 설계와 배포 전환](docs/design/http-authentication.md) · [ADR 0008](docs/adr/0008-status-http-authentication.md)

### 로그

두 서비스는 로그를 stderr에 출력한다. `-log-level`로 `debug`, `info`, `warn`, `error` 중 최소 기록 레벨을 선택하고, `-log-format`으로 `text` 또는 `json`을 선택한다. 옵션 값은 대소문자를 구분하지 않는다.

```bash
go run ./cmd/manager -log-level debug -log-format json
```

`component` 값은 서비스에 따라 `manager` 또는 `agent`다. `msg`는 사람이 읽는 메시지이고, `event`는 `server.started`나 `server.shutdown.completed`처럼 생명주기 상태를 식별하는 값이다. `warn` 또는 `error`에서는 INFO 레벨의 시작과 정상 종료 로그가 필터링되므로 기동 여부는 `/healthz`로 확인한다.

상태 조회 실패를 조사할 때는 [오류 계약과 로그 이벤트](docs/design/error-handling.md#취소와-로그)에서 하위 호출 실패, 내부 처리 오류, 응답 전송 실패를 구분한다. [ADR 0009](docs/adr/0009-error-contracts-and-http-responses.md)에 분류와 응답 작성의 책임을 기록했다.

## 시스템 구성

아래 구조와 Job 실행 흐름은 첫 릴리스 목표다. 현재 상태 조회는 State Store를 열거나 원격 실행을 시작하지 않는다.

```mermaid
flowchart LR
    API["platform-api"] -->|Job 생성 · 조회 · 취소| M["Manager"]
    M -->|Job · Attempt · 이벤트 저장| S[("상태 저장소")]
    M -->|Attempt 시작 · 조회 · 취소| A["Agent"]
    A -->|텍스트 생성 요청| L["llama-server"]
```

| 구성 요소 | 책임 |
| --- | --- |
| Manager | Job API를 제공한다. 내부 Controller가 저장된 실행 의도를 읽어 Agent에 전달하고, 관찰한 결과로 Job의 상태와 재시도 여부를 결정한다. |
| 상태 저장소 | Job, 실행 이력, 상태 변경 이벤트, 멱등성 키를 보관한다. 초기 배포에서는 한 Manager가 로컬 파일 스냅샷을 소유한다. |
| Agent | 실행 슬롯과 추론 서버의 준비 상태를 제공한다. Attempt를 받아 추론을 수행하고 Manager의 조회에 진행률과 결과를 반환한다. |
| llama-server | 기존에 배포된 추론 서버다. 첫 Agent는 비스트리밍 `POST /v1/chat/completions`를 호출한다. |

이 저장소는 Manager, 작업 모델, 실행 규약과 공용 Go SDK를 담당한다. AI 실행기는 SDK와 HTTP·JSON 규약을 사용해 독립적으로 빌드한다. 모델별 요청 형식과 응답 해석은 실행기에 두고, 운영 설정에서는 호환되는 Manager·Agent 버전과 연결 정보를 관리한다.

## 작업 모델과 저장

**Job**은 사용자가 기다리는 작업 한 건이고, **Attempt**는 그 작업을 처리하기 위한 실행 한 번이다. 첫 추론이 시간 초과로 끝나고 두 번째가 성공하면 Job은 `SUCCEEDED`가 된다. 첫 Attempt의 `TIMED_OUT`과 두 번째 Attempt의 `SUCCEEDED`는 모두 이력에 남는다.

| 데이터 | 용도 |
| --- | --- |
| Job | 요청 모듈과 입력, 실행 백엔드, 제한 시간, 최대 시도 횟수, 현재 상태와 다음 재시도 시각을 보관한다. |
| Attempt | 고유 ID와 세대 번호(`generation`), 실행 참조, 시작·종료 시각, 결과 또는 실패 사유를 보관한다. 재시도할 때 새 ID를 발급하고 세대를 올린다. |
| Event | 어떤 Job과 Attempt에서 언제 상태가 바뀌었는지 기록한다. 실행 시작, 취소 요청, 종료를 순서대로 추적할 수 있다. |

Manager는 Job과 관련 Attempt·Event를 하나의 레코드로 갱신한다. 채택된 저장 설계에서는 한 Manager가 파일 스냅샷을 독점하고, 새 Job과 내부 접수 키를 함께 확정한다. 파일과 디렉터리의 동기화가 완료된 뒤 새 상태를 공개한다. 초기 운영 지원 목표는 Linux 로컬 ext4 볼륨이며, 파일시스템 내구성은 후속 수용 검증에서 확인한다. [State Store 설계](docs/design/state-store.md)

## 요청 한 건의 실행 흐름

1. **접수.** `platform-api`가 `POST /v1/jobs`로 요청을 보낸다. Manager는 모듈·입력·실행 정책을 검증한 뒤 Job과 첫 Attempt를 저장하고 Job ID를 반환한다.
2. **전달.** Controller는 실행 의도와 대상 Agent 인스턴스를 먼저 저장한다. 최신 시도·대상과 취소 의도를 확인하고 해당 대상의 전송 가능 기록을 영속적으로 확정한 뒤 실행을 요청한다. Agent가 슬롯을 확보하고 실행을 접수하면 Manager는 확인된 실행 참조를 저장한다.
3. **실행.** Agent가 `llama-server`에 추론을 요청한다. Manager는 Agent를 주기적으로 조회해 현재 Attempt의 진행 상태 또는 종료 결과를 받는다.
4. **확정.** Manager는 Attempt ID와 세대, 대상 바인딩이 현재 실행과 일치하는지 확인한 뒤 결과와 이벤트를 저장한다. 호출자는 Job ID로 최종 상태와 각 시도의 이력을 조회한다.

### HTTP 인터페이스

현재 생존 확인과 상태 조회는 [상태 조회](#상태-조회)를 참고한다. 다음 표는 향후 연결할 작업 처리 흐름이다.

| 호출 방향 | 주요 요청 |
| --- | --- |
| 호출자 → Manager | `POST /v1/jobs`로 접수하고 `GET /v1/jobs/{id}`로 결과를 조회한다. `GET /v1/jobs/{id}/attempts`와 `GET /v1/jobs/{id}/events`는 이력을 반환한다. |
| 호출자 → Manager | `POST /v1/jobs/{id}/cancel`은 취소 의도를 저장하고 `202 Accepted`를 반환한다. 호출자는 이후 Job 조회로 취소 완료를 확인한다. |
| Manager → Agent | `GET /v1/status`로 준비 상태를 확인하고 `POST /v1/attempts`로 시작한다. `GET /v1/attempts/{id}`로 실행을 관찰하고 `POST /v1/attempts/{id}/cancel`로 중단을 요청한다. |

작업 처리 API에는 별도 서비스 인증을 적용한다. R01 상태 조회의 기본 무인증 설정을 상속하지 않는다. 두 서비스의 `GET /healthz`는 프로세스 생존을 확인한다. 호출자는 Manager의 `GET /v1/workers`에서 Agent 연결, 추론 준비 상태, 슬롯 가용 여부를 확인할 수 있다.

## 실패 처리와 복구

| 상황 | 처리 규칙 |
| --- | --- |
| 접수 응답이 유실됨 | 같은 `Idempotency-Key`와 같은 요청을 다시 보내면 기존 Job을 반환한다. 같은 키에 다른 요청을 보내면 `409 Conflict`를 반환한다. |
| 실행 슬롯이 사용 중이거나 시작 응답이 유실됨 | 슬롯 대기 중에는 같은 Attempt를 유지한다. 전송 또는 접수가 불확실하면 원래 Agent 인스턴스에서 같은 Attempt ID·세대·입력으로 대조한다. 실행 규약상 재전송이 허용되면 같은 정보를 사용한다. |
| 최초 전송이 없었음이 확인됨 | 현재 대상의 전송 가능 기록이 없고 이전 송신 권한과 지연 전달도 배제되면, 취소 의도가 없을 때 같은 Attempt의 대상을 다시 정할 수 있다. 대상 재선정과 이전 대상의 전송 가능 기록 저장이 겹치면 최신 바인딩을 검사해 한쪽만 확정한다. |
| 추론 실패, 실행 시간 초과 또는 Agent 자체 중단 | 해당 Attempt의 종료 사유를 기록한다. 남은 시도가 있고 Job에 저장된 정책에 따라 해당 결과의 재시도가 허용되면 `RETRY_WAIT`로 전이하고 예약 시각에 도달한 뒤 새 Attempt를 만든다. 재시도할 수 없으면 실행 시간 초과는 `TIMED_OUT`, 실패와 Agent 자체 중단은 `FAILED`로 확정한다. |
| 취소 요청과 실행 완료가 겹침 | 취소 의도를 먼저 저장했다면 Job은 `CANCELLED`로 확정하고, Attempt에는 실제 관찰한 종료 상태를 남긴다. 취소 의도가 저장된 Job에는 새 업무상 재시도를 만들지 않는다. 이미 종료된 Job에는 새 취소를 적용하지 않는다. |
| 전송 또는 전송 시도가 확인된 뒤 실행 추적이 끊김 | 원래 대상에 귀속되는 인스턴스 교체·퇴역 또는 실행 기록 유실을 확인하고 지연 시작의 신규 접수가 차단된 경우 `LOST`를 판정할 수 있다. |
| 전송 가능 기록은 있으나 실제 전송 여부가 불확실함 | 원래 대상의 퇴역과 해당 실행 기록의 복구 불가가 권위 있는 근거로 확인되고 지연 시작의 신규 접수도 차단됐을 때 `LOST`를 판정할 수 있다. |

두 유실 경로 모두 신뢰할 수 있는 종결 결과를 확보할 수 있으면 그 결과를 우선한다. 권위 있는 퇴역 및 기록 복구 불가 증거를 제공하는 기능이 없는 환경에서는 자동 `LOST`를 허용하지 않는다. `LOST`가 확정되면 취소 의도가 저장된 Job은 `CANCELLED`로 판정한다. 취소 의도가 없으면 남은 시도에 따라 `RETRY_WAIT` 또는 `FAILED`로 판정한다. [ADR 0006](docs/adr/0006-attempt-dispatch-and-recovery.md)

운영 시에는 `job_id`로 접수부터 최종 조회까지 추적하고, `attempt_id`와 `generation`으로 어느 시도에서 문제가 생겼는지 좁힌다. 이전 세대에서 늦게 도착한 결과는 현재 Job 상태에 반영하지 않는다.

## 개발 순서와 확장 범위

1. **작업 모델과 실행 규약** — Job·Attempt·Event 모델, 상태 전이 및 `JobRecord` 변경 후보 생성을 구현했다. 시작·조회·취소·복구의 통신 계약을 정의했다. 실제 발송은 원격 실행 단계에서 연결한다.
2. **접수와 저장** — State Store의 영속 코덱, 원자적 저장, 접수 멱등성, 커밋 대조와 장애 복구를 구현했다. Linux의 `storectl`은 단독 저장소의 진단·복구·운영 승인을 제공한다. Manager 서비스 연결과 실제 ext4 전원 장애 수용은 후속 단계다. [커밋 복구와 로컬 관리](docs/design/state-store.md#커밋-복구와-로컬-관리)
3. **상태 조회와 기능 개발** — 두 서비스의 읽기 전용 상태 조회를 구현했다. 이후 작업 접수, 실행, 취소, 시간 초과, 재시도와 장애 복구는 격리된 자동 테스트에서 기능별로 연결한다.
4. **운영 수용과 배포** — 저장소의 장애 복구와 실제 내구성 수용을 마친 뒤 Manager 진입점의 Store 소유와 실제 원격 발송을 연결한다. 독립 빌드한 서비스의 배포 호환성과 실제 텍스트 생성을 검증한다. [단계별 완료 조건](docs/roadmap/first-release.md#개발-단계와-완료-조건)

Agent의 접수·종결·차단 기록은 인스턴스 생존 기간 동안 보존한다. 완료 Job·Event의 보존 기간과 Agent의 기록 용량 관리는 후속 설계 과제다. 실행량이 늘어날 때는 다중 Agent 스케줄링, MariaDB 기반 상태 저장, Redis Streams를 통한 작업 전달을 검토한다. Kubernetes Job과 Python Task Runtime은 같은 실행 규약으로 연결할 수 있는 확장 후보다.
