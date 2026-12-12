# State Store 계약

**상태** 채택된 설계. [영속 모델과 초기화·소유권](#persistence-model-구현-범위), [명령별 원자적 저장과 접수](#원자적-저장-및-접수-구현-범위), [커밋 복구와 로컬 관리](#커밋-복구와-로컬-관리)를 구현했다. Manager 서비스 연결과 실제 전원 장애 수용은 후속 단계다.

**관련 작업** [Issue #48](https://github.com/OZAM0415/Orchestrator/issues/48) · [Issue #52](https://github.com/OZAM0415/Orchestrator/issues/52) · [Issue #54](https://github.com/OZAM0415/Orchestrator/issues/54) · [ADR 0007](../adr/0007-state-store-durability.md) · [Core Domain 검증과 인계](domain-verification.md#완료-판정과-milestone-03-인계)

## 적용 범위와 책임

초기 State Store는 단일 Manager가 소유하는 로컬 전체 JSON 스냅샷이다. Job별 파일은 여러 파일에 걸친 접수 및 전역 인덱스의 원자적 확정이 필요하다. WAL은 재생과 체크포인트를, 임베디드 DB는 엔진과 의존성 운영을 추가한다. 전체 파일은 쓰기마다 직렬화·복사·동기화 비용을 지불하는 대신 Job·Attempt·Event·접수 키를 같은 교체에서 확정한다. 운영 지원 목표는 동기화 동작을 검증한 Linux 로컬 ext4 볼륨이다.

| 경계 | 책임 |
| --- | --- |
| Core Domain | `NewInitialJobRecord`로 최초 접수를 구성한다. 명령별 `With*`가 현재 상태에 따라 Guard와 변경을 계산하고 기존 이력 및 불변 조건을 보존한다. `JobRecord.Validate()`는 주어진 레코드의 정합성을 확인한다. |
| State Store | 권위 있는 최신 조회, 기반 일치, 개별 레코드와 전체 스냅샷의 정합성, 종류별 전역 ID·접수 키의 고유성, 원자적 저장과 내구성, 확정 증표의 대조를 담당한다. |
| Manager 접수·실행 경계 | 정규화, 모듈·정책 판단, ID와 명령 시각 발급, 외부 관찰 및 증거 검증을 담당한다. 확정된 최신 상태와 실행 Guard를 사용하여 발송·조회·취소·재시도를 판단한다. |
| platform-api | 사용자 인증, 사용자별 멱등성 키, Job 소유권을 관리하고 Manager 내부 접수 UUID를 전달한다. |

JobID·AttemptID·EventID는 종류별로 전체 저장소에서 고유하다. AgentInstanceID는 바인딩에서 재사용될 수 있다. 조회용 인덱스는 전체 검증을 마친 스냅샷에서 재구성한다. [도메인 불변 조건](domain-invariants.md#inv-01inv-20의-정의) · [ADR 0003](../adr/0003-input-validation.md) · [ADR 0004](../adr/0004-job-ownership.md)

## 변경 경계와 최신성

- `Create`와 `Open`은 별도 진입점이다. `Get`과 `List`는 한 확정 스냅샷에서 얻은 분리된 레코드 사본과 `StoreID`·`StoreRevision`을 반환한다. `List`는 저장된 JobID 순서를 사용한다. `Close`는 신규 접근을 막고 진행 중인 내부 저장 작업을 정리한 뒤 소유권을 해제한다.
- 기존 Job 변경은 최초 바인딩, 대상 재선정, 전송 승인, 관찰, 취소 요청, 취소 완료, 업무상 재시도에 대응하는 명령별 진입점을 둔다. 공통 비공개 저장 경계에서 최신 확정 레코드에 대응하는 `With*`를 적용한다. 신규 접수는 [접수 계약](#접수-멱등성)에서 `NewInitialJobRecord`를 사용한다.
- `JobRecord.Validate()`는 시점 정합성을 검증한다. 이전 실행 정책·이력·종결 결과를 바꿀 권한은 명령의 Guard가 결정한다. 따라서 호출자가 조립한 `JobRecord`를 교체하거나 후보를 임의로 만드는 공개 콜백은 제공하지 않는다.
- 변경 기반은 `(StoreID, StoreRevision)` 쌍이다. Revision이 같아도 StoreID가 다르면 적용하지 않는다. 전역 Revision은 같은 Job의 경쟁과 다른 Job의 변경을 같은 방식으로 구분한다. 갱신 시에는 최신 상태를 로드하고 해당 Guard를 다시 판단한다. `Generation`, `BindingRevision`은 각각 업무상 시도와 Attempt 내 대상 바인딩의 식별자다.
- 프로세스 내부 Mutex가 최신 상태 확인, 명령 계산, 저장과 공개를 직렬화한다. 고정 `state.lock`에 배타적 비차단 `flock`을 얻은 프로세스만 저장소를 소유한다. 고정 파일을 교체하거나 삭제하지 않으며 `Close`에서도 잠금만 해제한다. 교체되는 스냅샷 파일의 inode는 잠금 대상으로 쓰지 않는다. 잠금 충돌은 열기 실패다. 소유 프로세스는 자식에게 잠금 디스크립터를 넘기지 않는다.
- `CheckStartEligibility`와 `CheckAttemptRedispatch`는 읽기 전용 자격 검사다. 저장소는 명령을 처리하면서 외부 네트워크나 실행기를 호출하지 않는다. 영속화 이후의 최신 상태 확인과 실제 발송 사이에 남는 경합은 [통신 계약](communication-contract.md#지연-시작-차단과-tombstone)을 적용한다. [Core Domain의 통합 후보](domain-invariants.md#go-통합-변경-후보) · [Linux flock](https://man7.org/linux/man-pages/man2/flock.2.html)

## 영속 형식

### 파일과 체크섬

본 파일은 `state.json`이다. 최상위 객체에는 객체 값인 `snapshot`과 소문자 16진수 64자리 문자열인 `sha256` 두 키만 둔다. SHA-256의 입력은 **파일에 쓰인 `snapshot` 값의 여는 `{`부터 닫는 `}`까지의 정확한 바이트**다. 내부 공백·이스케이프는 포함하며, 바깥 키와 키 사이의 공백, 체크섬 문자열 및 최종 개행은 제외한다. 아래 스냅샷 필드 전부가 해시 범위에 포함된다.

작성기는 저장 DTO를 한 번 인코딩하고 해시한 바이트를 그대로 바깥 객체에 삽입한다. 해시 뒤에 객체 재마샬링, 들여쓰기 변경, 이스케이프 치환을 하지 않는다. 로더는 단일 객체의 문법과 문자열, 키 중복, 정확한 외부 키와 자료형, EOF를 확인해 원시 바이트 범위를 얻는다. 원시 바이트에서 체크섬을 대조하고, 그다음 스키마와 DTO, 도메인 및 전체 관계를 검증한다. 검증에 실패한 본 파일은 원본을 보존한다.

체크섬은 우발적 손상을 검출한다. 데이터의 진위, 저장 장치의 내구성이나 유효한 과거 파일로의 롤백 검출을 제공하지 않는다. 토큰의 **명령 지문**과 접수의 **요청 비교**는 각각 별도의 계약이다. [Go 1.24 인코더](https://github.com/golang/go/blob/go1.24.0/src/encoding/json/encode.go)

### 필드와 공통 자료형

SchemaVersion 1은 아래에 나열한 대소문자와 정확히 일치하는 키를 사용한다. 나열된 키는 필수이며 `?`가 붙은 값만 `null`을 허용한다. 필드가 빠진 상태와 명시적 `null`은 구분한다. 작성기는 다음 표의 순서로 키를 쓰며 들여쓰기와 항목 사이의 공백은 넣지 않는다. 문자열은 Go 1.24 표준 JSON 문자열 인코딩을 사용한다. 로더는 체크섬을 실제 저장 바이트와 비교하며 객체 키의 순서에 의존하지 않는다.

| 표기 | 저장 표현과 범위 |
| --- | --- |
| `Text`, `ID` | 유효한 UTF-8 및 Unicode 스칼라의 JSON 문자열. ID는 비어 있지 않아야 하며 일반 도메인 ID의 추가 형식은 강제하지 않는다. 선택적 의미를 빈 문자열로 표현하는 도메인 상태·사유 필드는 기존 검증을 따른다. |
| `StoreID`, `Digest` | StoreID는 새 계보마다 발급하는 0이 아닌 128비트 값의 소문자 16진수 32자리 문자열이다. Digest는 256비트 소문자 16진수 64자리 문자열이다. |
| `I64`, `U64`, `U32` | JSON 십진 정수 토큰이다. 각각 −2⁶³부터 2⁶³−1, 0부터 2⁶⁴−1, 0부터 2³²−1을 허용한다. 소수, 지수, 인용부호로 감싼 숫자와 범위 초과를 거절한다. 부호 없는 타입에는 음수 표기를 허용하지 않는다. 중간 `float64` 변환을 사용하지 않는다. |
| `Time` | 작성기는 UTC `RFC3339Nano`의 `Z` 표기를 쓴다. 로더는 초 단위까지 있는 시각에 `Z` 또는 `+00:00`을 허용한다. 소수부는 점 뒤 1~9자리이며 후행 0을 허용한다. 비UTC 오프셋, 미확인 오프셋 `-00:00`, 쉼표 소수부 및 유효하지 않은 날짜·시각은 거절한다. 나노초까지 같은 순간을 `time.Time.Equal`로 비교한다. UTC 변환 후 정확히 표현할 수 없으면 쓰기를 거절한다. Location과 단조 시계 성분은 저장하지 않는다. 필수 시각의 영값과 옵션 시각의 유효성은 도메인 규칙을 적용한다. |
| `Bytes` | RFC 4648 표준 알파벳과 패딩을 쓰는 Base64 **JSON 문자열**이다. 비정규 패딩·비트·공백, JSON 배열·숫자·객체를 거절한다. `Bytes?`의 `null`과 빈 바이트열의 `""`를 보존한다. |
| `[T]`, `[T]?` | 원소가 `T`인 순서 있는 JSON 배열이다. `[T]?`는 nil 슬라이스의 `null`과 비어 있는 슬라이스의 `[]`를 구분한다. 원소마다 해당 자료형을 검사한다. |

Go 1.24의 표준 `encoding/json`을 사용하되, UTF-8과 JSON 문자열에서 잘못된 surrogate escape를 **치환 전에** 검사한다. 유효한 surrogate 쌍과 실제 U+FFFD를 허용한다. 모든 중첩 객체에서 이스케이프를 해석한 키 이름의 중복을 검사한다. 예를 들어 `"StoreRevision"`과 `"\u0053toreRevision"`의 동시 출현은 오류다. 디코더의 대소문자 완화, 알 수 없는 필드 무시, `null`을 영값으로 받는 동작이나 Base64 대상에 대한 묵시적 자료형 허용에 의존하지 않는다. 지원 스키마는 v1이다. 미지원 버전은 거절하며 마이그레이션 계약은 후속 스키마 도입 전에 정한다. [Go 1.24 디코더](https://github.com/golang/go/blob/go1.24.0/src/encoding/json/decode.go#L42-L94) · [RFC 8259 문자열](https://www.rfc-editor.org/rfc/rfc8259#section-8.2) · [RFC 4648 Base64](https://www.rfc-editor.org/rfc/rfc4648#section-4)

| 객체 | 필드 순서와 자료형 |
| --- | --- |
| `snapshot` | `SchemaVersion: U32` 값 1, `StoreID: StoreID`, `StoreRevision: U64`, `Records: [Record]`, `Admissions: [Admission]`, `RecentCommits: [Receipt]` |
| `Record` | `Job: Job`, `Attempts: [Attempt]?`, `Events: [Event]?` |
| `Job` | `ID: ID`, `Status: Text`, `Execution: Execution`, `RetryPolicy: RetryPolicy`, `CurrentAttemptID: ID`, `RetrySchedule: RetrySchedule?`, `CancelRequestedAt: Time?`, `FinalizedAt: Time?`, `CreatedAt: Time`, `UpdatedAt: Time` |
| `Execution` | `Module: Text`, `ModuleVersion: Text`, `Backend: Text`, `Params: Bytes`, `TimeoutNS: I64` |
| `RetryPolicy` | `MaxAttempts: I64`, `DelayNS: I64`, `Version: Text` |
| `RetrySchedule` | `DecidedAt: Time`, `NotBefore: Time` |
| `Attempt` | `ID: ID`, `JobID: ID`, `Generation: I64`, `Status: Text`, `Bindings: [Binding]?`, `Termination: Termination?`, `CreatedAt: Time`, `UpdatedAt: Time` |
| `Binding` | `Revision: U64`, `AgentInstanceID: ID`, `IntentRecordedAt: Time`, `DispatchAuthorizedAt: Time?`, `Transmission: Transmission?`, `Admission: AdmissionEvidence?`, `RunRef: Text?` |
| `Transmission` | `Kind: Text`, `ObservedAt: Time`, `SentAt: Time?` |
| `AdmissionEvidence` | `Kind: Text`, `ObservedAt: Time`, `AcceptedAt: Time?` |
| `Termination` | `DecidedAt: Time`, `ObservedAt: Time?`, `AgentEndedAt: Time?`, `Result: Bytes?`, `Reason: Reason?`, `Evidence: TerminationEvidence?` |
| `Reason` | `Kind: Text`, `Code: Text`, `Details: Bytes?` |
| `TerminationEvidence` | `Basis: Text`, `BindingRevision: U64`, `Facts: [Fact]?` |
| `Fact` | `Kind: Text`, `Source: Source`, `ConfirmedAt: Time` |
| `Source` | `Kind: Text`, `ID: Text` |
| `Event` | `ID: ID`, `JobID: ID`, `AttemptID: ID?`, `Kind: Text`, `JobStatus: Text`, `AttemptStatus: Text`, `BindingRevision: U64`, `RecordedAt: Time` |
| `Admission` | `Key: Text` 형식 `ozam:<접수 UUID>`, `JobID: ID`, `RequestComparisonVersion: U32` 양수, `NormalizedRequest: Bytes`, `ComparisonContext: Bytes?` |
| `Receipt` | `StoreID: StoreID`, `BaseRevision: U64`, `ResultRevision: U64`, `CommitID: ID`, `FingerprintVersion: U32` 값 1, `Fingerprint: Digest`, `JobID: ID` |

`TimeoutNS`와 `DelayNS`의 단위는 나노초다. 상태와 증거 열거값은 기존 도메인 문자열을 사용한다. Attempt의 `Generation` 양수, 실제 바인딩의 `Revision` 양수, 참조 없음의 0, 필수 증거와 선택값의 상태별 조합은 `Validate()`에서 확인한다. 예를 들어 형식에 nil Attempt 슬라이스를 표현할 수 있어도, 복원 후 Attempt가 없는 Job은 거절한다.

`Records`와 `Admissions`는 각각 JobID와 내부 키의 UTF-8 바이트 순서로 작성한다. `RecentCommits`는 결과 리비전 순으로 작성한다. Job 내부 Attempt·Event·바인딩·Fact 순서는 DTO 배열에 있는 그대로 보존한다. 특히 Event를 `RecordedAt`으로 재정렬하지 않는다.

읽기 경계에서 각 행의 `Job`·`Attempts`·`Events`를 `NewJobRecord`로 복원한 뒤 `Validate()`를 적용한다. 이어 전역 ID, 접수 키와 Job 참조, 증표 연속성과 귀속을 전체 스냅샷에서 확인한다. v1에서 신규 Job은 한 내부 키로만 생성하므로, 복원 시 각 Job에 접수 매핑이 정확히 하나 있는지도 확인한다. 저장 데이터가 읽힌다는 사실은 현재 정책과 다른 `ExecutionSpec`·`RetryPolicy`로 덮어쓸 권한을 부여하지 않는다. [도메인 레코드의 데이터 소유권](../../internal/domain/record.go) · [Event 생성 계약](domain-invariants.md#event-생성-계약)

## 커밋 토큰과 대조

### 토큰과 명령 지문 v1

토큰 키는 `StoreID`, `BaseRevision`, `CommitID` 세 값이다. 호출자는 새로운 논리 명령마다 새 CommitID를 발급한다. 동일 토큰과 원래 명령 입력 및 지문을 함께 보존하여 재제출한다. 같은 의미의 명령이라도 제출 입력을 바꾸면 새 논리 명령으로 다룬다. 예상 결과 리비전은 `BaseRevision + 1`이다. 실제 변경 전에 `uint64` 상한을 검사한다.

지문 v1은 다음 순서로 나열한 바이트를 SHA-256으로 계산한 값이다. 표기 결과는 소문자 16진수 64자리다.

1. ASCII `orchestrator-state-store-command-v1`과 NUL 한 바이트.
2. `StoreID` 문자열, `BaseRevision` U64, `CommitID` 문자열, 아래 표의 명령 이름 문자열.
3. 명령 이름에 해당하는 인자를 표 순서대로 이어 붙인 값.

| 값 | 지문 입력 표현 |
| --- | --- |
| 문자열·ID | U64 길이 뒤에 Go 문자열의 원래 바이트를 붙인다. 저장될 일반 텍스트는 별도로 UTF-8 검증을 통과해야 한다. 이 차이로 사용되지 않는 Event ID의 검증을 지문 계산에서 앞당기지 않는다. |
| `Bytes` | U64 길이와 원래 바이트. 지문 입력에 Base64를 사용하지 않는다. |
| `I64`, `U64`, `U32`, `U8` | 정해진 폭의 big-endian 정수. I64는 2의 보수 표현이다. U8은 1바이트다. |
| `Time`, `Bool` | Time은 UTC `RFC3339Nano` 문자열로 인코딩한다. 영값의 의미는 명령 Guard를 따른다. Bool은 거짓 `0x00`, 참 `0x01`이다. |
| 옵션과 슬라이스 | `?`는 nil일 때 `0x00`, 있을 때 `0x01` 뒤에 값을 쓴다. 슬라이스는 존재할 때 U64 원소 개수와 순서대로 인코딩한 원소를 쓴다. nil 슬라이스와 빈 슬라이스의 지문 입력은 다르다. |
| 구조체 | 필드 이름과 추가 구분자 없이 지정된 필드 순서로 인코딩한다. 위 저장 DTO의 구조체는 같은 필드 순서와 논리 타입을 사용한다. |

| 명령 이름 | 지문 대상 입력의 순서 | 도메인 진입점 |
| --- | --- | --- |
| `admit` | `Key: Text`, `RequestComparisonVersion: U32`, `NormalizedRequest: Bytes`, `ComparisonContext: Bytes?`, `InitialJob: InitialJob` | `NewInitialJobRecord` |
| `attempt_intent` | `Ref: AttemptRef`, `Target: ID`, `At: Time`, `EventIDs: [ID]?` | `WithAttemptIntent` |
| `attempt_reselection` | `Ref: BindingRef`, `NewTarget: ID`, `Proof: ReselectionProof`, `At: Time`, `EventIDs: [ID]?` | `WithAttemptReselection` |
| `attempt_dispatch_authorization` | `Ref: BindingRef`, `At: Time`, `EventIDs: [ID]?` | `WithAttemptDispatchAuthorization` |
| `attempt_observation` | `Observation: Observation`, `Retry: RetryAssessment`, `At: Time`, `EventIDs: [ID]?` | `WithAttemptObservation` |
| `cancel_request` | `JobID: ID`, `At: Time`, `EventIDs: [ID]?` | `WithCancelRequest` |
| `cancel_completion` | `JobID: ID`, `At: Time`, `EventIDs: [ID]?` | `WithCancelCompletion` |
| `retry` | 대상 `JobID: ID`, `ExpectedAttemptID: ID`, `ExpectedGeneration: I64`, `NewAttemptID: ID`, `Retry: RetryAssessment`, `At: Time`, `EventIDs: [ID]?` | `WithRetry` |

| 추가 지문 구조체 | 필드 순서와 자료형 |
| --- | --- |
| `InitialJob` | `JobID: ID`, `AttemptID: ID`, `JobAcceptedEventID: ID`, `AttemptCreatedEventID: ID`, `Execution: Execution`, `RetryPolicy: RetryPolicy`, `At: Time` |
| `AttemptRef` | `JobID: ID`, `AttemptID: ID`, `Generation: I64` |
| `BindingRef` | `AttemptRef: AttemptRef`, `BindingRevision: U64`, `AgentInstanceID: Text` |
| `ReselectionProof` | `Target: BindingRef`, `Fact: Fact` |
| `Observation` | `Target: BindingRef`, `Transmission: TransmissionObservation?`, `Admission: AdmissionEvidence?`, `RunRef: RunRefObservation?`, `Terminal: TerminalReport?`, `Recovery: Recovery?` |
| `TransmissionObservation` | `Evidence: Transmission`, `Relation: U8` 값 0 관계 미확인, 1 같은 요청, 2 다른 요청, `ComparedWith: Transmission?` |
| `RunRefObservation` | `Value: Text`, `Replaces: Text?` |
| `TerminalReport` | `Basis: Text`, `ObservedAt: Time?`, `AgentEndedAt: Time?`, `Result: Bytes?`, `Reason: Reason?`, `Facts: [Fact]?`, `Equivalence: TerminalEquivalence?` |
| `TerminalEquivalence` | `Target: BindingRef`, `Status: Text`, `ReasonKind: Text`, `ReasonCode: Text`, `Confirmed: Bytes`, `Reported: Bytes` |
| `Recovery` | `Facts: [Fact]?`, `TerminalUnavailable: Bool`, `AgentEndedAt: Time?` |
| `RetryAssessment` | `Decision: U8` 값 0 미평가, 1 재시도 허용, 2 재시도 불가, `PolicyVersion: Text`, `JobID: Text`, `AttemptID: Text`, `Generation: I64`, `Status: Text`, `Reason: Reason` |

지문은 후보를 만들기 전에 제출 입력에서 계산한다. 전달된 여분 Event ID도 제출 동일성에 포함한다. 실제 사용 ID 선택과 검증은 기존 `With*`의 책임이다. 암묵적 현재 설정, 결과 스냅샷, 커밋 증표, 로깅 문맥은 입력에 포함하지 않는다. 초기 접수에 실제 사용하려고 준비한 `Execution`과 `RetryPolicy`는 `InitialJob`에 포함한다. 기존 키와 정규화 요청의 일치 여부는 이 지문과 별도로 판정한다. [Core Domain 변경 메서드](../../internal/domain/record_changes.go)

### 기존 Job 변경 요청 처리 순서

이 순서는 기존 Job의 변경 명령에 적용한다. 신규 접수 및 기존 키 재응답은 [접수 멱등성](#접수-멱등성)의 분기를 따른다.

1. 저장소가 권위 있는 상태를 제공할 수 있는지 확인한다.
2. StoreID와 토큰 형식을 확인하고, 제출된 명령의 지문을 다시 계산하여 원래 토큰의 지문 및 버전과 대조한다.
3. 보존된 증표에서 토큰 키를 대조한다.
4. 동일 키와 지문의 확정 증표가 있으면 증표의 JobID가 명령 대상과 일치하고 해당 Job이 현재 확정 스냅샷에 있는지 확인한 뒤 증표를 반환한다. 불일치하거나 Job이 누락됐으면 정합성 장애로 차단한다. 기반 리비전이 오래됐어도 이 대조를 먼저 수행한다.
5. 같은 키의 지문이 다르면 충돌로 거절한다.
6. 새 변경은 기대 리비전과 최신 리비전을 비교한다. 오래된 토큰으로 새 변경을 실행하지 않는다.
7. 최신 레코드에서 기존 명령 및 Guard를 적용한다.
8. 실제 변경이면 후보 전체를 검증하고 Job·Attempt·Event 및 증표를 같은 스냅샷으로 영속 확정한다.

현재 리비전 `R`에서 `RecentCommits`는 `R`에서 끝나는 최근 `min(R, 256)`개 실제 변경이다. 리비전 0에서는 비어 있다. 각 증표는 정확히 하나의 결과 리비전을 차지하고, `BaseRevision + 1 == ResultRevision` 및 현재 StoreID 귀속을 만족해야 한다. 연속성, 토큰 키 중복, 지문 버전과 길이·인코딩, 결과 Job 참조를 검사한다. 기대 구간의 누락이나 잘못된 증표는 손상으로 처리한다. A 뒤 실제 변경 255건까지는 A가 남고, 256건 뒤에는 만료된다.

### 대조 결과와 명령 응답

| 권위 있는 상태에서 확인한 조건 | `ResolveCommit` 판정 |
| --- | --- |
| 예상 리비전의 증표에 같은 토큰 키·지문이 존재 | 원래 변경의 확정 증표를 반환한다. |
| 같은 토큰 키로 지문이 다름 | 토큰 충돌을 반환한다. |
| 같은 계보에서 예상 리비전을 다른 토큰이 확정 | 제출한 변경의 미반영을 확정한다. |
| 본 파일이 검증된 기반 상태에 머물고 이전 쓰기의 늦은 공개가 불가능함 | 확인한 저장 경계에서 미반영을 확정한다. |
| 예상 리비전이 보존 범위보다 오래됐거나 대조에 필요한 권위 있는 상태를 확인할 수 없음 | 반영 불확실을 반환한다. 증표 만료만으로 정상 저장소 전체를 차단하지 않는다. |
| 같은 계보에서 제출한 기반 리비전이 권위 있는 현재 리비전보다 큼 | 현재 기록만으로 대조를 확정할 수 없다. 토큰 주장만으로 저장소를 차단하지 않는다. 이전에 확정한 기반보다 실제 상태가 후퇴했다는 독립 근거가 있으면 권위 상태 장애로 차단한다. |
| 다른 StoreID | 토큰의 계보 불일치를 반환한다. 새 계보의 상태에서 이전 변경을 판정하지 않는다. |
| 권위 있는 현재 리비전과 토큰의 기반이 모두 `MaxUint64` | 후속 리비전이 생길 수 없어 미반영으로 판정한다. 현재 리비전이 더 작으면 미래 기반 규칙을 적용한다. |

미반영 확정은 해당 확인 경계의 사실이다. 이후 별도의 요청까지 차단하는 Tombstone을 남기지 않는다. 만료된 토큰의 쓰기가 오래된 기반으로 거절된 사실과, 그 토큰의 이전 제출이 반영됐는지는 별개다. 유한한 증표로 모든 과거 CommitID나 무변경·거절 명령의 잘못된 재사용을 검출할 수 없다.

일반 변경은 실제 커밋 성공, 미반영 확정 또는 반영 불확실을 구분한다. 정상 도메인 무변경, 기존 접수 반환, 기반 충돌과 유효성 오류는 각각 별도의 명령 응답이다. 무변경과 기존 접수 반환은 Event·Revision·증표를 추가하지 않는다. 반면 Event가 없는 증거 보강도 실제 레코드 변경이면 저장하고 증표를 남긴다. 무변경 응답의 유실은 증표에서 복원할 수 없다.

`ResolveCommit`은 역사적 반영 여부와 증표를 반환한다. 당시의 전체 JobRecord는 보존하지 않는다. 최신 Job 상태와 발송 자격은 권위 있는 `Get`과 현재 Guard로 확인한다. [ADR 0006](../adr/0006-attempt-dispatch-and-recovery.md#결정) · [통합 후보의 Event 생성 계약](domain-invariants.md#event-생성-계약)

## 접수 멱등성

Manager는 ADR 0003·0004에 따라 `ozam:<접수 UUID>`와 기본값 적용 전 정규화 요청을 준비한다. UUID는 소문자 하이픈 표기이며, 옵션의 생략과 기본값의 명시를 비교 데이터에서 구분한다. 요청 비교 계약 버전을 스키마 버전과 독립적으로 관리한다. 기존 키 응답에는 원래 요청 또는 저장된 비교 버전으로 손실 없이 대조할 수 있는 입력을 사용한다. 현재 버전으로 먼저 변환해 판정에 필요한 명시·생략 정보를 버리지 않는다. 비교 시 최초의 모듈 계약 같은 맥락이 필요하면 버전화한 `ComparisonContext`에 보존한다.

1. 저장소 운영 가능 여부와 요청의 StoreID를 확인한다. 신규 변경 토큰이 함께 왔으면 제출 입력에서 지문을 재계산하고 보존 중인 동일 토큰과의 충돌을 검사한다. 동일 `admit` 토큰과 지문의 확정 증표가 있으면 제출한 내부 접수 키의 매핑이 있어야 한다. 매핑의 JobID, 증표의 JobID, 원래 `InitialJobInput`의 JobID가 모두 일치하고 해당 Job이 현재 확정 스냅샷에 있어야 한다. 매핑 누락, JobID 불일치, 참조 Job 누락은 정합성 장애로 처리하여 저장소를 차단한다. 모두 일치하면 증표를 원래 확정의 근거로 사용하고 기존 키의 요청 비교로 이어간다. 접수 명령은 재실행하지 않는다.
2. 같은 계보에서 기존 키의 현재 매핑을 찾는다. 당시 비교 계약에서 같은 요청이면 **최신 권위 있는 Job**을 반환한다. 다른 요청은 충돌로 거절한다. 이전 비교 버전을 해석할 수 없으면 동일성을 확정하지 않는다. 기반 리비전이 달라졌거나 토큰 증표가 만료돼도 기존 키의 재응답은 가능하다. 확정 증표가 없는 기존 키 조회는 제출된 신규 JobID와 무관하게 요청을 대조한다. 이 경로에서 현재 기본값이나 신규 정책 판단을 다시 적용하지 않는다.
3. 키가 없으면 신규 쓰기 토큰과 최신 기반이 있을 때만 진행한다. 만료된 토큰이나 토큰 없는 기존 키 조회는 신규 접수에 사용할 수 없다. Manager 접수 경계는 한 요청과 한 설정 스냅샷에서 정규화 입력, 모듈의 실행 정책 판단, `ExecutionSpec`과 `RetryPolicy`를 일관되게 준비한다. 스토어는 Mutex 안에서 최신 키와 기반을 재확인하고 키가 없을 때만 준비한 신규 입력을 `NewInitialJobRecord`에 적용한다.
4. 키 매핑, Job, 첫 Attempt, 생성 Event와 커밋 증표를 한 스냅샷으로 확정한다. 신규 정책을 준비하는 네트워크나 실행기 호출은 저장소 경계 밖에 둔다. 접수 키는 최근 커밋 증표 창과 별도로 보존한다. [ADR 0003](../adr/0003-input-validation.md) · [ADR 0004](../adr/0004-job-ownership.md)

## 내구성 저장 절차

공개 상태는 가장 최근에 내구성 경계를 통과한 메모리 스냅샷이다. 같은 소유권과 Mutex 아래에서 다음 순서를 유지한다.

1. 현재 스냅샷에 명령을 적용하고 개별·전체 정합성과 전역 ID를 검사한다. 기반과 제출 후보의 정확한 스냅샷 바이트, 체크섬, 계보와 리비전을 대조할 수 있게 유지한다.
2. 본 파일과 같은 디렉터리에 유일한 이름의 임시 파일을 열고 전체 바이트 쓰기를 확인한다. 임시 파일을 `Sync`하고 `Close` 오류를 확인한다.
3. 본 파일로 `Rename`하고 저장 디렉터리를 `Sync`한다.
4. 디렉터리 동기화 성공 이후 후보를 메모리에 공개하고 확정 증표를 반환한다. 잠금을 놓은 뒤 실행 계층이 필요한 Guard와 원격 실행 자격을 다시 확인한다.

`Rename`은 파일 이름의 원자적 교체를 제공한다. 파일 `Sync`와 저장 디렉터리 `Sync`가 내구성 경계를 이룬다. 디렉터리 동기화 전에는 성공, 신규 접수, 상태 변경에 의존하는 발송·재시도·완료 응답을 공개하지 않는다. 호출자 연결이 끊겨도 이전 쓰기가 늦게 게시될 수 있는 동안 다음 쓰기를 받지 않는다. [Linux rename](https://man7.org/linux/man-pages/man2/rename.2.html) · [Linux fsync](https://man7.org/linux/man-pages/man2/fsync.2.html)

| 실패 지점 | 특정 변경의 판정 | 저장소 운영 여부 |
| --- | --- | --- |
| 기반·입력·후보 검증 실패 | 이번 제출의 쓰기는 미반영 확정. 이전 제출의 반영 여부는 별도 대조 | 기존 확정 스냅샷이 정상이라면 계속 사용 |
| 임시 파일 생성·쓰기·파일 Sync·Close 실패 | 교체 전이므로 미반영 확정 | 재시도 가능한 호출 실패와 장치 오류를 구분. EIO 등 장치·쓰기 반영 오류면 차단 |
| Rename 오류 | 기존 내구 상태를 확인했고 늦은 교체 가능성을 배제하면 미반영 확정. 그 외에는 불확실 | 미해결 쓰기 또는 장치 오류가 있으면 차단 |
| Rename 성공 후 디렉터리 Sync 실패 | 반영 불확실 | 차단. 조회에서 후보가 보여도 성공 근거로 사용하지 않음 |
| 디렉터리 Sync 성공 뒤 응답 유실 | 저장소는 성공 확정. 호출자는 증표나 접수 키로 대조 | 검증된 상태에서 계속 사용 |
| 재시작 뒤 본 파일 누락·손상 또는 활동 계보 불명 | 확인할 수 없는 제출을 미반영으로 해석하지 않음 | 차단. 원본 보존 |
| 정상 저장소에서 과거 증표 만료 | 해당 토큰의 반영 불확실 | 현재 조회·쓰기와 실행 자격 확인은 가능 |

## 복구와 운영 승인

### 저장소 상태와 허용 동작

저장소의 운영 가능 여부와 특정 커밋의 결과는 별도로 다룬다. 교체 전 장치 오류에서는 미반영이 확정돼도 저장소가 차단될 수 있다. 상태는 아래 수명 주기로 구분하고, 저장소 내부에서 허용 동작만 검사한다.

| 상태 | 허용 동작 |
| --- | --- |
| 열기·검증 중 | 잠금 획득, 파일 정합성과 내구성 확인, 운영 승인에 필요한 메타데이터 진단 |
| 비활성 (`INACTIVE`) | 안전한 진단, 기동 기록 검토, 유효한 관리 연결의 일회성 승인, 종료. 권위 있는 조회와 변경은 승인까지 보류 |
| 정상 사용 (`READY`) | 권위 있는 조회와 대조, 신규 쓰기, Manager의 최신 Guard 확인을 거친 상태 의존 실행 |
| 차단 (`BLOCKED`) | 진단, 인증된 관리 연결을 통한 장애 확인·미해결 쓰기 대조·내구성 재확보, 종료. 복구 후 비활성 상태에서 새 실행 승인을 받음 |
| 종료 중·종료 | 새 명령을 차단하고 내부 쓰기의 결과를 처리하거나 불확실을 남긴다. 이전 게시 작업이 더 진행되지 않도록 정리하고 잠금을 해제한다. |

차단은 이미 진행 중인 Agent·실행기의 물리적 종료를 의미하지 않는다. 이후 결과 처리, 취소와 대조는 실행 계층이 회복된 권위 상태를 확인한 뒤 [통신 계약](communication-contract.md#전송-불확실성과-복구-판정)에 따라 처리한다.

### 미해결 쓰기의 대조와 재게시

1. 이전 게시 작업을 정리하고 배타적 소유권을 유지해 늦은 공개 가능성을 없앤다. 후보를 만들 때 확보한 바이트·체크섬·계보·리비전으로 기반과 후보를 구분한다.
2. 본 파일의 원시 바이트, 스키마, 체크섬, 전체 관계 및 증표를 검증한다. 진행 중이던 쓰기를 알고 있으면 본 파일이 정확한 기반 또는 제출 후보 중 하나인지 대조한다. 재시작으로 원래 후보 자료를 잃었으면 본 파일의 권위와 보존된 증표로 확인 가능한 사실만 사용한다. 기존 기반·후보 중 어느 쪽도 신뢰할 수 없거나 다른 계보나 설명할 수 없는 리비전이 보이면 차단을 유지한다.
3. 임시 파일 Sync, Rename, 디렉터리 Sync 또는 복구 파일 Sync에서 단독 `EINTR`가 확인되면 검증한 본 파일과 디렉터리에서 동기화 경계를 다시 확보할 수 있다. 원시 바이트 확인과 파일 Sync에는 같은 디스크립터를 쓴다. 검증 및 동기화가 성공하고 이전 공개 가능성이 없으면 후보는 성공 확정, 기반은 미반영 확정으로 대조한다. 재대조나 동기화 실패는 차단을 유지한다.
4. EIO, 쓰기 반영 오류, 복합 오류 또는 분류할 수 없는 I/O 오류가 있으면 운영자가 장치 상태와 권위 있는 스냅샷을 독립 근거로 확인한다. 재조회, 단순 재시작 또는 후속 Sync의 성공으로 해제하지 않는다. 초기 구현에서는 **확인한 정확한 동일 바이트**를 동일 소유권 아래에서 임시 파일 쓰기부터 다시 게시한다. 이 과정에서 도메인 변경이나 리비전·증표 추가는 발생하지 않는다. 디렉터리 Sync가 성공한 뒤 정리 오류가 나면 내구성 근거와 기존 차단을 모두 보존한다.
5. 권위 있는 파일을 확정할 수 없으면 상태를 계속 차단하고 고아 임시 파일이나 체크섬만 유효한 임의의 파일을 선택하지 않는다.

Linux에서는 이미 보고된 쓰기 반영 오류가 뒤이은 동기화 호출에서 다시 보고되지 않을 수 있다. 순차적인 파일 재조회와 성공한 Sync는 파일시스템 상태를 보는 데 필요하지만 알려진 장치 오류의 해소를 판정하기에는 부족하다. [Linux VFS의 쓰기 반영 오류 처리](https://docs.kernel.org/filesystems/vfs.html#handling-errors-during-writeback) · [INV-16·20](domain-invariants.md#잘못된-상태-및-불확실한-커밋-처리)

### Open 및 실행 승인

초기 MVP에서는 **실행을 허용하는 모든 기동과 저장소 전역 차단 해제에 새 운영 승인**을 요구한다. 깨끗한 종료를 스토어 자체에서 증명할 별도 영속 기록이 없으므로, 단순 재시작을 정상 종료의 증거로 보지 않는다.

- 운영자가 전용 계정 또는 승인된 관리자 권한의 **로컬 관리 터미널**에서 Manager의 기동·복구 경계를 제어한다. `Open`은 독점 잠금을 얻어 본 파일을 검증하고, 실행을 열기 전에 해당 기동에만 유효한 일회성 nonce와 확인 대상 `StoreID`·Revision·체크섬을 로컬 관리 경계에 제시한다. 이 상태는 조회·실행 서비스의 준비 완료를 뜻하지 않는다.
- 승인 대기 중 대상 StoreID, Revision, 체크섬 또는 로컬 관리 세션이 변경되면 기존 nonce와 승인 요청을 무효화한다. 운영자는 종료 및 장치 장애 기록과 확인 대상 상태를 확인한다. 알려진 장치 장애가 있다면 위 복구 절차에 따른 검증과 필요한 동기화 또는 재게시를 마친 뒤, 현재 요청을 받은 **같은 로컬 관리 세션**에서 해당 nonce와 확인 대상에 대한 승인을 전달한다.
- 프로그램은 배타적 소유권, 승인 귀속, 정합성과 내구성을 모두 확인한 뒤 일회성 승인을 소비하고 `READY`로 전환한다. 승인 전에는 권위 있는 조회·쓰기·실행을 차단한다. `READY`에서 정상적으로 확정된 후속 커밋으로 Revision과 체크섬이 바뀌어도 새 운영 승인 없이 계속 사용한다.
- 저장소 전역 차단, 종료 또는 새 프로세스 기동에는 이전 실행 활성화 권한을 승계하지 않는다. 차단을 해제하거나 새 프로세스에서 실행을 열려면 다시 검증하고 새 운영 승인을 받아야 한다. 설정 파일, 환경변수, 자동 재시작 인자나 강제 옵션으로 이전 승인을 재사용하거나 검증을 건너뛰지 않는다.
- 운영 절차는 로컬 관리 권한을 운영자에게 제한하고, 장치 오류 확인과 장애 기록을 관리한다. 자동 재시작으로 프로세스가 떠도 새 운영 승인 없이는 실행이 열리지 않는다. 프로세스 메모리나 같은 장애 디스크의 상태 파일에만 장애 인지가 보존된다고 가정하지 않는다. 무인 복구를 도입할 때는 독립적으로 신뢰할 수 있는 장애 기록과 운영 제어 경계를 별도로 설계한다.

운영 승인 통로의 배포 연결과 장치 확인에 사용할 증거는 운영 시험에서 구체화한다. 이 계약의 승인 귀속, 실행 차단 및 내구성 검증 조건은 그 전에 구현할 수 있다. [ADR 0007](../adr/0007-state-store-durability.md)

## 초기화, 복원 및 권한

- `Create`는 이미 영속화된 상위 경로 아래 **새 전용 디렉터리 하나**를 생성하는 명시적 작업이다. 기존 경로의 빈 디렉터리도 자동 초기화하지 않는다. 생성 뒤 상위 디렉터리를 `Sync`한 다음 고정 `state.lock`을 확보하고, 새 StoreID와 Revision 0의 빈 스냅샷을 정상 저장 절차로 확정한다. 초기화에 성공해도 실행을 활성화하려면 검증과 운영 승인을 별도로 거친다. [Open 및 실행 승인](#open-및-실행-승인)
- 초기화 실패 이후 남은 파일과 디렉터리는 자동 초기화에 재사용하지 않는다. `Open`에서 `state.json`이 누락되거나 손상되면 오류를 반환한다. 부분 기록, 읽기 권한 오류, 지원하지 않는 스키마, 도메인 오류, ID·접수 참조·증표 정합성 오류를 구분해 진단한다. 정상 권위본 확인 전 고아 임시 파일을 승격하거나 제거하지 않는다.
- 명시적 백업 복원은 검증한 `Records`와 `Admissions`를 보존하고 **새 StoreID, Revision 0, 빈 `RecentCommits`**로 새 계보를 구성한다. 복원의 Revision 0에는 기존 이력이 존재할 수 있다. 이전 계보 토큰을 적용하지 않는다. 복원 기능과 운영 검증 절차는 후속 범위다. 새 계보가 이전 원격 실행을 자동으로 차단하거나 복구하지 않는다.
- 전용 디렉터리는 `0700`, 본 파일·임시 파일·잠금 파일은 `0600`을 사용한다. 전용 저장소 계정에 파일 접근 권한을 제한한다. 외부 프로세스가 저장 경로를 직접 수정·교체하거나 같은 StoreID를 유지한 과거 스냅샷으로 되돌리는 행위를 금지한다. 진단에는 실패 단계, 오류 종류와 안전한 상태 식별 정보만 기록한다. 민감한 Payload, 정규화 요청 원문 및 실행 결과 원문을 로그에 남기지 않는다.

## 고정 예제와 검증 기준

### 직렬화 및 지문 고정 예제

다음은 비어 있는 Revision 0의 **전체** 파일 예제다. `snapshot` 값은 UTF-8 130바이트이며, 해시에는 바깥 객체와 개행을 포함하지 않는다.

```json
{"snapshot":{"SchemaVersion":1,"StoreID":"00000000000000000000000000000001","StoreRevision":0,"Records":[],"Admissions":[],"RecentCommits":[]},"sha256":"a6fe60f6ed3e5608ddc877dc328ecac91f13d4c8f8f9683682d859e30638954d"}
```

아래 지문 예제에서 StoreID는 위와 같고, 기반 리비전은 7, CommitID는 `cmd-1`, 명령은 `cancel_request`다. 대상 Job은 `job-1`, 명령 시각은 `2026-01-02T03:04:05Z`다. 이 벡터는 명령 입력의 바이트 인코딩을 고정한다.

| `EventIDs` | 지문 입력 길이 | SHA-256 지문 v1 |
| --- | --- | --- |
| `["evt-1"]` | 182 | `430f934958278c6e3d596369d77654f85f3cd395e50ed4fde364ab657e41b56f` |
| nil | 161 | `be6ee86ea8f394e841a71f9a5c7f03bafa5b03ce65106ef18d1616b151f63032` |
| `[]` | 169 | `13312470ea398fbfde7687dff932efb57982e9b7b7b8355bf62b6df55b07dbe3` |

구현의 golden test는 이 파일의 정확한 바이트와 각 지문을 상수로 사용한다. 출력과 기대값을 같은 인코더로 만들지 않는다. 본문 공백이나 이스케이프만 바꾸고 해시를 유지하면 거절하고, 바깥 객체의 허용 공백만 바꾸면 같은 해시와 비교한다. 별도 예제에서 바이트 `ff 00`의 `"/wA="`, 선택적 `null`·빈 문자열, nil·빈 슬라이스, 2⁵³보다 큰 정수, 서로 다른 UTC 오프셋으로 표시한 같은 순간의 보존을 검증한다.

### 구현과 수용 검증

| 검증 종류 | 정상과 위반 사례 | 책임 |
| --- | --- | --- |
| 형식·복원 | 체크섬 바이트 범위와 스키마·계보 보호, 데이터 왕복과 원래 순서, JSON 배열로 제출된 Base64, 중복 키와 이스케이프 변형, 잘못된 surrogate·UTF-8, 필수 키·`null`·자료형 오류. 증표 구간 내부 손상과 정상 복원을 대조한다. | INV-14·20 |
| ID·접수 | 다른 Job의 Attempt·Event 충돌, 끊긴 매핑, 같은 키 동시 제출, 최초 요청과 현재 기본값의 차이, 생략과 명시적 기본값, 버전 미지원, 증표 만료 이후의 기존 접수 반환. | INV-01·19 |
| 증표 Job 귀속 | 일반 변경 증표의 JobID는 명령 대상과 일치해야 한다. 접수 증표의 JobID는 키 매핑과 원래 최초 JobID에 모두 일치해야 한다. 참조 Job이 누락되거나 JobID가 잘못 귀속되면 증표 반환과 후속 접근을 차단하고 확정 모델과 파일을 보존하는지 확인한다. | INV-16·19·20 |
| 원자성·경합 | 동일 기반에서 다른 Job을 동시에 변경하는 경우, 취소와 전송 승인·재시도·종결, 대상 재선정과 이전 승인, 같은 키의 동일·상이 요청을 검증한다. 기존 확정 결과와 배열 순서를 보존하고 확정 전에 공개하지 않는다. 여러 프로세스의 배타적 소유권과 잠금 해제도 확인한다. | INV-14·15·17 |
| 커밋 대조 | 후속 리비전에서 과거 성공 재응답, 지문 충돌, 수정된 입력 재제출, 다른 계보·오래된 기반, 오버플로, 255·256건 경계, 누락·중복 증표. 정상 무변경과 기존 접수는 리비전·증표를 추가하지 않는다. | INV-15·16·19 |
| 단계별 장애 주입 | 임시 생성·쓰기·파일 Sync·Close·Rename·디렉터리 Sync 실패, 미반영과 저장소 차단의 동시 발생, 교체·응답 사이 유실, 장치 오류 뒤 재조회와 성공한 Sync만으로 차단 해제 금지, 초기화 중 상위 디렉터리 Sync 실패. | INV-15·16·20 |
| 운영 승인 수명 주기 | 승인 대기 중 StoreID·Revision·체크섬·관리 세션을 각각 바꾸면 이전 nonce와 승인 요청을 거절한다. 일치하는 승인은 한 번 소비해 `READY`로 전환하며 같은 승인 재제출은 거절한다. 후속 정상 커밋은 재승인 없이 확정된다. `Create`가 성공해도 검증과 승인 전에는 실행을 열지 않는다. 전역 차단·종료·새 프로세스 기동에서는 이전 활성화 권한을 거절하고 재검증과 새 승인 후에만 `READY`로 전환한다. | INV-16·17·20 |
| 프로세스 종료 시험 | 교체 전후의 자식 프로세스 강제 종료, 잠금 재획득, 고아 임시 파일 비승격, 기동·복구 승인 없이 실행 차단, 이미 사용한 승인 재사용과 다른 계보 이전 토큰 거절. | INV-16·17·20 |
| 운영 내구성 시험 | 검증 대상 Linux ext4 환경에서 프로세스 종료와 별도로 파일·디렉터리 동기화 단계별 전원 중단을 시험한다. 저장 장치·캐시·마운트 설정과 관찰된 결과를 함께 기록한다. 확정 응답한 스냅샷의 보존, 비정상 상태의 안전한 차단과 재대조를 확인한다. | INV-15·16·20 |

기존 Core Domain 전이·이력·복사·복구 근거 회귀를 유지한다. Go 1.24.0에서 코덱과 저장소를 별도로 검증하며 실제 실행 결과는 아래 구현 범위에 기록한다. 코덱 시험, 장애 주입, `SIGKILL`에 의한 종료 시험의 결과는 운영 ext4 전원 장애 수용을 판정하는 근거와 구분한다. [Core Domain 검증 결과](domain-verification.md)

## 후속 구현과 미결정 사항

1. 영속 모델·직렬화·전체 검증·초기화·잠금.
2. 명령별 원자적 저장·접수 멱등성.
3. 불확실성 복구·장애 검증.

세 번째 단위의 수용 검증이 끝난 뒤 실제 원격 발송의 영속 확정 기반으로 사용한다. 2단계까지의 저장 기능은 운영 연결을 허용하는 승인 근거가 되지 않는다.

남은 결정은 Manager의 버전별 모듈 정규화와 접수 동등성 비교 구현, 로컬 운영 승인 전달을 배포 환경에 연결하는 방식과 장치 확인 증거, 실제 백업 복원 도구·운영 절차, ext4 수용 시험의 장치·마운트 조합이다. 파일 크기와 전체 이력 보존 정책은 전체 교체 비용을 측정한 뒤 별도로 결정한다. 기존 [ADR 0002~0006](../adr/README.md)과 Core Domain 계약을 따른다.

### Persistence Model 구현 범위

Issue #50에서 `internal/store`에 SchemaVersion 1 코덱과 전체 정합성 검증을 구현했다. 공개 진입점은 `Create(path string) error`, `Open(path string) (*Store, error)`, `(*Store).Close() error`다. `Create`는 초기화 후 소유권을 해제한다. `Open`은 실제로 연 두 파일의 inode가 서로 다른지 확인한 뒤 검증한 데이터를 보유한 비활성 핸들을 반환한다. `Store`는 사용 후 복사하지 않는다. `Close`는 반복 호출할 수 있으며 고정 잠금 파일을 유지한다. [저장소 구현](../../internal/store/store.go)

오류는 `errors.As`로 `interface{ Kind() string }`을 확인해 분류할 수 있다. 초기화 중 파일 교체 결과를 확정할 수 없으면 `initialization_uncertain`이다. 최종 디렉터리 동기화 이후의 정리 오류는 `initialization_cleanup`으로 구분한다. 파일 I/O 원인은 오류 체인에 남기고 메시지는 실패 단계와 입력 원문을 제외한 문맥을 기록한다.

보존된 커밋 증표의 형식·귀속·연속성은 로드에서 검사한다. 2단계는 아래의 명령 저장과 접수 경계에서 이 검증을 재사용한다.

Linux amd64에서 Go 1.24.0과 Go 1.27.2로 저장소 테스트, `go vet ./...`, 전체 테스트와 race 테스트를 통과했다. 두 환경의 저장소 구문 커버리지는 89.4%였다. 전체 테스트는 기존 HTTP 테스트에 필요한 로컬 루프백을 허용해 실행했다. Go 1.24.0으로 macOS arm64와 Windows amd64 테스트 바이너리를 크로스 컴파일했다. 해당 운영체제에서의 실행 및 ext4 전원 장애 수용 검증은 별도 범위다.

### 원자적 저장 및 접수 구현 범위

Issue #52의 일곱 Job 변경 명령은 저장소 내부에서 최신 JobRecord의 `With*`를 호출한다. 실제 변경은 리비전과 증표를 추가하고 전체 후보를 파일과 디렉터리의 동기화 이후 공개한다. Event 없이 증거만 보강하는 경우에도 같은 절차를 적용한다. 접수 시에는 새 Job과 내부 키를 함께 확정하며, 기존 키의 동일 요청에는 최신 JobRecord의 분리된 사본을 반환한다. v1은 호출자가 같은 비교 문맥에서 결정적으로 정규화한 요청 바이트를 비교한다. 문맥의 부재와 빈 값을 구분하고 지원하지 않는 비교 버전은 비교 불가로 처리한다. 영속 로더는 양수인 미래 버전을 보존한다. [Job 변경](../../internal/store/changes.go) · [접수](../../internal/store/admission.go) · [지문 인코딩](../../internal/store/fingerprint.go)

명령에는 지문 계산과 도메인 적용에 공통으로 사용하는 내부 사본이 있다. 호출자는 사본을 만드는 동안 가변 입력을 변경하지 않아야 한다. 공개 진입점은 여전히 `Create`, `Open`, `Close`다. 같은 패키지의 테스트가 비공개 명령의 파일 저장 경로를 직접 실행한다. 운영 승인 연결 이후의 모든 권위 있는 공개 조회와 변경에는 `READY`와 저장소 건강 상태 검사가 필요하다.

명령 결과는 실제 커밋, 보존 증표 반환, 정상 무변경, 기존 접수 반환, 미반영, 반영 불확실 및 명령 거절을 구분한다. 정리 오류가 함께 반환돼도 결과가 실제 커밋이면 새 확정 모델과 증표를 보존한다. 정리 오류의 원인을 확인할 수 없으면 후속 접근을 차단한다. 교체 전 장치 오류에서는 미반영 판정과 저장소 차단이 함께 발생할 수 있다. Rename 호출 오류는 보수적으로 반영 불확실로 처리한다.

`Open`은 절대 경로를 사용하며 파일 전체 바이트, snapshot 객체의 원시 바이트와 체크섬을 복원된 모델과 함께 보존한다. 반영 불확실 상태에서는 기존 확정 모델을 유지하고 기반·후보 이미지, 토큰, 실패 단계를 열린 프로세스의 메모리에만 남긴다. 프로세스가 종료되면 이 자료를 이용할 수 없다. [커밋 처리](../../internal/store/commit.go) · [복구와 운영 승인](#복구와-운영-승인)

Linux amd64의 Go 1.24.0과 Go 1.27.2에서 `go vet ./...`, 저장소 테스트와 전체 테스트 및 race 테스트가 통과했다. 저장소 문장 커버리지는 두 버전 모두 93.0%였다. 증표 귀속 회귀를 확인하고, 보강한 저장소 경합 테스트의 race 실행을 두 버전에서 각각 30회 반복했다. 문서의 지문 벡터 3건과 독립적으로 계산한 명령별 벡터 8건을 확인했다. macOS arm64와 Windows amd64 테스트 바이너리의 교차 빌드는 두 버전에서 통과했다. 해당 운영체제에서의 실행과 Linux ext4 전원 장애 수용은 미검증이다.

### 커밋 복구와 로컬 관리

Issue #54의 공개 조회·변경·접수 및 일반 커밋 대조는 하나의 Mutex 경계에서 소유권과 `READY` 상태, 건강 상태를 검사한다. `Get`·`List`는 동일한 버전과 분리된 JobRecord를 반환한다. `PrepareCommitToken`은 `any` 인수를 여덟 개의 구체적인 명령 값 타입으로 분기해 지문을 계산한다. 이 방식은 호출자가 구현한 인코더를 실행할 경계를 만들지 않는다. `ResolveCommit`은 보존 증표만 반환하며 원래 명령의 Job 귀속은 입력을 사용하는 재제출 경로에서 확인한다. 차단 상태의 `Diagnose`는 메모리에 보존된 이미지의 안전한 식별 정보와 장애 단계를 제공한다. [조회 API](../../internal/store/query.go) · [커밋 대조](../../internal/store/resolve.go)

Linux의 `ServeLocalAdmin`은 고정 잠금을 보유한 프로세스에서 동작한다. 초기 구성에서는 전용 운영 계정으로 서버와 클라이언트를 실행한다. 저장소 밖에 해당 계정 소유의 `0700` 관리 디렉터리를 마련하고, 그 안의 절대 경로에 `0600` pathname 소켓을 둔다. 기존 경로에 파일이나 소켓이 있으면 먼저 운영자가 확인한다. 양쪽은 커널 피어 UID를 기대 계정과 대조한다. 아래 명령은 이미 초기화된 저장소에서 사용한다.

```bash
go run ./cmd/storectl serve -store /absolute/state -socket /absolute/private-admin/store.sock
go run ./cmd/storectl diagnose -socket /absolute/private-admin/store.sock
go run ./cmd/storectl recover -socket /absolute/private-admin/store.sock
go run ./cmd/storectl approve -socket /absolute/private-admin/store.sock
```

`serve`만 저장소를 열고 잠금을 소유한다. `recover`는 미해결 장애나 독립 기록에서 확인한 이전 장치 장애에 사용한다. 복구가 완료된 뒤에도 `approve`에서 새 실행 승인을 받는다. 두 명령은 제어 터미널에서 명시적으로 확인을 받아 챌린지를 발급한 연결에 제출한다. 서버는 프레임 크기·연결 수·세션 시간을 제한한다. [로컬 관리 서버](../../internal/store/admin_linux.go) · [대화형 관리 명령](../../cmd/storectl/main_linux.go)

서버는 내구성 확인을 마친 뒤 승인 소비 직전에 커널의 연결 종료·쓰기 방향 종료 통지와 서버 취소 상태를 비차단으로 확인한다. 이 검사에서 종료를 관측하면 미사용 승인을 폐기한다. 같은 UID의 새 연결은 저장소 Mutex를 얻어 세션을 교체할 때 효력이 생긴다. 최종 검사와 실제 연결 종료 사이에는 관측 경합이 남는다. 이미 소비된 승인의 `READY`는 이후 연결 종료나 응답 유실에도 유지되며, 저장소 차단·종료 또는 새 프로세스 기동에서 폐기된다. 승인 어댑터가 없는 플랫폼에서는 활성화를 거절한다.

운영자는 저장소 장치와 독립된 기록에서 이전 종료와 장애를 검토하고 참조를 제공한다. 이전 StoreID, 확정 최저 Revision, 해당 Revision의 체크섬을 제출할 수 있다. 계보가 다르거나 현재 Revision이 확인된 최저 Revision보다 낮으면 차단한다. 체크섬은 기록과 현재 Revision이 동일할 때 대조한다. 알려진 장치 장애에서는 장치 상태와 권위 이미지의 전체 파일 SHA-256을 독립적으로 확인하고 동일 바이트를 재게시한 뒤 새 승인을 받는다. 정합성 장애에는 별도의 조사와 교정이 필요하다. 운영 기록은 운영자가 관리한다. 프로그램은 제출 근거의 귀속과 일치 여부를 확인한다. 커널 UID는 승인된 운영 계정에 대한 신뢰 경계이며, 사람의 실제 확인 행위나 장치의 물리적 건전성을 자동으로 보증하지 않는다. [승인과 체크포인트](../../internal/store/approval.go) · [정확한 바이트 복구](../../internal/store/recovery.go)

Linux amd64의 Go 1.24.0과 1.27.2에서 `go vet ./...`, 저장소 테스트, 전체 테스트와 race 테스트가 통과했다. 저장소 문장 커버리지는 두 버전 모두 88.4%였으며, 복구·커밋·승인 경합을 race 모드로 각각 30회 반복했다. 실제 Unix 연결의 커널 피어 조회, 권한 정책 불일치 거절, 복구 이후 새 승인, 자식 프로세스 SIGKILL의 네 경계를 포함한다. macOS arm64와 Windows amd64 교차 빌드는 두 버전에서 통과했다. Go 1.24.0에서 Plan 9 amd64도 교차 빌드하고, Linux에서 미지원 스텁을 직접 선택한 거절 테스트를 실행했다. 대상 운영체제 실행과 별도 운영 계정 배포는 확인하지 않았다. [Unix 소켓 테스트](../../internal/store/admin_linux_test.go) · [프로세스 종료 테스트](../../internal/store/recovery_process_test.go)

### 격리된 ext4 운영 수용 절차

1. 별도로 승인받은 희생용 볼륨에서 수행한다. 운영 VM, 호스트 시스템 디스크, NAS 및 다른 서비스와 시험 데이터를 분리한다. 장치·펌웨어, 커널, ext4 기능·마운트 옵션, 블록·가상화 계층, 장치 및 호스트의 쓰기 캐시·flush 전달·전원 손실 보호 설정을 기록한다.
2. 파일과 디렉터리가 이미 동기화된 기반 스냅샷을 준비한다. 기반과 후보의 전체 파일 SHA-256, StoreID, Revision, 토큰과 예상 증표를 시험 대상 외부에 기록한다.
3. 외부 관찰 장치로 임시 파일 동기화 뒤 Rename 직전, Rename 직후 디렉터리 Sync 전, 디렉터리 Sync 성공 후, 응답 전후의 각 지점을 확인한다. 격리된 시험 장치에서 각 지점별 전원 중단을 반복하고 외부 기록에 절단 지점과 응답 수신 여부를 남긴다.
4. 재기동 후 본 파일과 잠금, 체크섬·Revision·증표, 고아 파일을 확인한다. Rename 전에는 기반, 디렉터리 Sync 전에는 완전한 기반 또는 후보, Sync 성공 이후에는 확정 후보를 요구한다. 누락·손상은 실행 차단과 원본 보존으로 확인하고 해당 내구성 사례를 실패로 기록한다. 새 운영 승인 이후 같은 토큰을 재제출해 중복 반영 여부를 확인한다.

개발 환경은 Xen 게스트의 시스템 LVM 위 ext4다. 호스트 캐시 및 flush 전달 정책과 격리된 물리 전원 차단 구성은 확인되지 않았다. 실제 ext4 전원 장애 수용은 미검증이며, Manager와 원격 실행 연결은 수용 기준 충족 이후 진행한다.
