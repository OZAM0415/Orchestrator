# 오류 계약과 HTTP 응답 처리

[ADR 0009](../adr/0009-error-contracts-and-http-responses.md)에서 정한 모듈 경계와 [개발 규칙](../../AGENTS.md#error-handling)을 상태 조회 코드에 적용한다. 내부 분류를 추가할 때는 소유 패키지의 정의와 테스트를 함께 바꾼다. 외부 상태·헤더·JSON·오류 코드는 [통신 계약](communication-contract.md#상태-조회)에서 관리한다.

## 호출자가 무엇을 판단해야 하는가

| 관찰한 사실 | 의미와 대응 |
| --- | --- |
| Manager의 수신 인증 실패 | 요청 처리를 끝낸다. Agent에 연결하지 않는다. |
| Agent의 인증 거절이나 응답 시간 초과 | 해당 Worker의 상태를 확인하지 못했다. Manager는 관찰 오류를 보고하고, 무인증 전환이나 자동 재시도를 하지 않는다. |
| 유효한 상태에서 실행기 미준비 | 조회는 성공했다. 호출자는 `accepting`과 `reason`으로 접수 가능 여부를 확인한다. |
| 처리기가 상태를 구성하지 못함 | 해당 서비스가 안전한 500을 선택한다. 처리 중 얻은 내부 정보는 공개하지 않는다. |
| 응답 쓰기 실패 | 클라이언트가 전체 결과를 받았다고 보장할 수 없다. 이미 시작한 응답에 두 번째 메시지를 붙이지 않는다. |
| 실제 작업의 종결 결과 | 귀속과 증거가 확인된 관찰로 판정한다. 통신 장애만으로 실패·취소·유실을 판정하지 않는다. [ADR 0006](../adr/0006-attempt-dispatch-and-recovery.md)을 따른다. |
| Store의 반영 여부가 불확실함 | 원래 토큰과 입력을 유지하고 권위 상태를 대조한다. 발송·재시도·완료 응답을 보류한다. |

마지막 두 행은 후속 실행 계층이 지킬 기존 계약이다. 현재 상태 조회는 Store나 실행기를 호출해 작업을 변경하지 않는다.

## 소유권과 공개 범위

| 필요한 정보 | 정의 위치와 표현 | 소비 방법 |
| --- | --- | --- |
| 처리 방법이 한 가지인 지역 실패 | 발생 지점의 일반 `error` | 실패를 반환한다. 문자열을 파싱하지 않는다. |
| 같은 조건을 여러 호출자가 식별 | 해당 패키지의 sentinel 오류 | `errors.Is`로 비교한다. 다른 패키지의 분기가 필요할 때만 공개한다. |
| 실패 단계나 헤더 수신 여부 | 소유 패키지의 typed error와 제한된 필드 | `errors.As`로 필요한 타입을 찾고 nil 및 필드의 유효성을 검사한다. 여러 원인이 있는 경우 아래 분류 규칙을 따른다. |
| 제한된 분류값 | 모듈별 이름 있는 타입과 상수 | 조건과 대응을 정의 옆에 적는다. 외부 코드로 변환할 때 허용 목록을 사용한다. |
| 다른 프로세스가 읽는 값 | 요청을 처리하는 서비스의 응답 모델 | 승인된 코드와 고정 메시지만 직렬화한다. Go 오류의 타입 이름, `Error()`, 파일 경로를 전송하지 않는다. |

예를 들어 [Manager 오류 정의](../../internal/manager/errors.go)의 `AgentError`와 `WorkerErrorCode`는 Go 호출자가 볼 수 있지만 분류 상수와 `cause`는 Manager 내부에서 관리한다. [응답 실패](../../internal/httpresponse/error.go)는 `Failure.Stage()`로 작성 단계를 알리고 원인을 `Unwrap()`으로 제공한다. [Store 오류](../../internal/store/errors.go)의 `errorKind`와 `storeError`는 비공개다. `Kind()`가 반환하는 문자열을 외부 API 코드로 복사하지 않는다. 모든 패키지에 `errors.go`를 의무화하지 않는다.

### 원인 전달과 복합 오류

- 문맥을 덧붙일 때 `fmt.Errorf`와 `%w`를 사용한다. 감싸기만 해도 원인의 문자열이 출력될 수 있다. 외부 입력이 섞일 수 있는 경계에서는 안전한 `Error()`와 원인 조회용 `Unwrap()`을 분리한다.
- 독립된 작업 오류와 정리 오류는 `errors.Join`으로 함께 전달할 수 있다. `errors.Is`는 일부 원인의 존재를, `errors.As`는 일치하는 첫 타입을 알려 준다. 어느 쪽도 나머지 원인을 무시해도 된다는 근거가 되지 않는다. 여러 `%w`를 사용한 오류도 복합 오류다.
- [Manager 처리기](../../internal/manager/handler.go)는 `asAgentError`로 단일 원인 체인만 따라간다. 구체적인 `*AgentError`를 만나기 전 `Unwrap() []error`를 만나면 분류를 거절한다. `errors.Join`에 원소가 하나만 있어도 같다. 각 단계에서 nil 포인터의 `Unwrap` 호출을 피한다. 최초 분류의 코드와 `Reachable`이 [Worker 표](communication-contract.md#manager-응답)에 맞아야 한다. 이미 유효한 분류 아래의 원인은 진단용이므로 중첩 원인으로 외부 코드를 바꾸지 않는다.
- 예를 들어 `errors.Join(workerFailure, localFailure)`는 순서를 바꿔도 내부 실패다. 빈 코드, 미등록 코드, 모순된 조합, `error` 인터페이스에 담긴 nil 포인터도 같은 처리를 한다. 호출자 요청이 유효하면 500을 보내고, 취소됐으면 내부 실패 기록만 남긴다.
- [AgentClient](../../internal/manager/agent_client.go)는 전송 계층의 기한 초과를 `errors.Is`와 `net.Error` 검사로 분류한다. 이때 헤더 수신 전후를 구분한다. 이 규칙은 한 번의 하위 호출에만 사용한다. 여러 작업의 재시도 가능성으로 일반화하지 않는다.

## HTTP 응답 작성 경계

`internal/httpserver`가 `internal/httpauth`와 `internal/httpresponse`를 조립한다. 두 하위 패키지는 각각 Go 표준 라이브러리만 사용한다. Domain과 Store는 이 경로에 의존하지 않는다.

1. [StatusRoute](../../internal/httpserver/status.go)가 캐시 금지와 Host 검사를 담당한다. `Inbound.Wrap`에는 실제 처리기와 거절 응답 함수를 모두 전달한다. 함수가 빠진 구성은 기동 단계에서 실패한다. 인증 모듈은 거절 시 상태·코드·고정 메시지와 필요한 챌린지를 선택한다. 응답 쓰기가 실패해도 업무 처리기를 호출하지 않는다.
2. Manager와 Agent가 공개할 값과 오류를 결정한다. [RespondStatus와 RespondError](../../internal/httpserver/response.go)는 요청이 이미 취소된 경우 응답을 시작하지 않는다. `RespondError`에는 신뢰하는 공개 값만 전달한다.
3. [WriteJSON](../../internal/httpresponse/response.go)은 아직 응답을 시작하지 않은 Writer와 본문을 허용하는 최종 상태를 전제로 한다. 작은 응답 전체를 `json.Marshal`로 직렬화하고 기존 줄바꿈을 붙인다. 성공한 뒤에만 `Content-Type`을 설정하고 `WriteHeader`와 `Write`를 한 번씩 호출한다. 앞서 준비한 인증·캐시 헤더는 유지한다. `WriteError`는 고정 오류 구조로 같은 경로를 사용한다.
4. HEAD는 GET 처리기를 통과하며 실제 HTTP 서버가 본문을 생략한다. 405는 `ServeMux`가 처리한다. 스트리밍, 본문 금지 상태, 이미 시작한 응답에는 이 Writer를 사용하지 않는다. [생존 확인](../../internal/healthz/handler.go)은 고정 JSON을 한 번 쓰고 바이트 수와 오류를 직접 검사한다.

| 실패 단계 | 호출자의 동작 |
| --- | --- |
| `StageEncode` | Writer가 헤더나 본문을 건드리지 않았다. 정상 조회 응답의 최상위 실패가 이 단계이고 요청이 유효할 때만 해당 경로의 고정 500을 한 번 시도한다. 오류 응답 자체에는 대체 응답을 반복하지 않는다. |
| `StageWrite` | 헤더가 확정됐다. 수락된 바이트가 0이어도 종료한다. 반환 오류 없이 길이가 부족하면 `io.ErrShortWrite`로 처리한다. 중첩 원인에 `StageEncode`가 있어도 다시 쓰지 않는다. |
| 대체 500도 실패 | `writeStatus`가 원래의 안전한 `Failure`와 추가 `Failure`를 순서대로 결합한다. 양쪽 원인을 `errors.Is`로 확인할 수 있다. 이 함수가 만든 순서가 보장된 쌍에서만 첫 실패를 대표 단계로 기록한다. |

`Write` 성공은 Writer가 바이트를 받아들였다는 뜻이다. 버퍼를 비우는 과정의 실패나 클라이언트의 실제 수신까지 처리기가 확인할 수는 없다.

## 취소와 로그

한 원인을 처리하는 경계에서 한 번만 기록한다. 설정된 로그 레벨에 따라 출력이 걸러질 수 있다. 경로는 라우터가 부여한 고정값을 사용한다. 요청 URL, 쿼리, 헤더, 인증정보, 파일 경로, 원격 본문, 프롬프트, 결과 원문과 임의의 오류 문자열을 필드에 넣지 않는다.

| 경계 | 수준과 이벤트 | 기록 조건 |
| --- | --- | --- |
| Manager | WARN `agent.status.failed` | 검증한 Worker 코드와 `reachable`. 하위 자체 기한 만료도 포함한다. |
| Manager | ERROR `workers.failed` | 로컬 실패 또는 유효하지 않은 Worker 분류 |
| Agent | ERROR `status.failed` | 상태 공급자가 유효한 상태를 만들지 못함 |
| 상태 응답 | ERROR `http.response.encode_failed` | `intended_status`는 최초 작성하려던 값이다. `fallback_failed`는 대체 시도도 실패한 경우에만 참이다. 거짓이어도 전송 성공을 보장하지 않는다. |
| 상태·거절·생존 응답 | WARN `http.response.write_failed` | 확정한 `status`와 고정 경로. 단독 요청 취소를 제외한 전송 실패 또는 짧은 쓰기 |

`callerCanceled`는 부모 요청이 취소됐고 단일 원인 체인이 해당 `Context.Err()`에 도달할 때만 조회 실패 로그를 생략한다. 잘못된 Worker 분류나 별개 원인이 함께 있으면 기록한다. 부모 요청이 유효한 동안 하위 조회 기한이 만료되면 Worker 오류를 반환한다. 이미 시작한 쓰기에서는 Writer가 부모 요청의 취소 오류 자체를 반환한 경우만 로그를 생략한다. 취소 도중 발생한 직렬화 실패, 복합 쓰기 오류와 짧은 쓰기는 계속 기록한다.

정상 조회와 예상한 수신 거절에 별도 요청 로그를 추가하지 않는다. 내부 실패를 보고하는 중 오류 응답 전송까지 실패하면 서로 다른 두 사건을 구분한다. 기동·종료 오류와 종료 코드 정책은 [개발 규칙](../../AGENTS.md#error-handling)을 따른다.

## 저장 명령의 결과 해석

후속 호출자는 [명령 반환값](../../internal/store/changes.go)의 `CommandResult.Outcome`, `Receipt`, 반환 `error`와 저장소의 건강 상태를 함께 확인한다. [명령과 대조의 차이](state-store.md#대조-결과와-명령-응답) 및 [복구와 운영 승인](state-store.md#복구와-운영-승인)을 따른다.

- `CommandCommitted`와 증표가 있으면 정리 오류가 동반돼도 변경은 확정됐다. 같은 변경을 다시 수행하지 않는다. 이후 접근은 차단될 수 있다.
- `CommandReplayed`는 과거 확정 증표다. `CommandUnchanged`와 `CommandExistingAdmission`은 새 커밋을 만들지 않는다. `CommandRejected`는 이번 제출에 대한 거절이다.
- `CommandNotApplied`와 장치 오류에 따른 차단은 동시에 가능하다. 새 시도 전에는 건강 상태와 최신 기반 및 도메인 Guard를 다시 확인한다.
- `CommandUncertain`이면 원래 토큰과 입력을 보존한다. 저장소가 차단됐다면 복구와 새 운영 승인으로 `READY` 상태를 확보한 뒤 [ResolveCommit](../../internal/store/resolve.go)의 결과와 사유를 확인한다. `ResolutionUncertain`은 증표 만료나 미래 기반처럼 `error == nil`일 때도 가능하다. 자동 재실행하지 않는다. `ResolutionConfirmed`는 과거 반영 증거이고 `ResolutionNotApplied`는 확인한 경계에서의 미반영이다. 어떤 대조 결과도 현재 발송 자격을 부여하지 않는다.

[ADR 0007](../adr/0007-state-store-durability.md)의 운영 승인 및 내구성 수용 조건을 유지한다. Store 분류를 서비스에 공개하는 범위는 R02에서, Job API 매핑은 R03에서 각각 검토한다.

## 검증과 코드 탐색

```sh
go test -count=1 ./internal/httpresponse ./internal/httpserver ./internal/healthz
go test -count=1 ./internal/httpauth ./internal/agent ./internal/manager
go test -v -count=1 ./internal/manager -run 'Test(StatusFailureResponses|WorkersRejectsInvalidFailureContracts|WorkersDeadlineOwnership)$'
go test -v -count=1 ./internal/httpserver -run 'Test(StatusFallbackPreservesBothFailures|CancellationDuringWrite)$'
```

[실제 HTTP 연동](../../internal/manager/workers_integration_test.go)에서 Agent 내부 500과 이를 관찰한 Manager의 200을 비교한다. [쓰기 실패 테스트](../../internal/httpserver/response_test.go)에서는 실제 네트워크로 재현하기 어려운 전송 바이트 수와 오류 반환을 제어한다. 정상 요청과 인증 거절을 직접 확인하려면 [R01 실행 실습](http-authentication-walkthrough.md)을 따른다.
