# R01 인증 따라가기

이 실습은 로컬 루프백의 두 HTTP 프로세스만 사용한다. State Store, Docker, 실제 실행기가 필요 없다. [인증 설계](http-authentication.md)와 [상태 응답 계약](communication-contract.md#상태-조회)을 함께 읽으면 정상·실패 응답을 구분할 수 있다.

## 1. 실제 바이너리 만들기

Go 1.24 이상, Bash, curl, OpenSSL이 있는 환경을 가정한다. 저장소 루트에서 시작한다. 실행 파일과 연습용 비밀은 저장소 밖의 새 디렉터리에 둔다.

```bash
set +x
umask 077
work=$(mktemp -d /tmp/orchestrator-r01.XXXXXXXX) &&
  go build -o "$work/" ./cmd/agent ./cmd/manager &&
  cd "$work" && pwd
```

빌드 성공 후 표시된 디렉터리를 확인한다. 나머지 두 터미널도 같은 디렉터리로 이동한다. 8091과 8080 포트가 비어 있어야 한다. 아래 `env -i`는 연습용 프로세스가 셸에서 설정한 기존 자격을 상속하지 않게 한다. 실제 배포에서는 필요한 환경변수를 명시적으로 관리한다.

## 2. 기본 동작과 거절 처리

첫 터미널에서 Agent를 시작한다.

```bash
env -i ./agent
```

두 번째 터미널에서 Manager를 시작한다.

```bash
env -i ./manager
```

세 번째 터미널에서 요청한다. `-q`는 개인 curl 설정을 읽지 않고, `--noproxy '*'`는 프록시를 거치지 않게 한다. `-i`로 상태 코드와 헤더도 본다.

```bash
curl -q --noproxy '*' -i http://127.0.0.1:8091/v1/status
curl -q --noproxy '*' -i http://127.0.0.1:8080/v1/workers
curl -q --noproxy '*' -i -H 'Host: invalid.example' http://127.0.0.1:8080/v1/workers
curl -q --noproxy '*' -i -H 'Host: invalid.example' http://127.0.0.1:8080/healthz
curl -q --noproxy '*' -i -H 'Authorization: unexpected' http://127.0.0.1:8091/v1/status
```

| 요청 순서 | 확인할 값 |
| --- | --- |
| 1, 2 | 200과 같은 `agent_instance_id`. 실행기가 없으므로 `executor_ready=false`, `accepting=false`, `reason=NOT_READY` |
| 3 | 400 `INVALID_HOST`. Manager가 Agent 호출 전에 종료 |
| 4 | 200과 `{"status":"ok"}`. 생존 확인은 상태 조회 정책과 독립 |
| 5 | 400 `UNEXPECTED_AUTHORIZATION`. 인증을 잘못 구성한 호출자가 성공으로 오해하지 않게 함 |

두 번째 터미널에서 Manager만 Ctrl+C로 종료한다. Agent를 실행해 둔 채 다음처럼 Manager를 다시 실행해도 같은 Agent ID가 보여야 한다.

```bash
env -i ./manager -auth=none -agent-url=http://localhost:8091 -agent-timeout=750ms
```

이제 두 프로세스를 모두 Ctrl+C로 종료한다. 종료 로그에 `server.shutdown.completed`가 있는지 확인한다.

## 3. 서비스별 Bearer 검증

세 번째 터미널에서 연습용 파일을 생성한다. 반드시 앞서 만든 개인 실습 디렉터리인지 확인한다. 명령 추적이나 curl 상세 로그를 켜지 않는다.

```bash
set +x
umask 077
openssl rand -hex 32 > agent.key
openssl rand -hex 32 > manager.key
```

첫 터미널에서 Agent 토큰 파일을 CLI 경로로 지정한다.

```bash
env -i ./agent -auth=bearer -agent-token-file="$PWD/agent.key"
```

두 번째 터미널에서는 환경변수와 CLI를 함께 사용한다. Agent와 Manager가 읽는 Agent 키의 내용이 같아야 한다.

```bash
env -i ORCHESTRATOR_AUTH=bearer ORCHESTRATOR_AGENT_TOKEN_FILE="$PWD/agent.key" \
  ./manager -manager-token-file="$PWD/manager.key"
```

세 번째 터미널의 Bash에서 실행한다. `printf` 내장 명령과 `-H @-`를 사용해 실제 키를 curl 인수에 넣지 않는다.

```bash
set +x
curl -q --noproxy '*' -i http://127.0.0.1:8091/v1/status
curl -q --noproxy '*' -i http://127.0.0.1:8080/v1/workers
printf 'Authorization: Bearer %s\n' "$(<agent.key)" |
  curl -q --noproxy '*' -i -H @- http://127.0.0.1:8080/v1/workers
printf 'Authorization: Bearer %s\n' "$(<manager.key)" |
  curl -q --noproxy '*' -i -H @- http://127.0.0.1:8080/v1/workers
```

앞 세 요청은 401과 `WWW-Authenticate: Bearer`를 반환한다. 마지막 요청은 200이며 Worker에 재기동된 Agent의 새 ID가 보인다. 200 응답에서도 반드시 `workers[0].status`와 `error_code`를 확인한다.

### Agent 자격 불일치 재현

Manager만 종료하고 세 번째 터미널에서 별도의 연습용 키를 만든다.

```bash
umask 077
openssl rand -hex 32 > alternate.key
```

두 번째 터미널에서 Manager의 송신 키만 바꾼다.

```bash
env -i ./manager -auth=bearer -manager-token-file="$PWD/manager.key" \
  -agent-token-file="$PWD/alternate.key"
```

Manager 키로 앞의 마지막 요청을 다시 보낸다. HTTP 200 응답에서 다음 내용을 확인한다.

```json
{"workers":[{"reachable":true,"status":null,"error_code":"AGENT_AUTH_FAILED"}]}
```

두 프로세스를 종료하고 연습용 키와 실행 파일은 실습 디렉터리에서 정리한다. 운영 비밀이나 저장소 파일을 실습에 사용하지 않는다.

## 4. 코드에서 확인할 동작

### 시작 시 설정과 정책 생성

1. [Manager 설정](../../cmd/manager/config.go)과 [Agent 설정](../../cmd/agent/config.go)의 `parseConfig`가 각자 지원하는 플래그를 등록한다. 두 서비스가 공통으로 쓰는 [serviceconfig](../../cmd/internal/serviceconfig/options.go)는 `cmd/internal` 아래에 있어 실행 명령만 가져다 쓸 수 있다.
2. `(*Option).Bind`는 `flag.Func`에 함수를 등록한다. 이 함수는 입력이 들어오면 원래 Option의 값과 지정 여부를 변경하므로 포인터 수신자를 사용한다. 읽기 전용 `Option.Resolve`는 작은 값을 복사하는 값 수신자를 쓴다. 빈 문자열을 명시한 경우와 미지정을 구분해야 낮은 우선순위 설정으로 잘못 돌아가지 않는다.
3. `serviceconfig.Parse`는 표준 파서의 원문 진단을 숨긴다. `missingValue`는 값이 필요한 옵션이 바로 다음 인증 플래그를 소비하는 경우를 거절한다. 정상 도움말은 0, CLI 구문 오류는 2, 인증 조합이나 파일 등 설정 오류는 1로 끝난다.
4. `(*config).loadEnvironment`는 `AuthMode`가 반환한 방식과 명시 여부를 분리해 저장한다. `none, false`와 `none, true`의 차이는 비루프백 주소에서 드러난다. `Token`은 공급원 충돌을 먼저 확인한다. [ReadTokenFile](../../internal/httpauth/credential.go)은 크기를 제한해 읽고 반환 전에 파일을 닫는다. 운영자가 파일을 교체해도 이미 기동한 객체는 변하지 않는다.
5. [NewInbound와 NewOutbound](../../internal/httpauth/policy.go)가 불변 정책을 만든다. 수신자는 비교용 해시를 보관하고 송신자는 요청마다 새 헤더를 만들기 위해 Agent 전용 자격을 보관한다. SHA-256은 여기에서 비교 길이를 맞추는 데 쓰인다. 토큰을 암호화하거나 약한 비밀의 추측을 방지하는 기능은 없다.
6. [Agent의 run](../../cmd/agent/main.go)은 [NewStatusProvider(nil)](../../internal/agent/status.go)을 한 번 호출한다. `nil`은 실행기 정보 공급원이 연결되지 않았다는 뜻이다. 생성된 Provider는 프로세스가 종료될 때까지 ID를 보존한다. [Manager의 run](../../cmd/manager/main.go)은 [NewAgentClient](../../internal/manager/agent_client.go)에서 목적지를 검증하고 전송 객체를 만든다. 핸들러 준비가 실패하면 수신 포트를 열지 않는다.

### 정상 요청 한 건 추적

1. [Manager NewHandler](../../internal/manager/handler.go)가 만든 `http.ServeMux`는 메서드와 경로로 Handler를 고른다. `http.Handler`는 `ServeHTTP` 메서드를 요구하며 `http.HandlerFunc`는 일반 함수를 이 인터페이스에 맞춘다.
2. [StatusRoute](../../internal/httpserver/status.go)와 `Inbound.Wrap`이 실제 처리기를 감싼다. 이런 함수를 미들웨어라고 한다. 캐시 금지와 Host 검사 후 Bearer 방식에서는 [requireBearer](../../internal/httpauth/bearer.go)가 헤더를 확인하고 성공하면 다음 처리기를 호출한다. 거절하면 `WWW-Authenticate`를 설정하고 기동 시 전달받은 `RejectFunc`를 호출한다. [RespondError](../../internal/httpserver/response.go)가 응답을 쓰는 동안 문제가 생겨도 업무 처리기로 넘어가지 않는다.
3. `workersHandler`는 `StatusClient`의 `Status(context.Context)` 한 메서드만 사용한다. `*AgentClient`는 별도 선언 없이 이 메서드로 인터페이스를 만족한다. 단위 테스트에서는 작은 대역을, 연동 테스트에서는 실제 Client를 연결한다.
4. `(*AgentClient).Status`는 `r.Context()`에서 `context.WithTimeout`으로 기한을 파생한다. 상위 요청이 먼저 취소되면 하위 요청도 취소된다. `defer cancel()`과 `defer resp.Body.Close()`는 조기 반환 시에도 타이머와 응답 자원을 정리한다. 요청과 헤더는 호출마다 새로 만든다.
5. `Outbound.Apply`가 Agent 전용 헤더를 적용하고 `RoundTrip`이 전송한다. 전송 객체는 여러 요청이 공유한다. 이 프로젝트는 유휴 연결의 예기치 않은 데이터가 표준 로그에 남는 것을 막기 위해 `DisableKeepAlives`를 켠다. 전송 객체를 재사용해도 TCP 연결은 요청마다 닫힌다.
6. [Agent의 serveStatus](../../internal/agent/handler.go)는 인증을 통과한 뒤 `StatusProvider.Status`로 상태를 읽고 `RespondStatus`를 호출한다. [WriteJSON](../../internal/httpresponse/response.go)은 `json.Marshal`로 본문을 완성한 다음 헤더와 본문을 쓴다. 동시 요청마다 상태를 계산하며 슬롯을 예약하지 않는다. 향후 `AvailabilitySource.Snapshot` 구현은 동시 호출에 안전해야 한다.
7. Manager는 응답을 16 KiB보다 한 바이트 더 읽을 수 있도록 제한해 초과를 구분한다. [agentapi.DecodeStatus](../../internal/agentapi/status.go)가 JSON을 검사해 타입으로 복원하고 Manager가 검증한 상태만 다시 직렬화한다.

### 오류 요청 한 건 추적

위 실습에서 송신용 Agent 키만 바꾼 경우 Manager의 수신 인증은 성공한다. Agent는 헤더 검증에서 401을 반환하며 실행기 상태를 읽지 않는다. Manager는 이미 응답 헤더를 받았으므로 `reachable=true`다. `AgentClient.Status`가 `*AgentError`를 반환하면 `workersHandler`는 [asAgentError](../../internal/manager/errors.go)로 단일 오류 체인과 코드·헤더 수신 여부 조합을 검사한다. 검증된 `AGENT_AUTH_FAILED`와 `reachable=true`를 한 번 기록하고 Worker 오류를 HTTP 200에 담는다. Agent 본문이나 비밀은 전달하지 않는다.

기한 만료와 네트워크 오류에는 `Unwrap`으로 원인을 보존해 `errors.Is`와 `errors.As`가 검사할 수 있다. 송신 정책을 적용할 수 없는 내부 오류는 요청을 전송하기 전에 종료하고 Manager 500으로 처리한다. 호출자가 이미 취소한 요청은 응답을 새로 작성하지 않는다.

## 5. 테스트 코드 탐색

저장소 루트에서 아래 명령을 실행한다. `-count=1`은 캐시된 성공 결과의 재사용을 막고 `-race`는 실행 중 발생하는 메모리 접근 경쟁을 검사한다.

```bash
go test -count=1 ./internal/httpauth ./cmd/internal/serviceconfig
go test -count=1 -v -run 'TestWorkersAuthenticationModes|TestUnauthenticatedStatusHost' ./internal/manager
CGO_ENABLED=1 go test -race -count=1 ./...
```

[실제 HTTP 연동 테스트](../../internal/manager/workers_integration_test.go)는 두 서버를 로컬에 띄우고 인증 조합, 헤더 분리, 하위 호출 횟수와 취소를 확인한다. [설정 테스트](../../cmd/internal/serviceconfig/options_test.go)는 입력의 명시 여부와 오류 비노출, 원격 노출 경고를 실제 서비스 주소를 외부에 열지 않고 확인한다.
