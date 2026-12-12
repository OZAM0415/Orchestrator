# Core Domain 최종 검증

## 기준 및 범위

[Issue #46](https://github.com/OZAM0415/Orchestrator/issues/46)은 Core Domain의 타입, 스냅샷 검증, 상태 머신과 통합 후보를 검증한다. [PR #45](https://github.com/OZAM0415/Orchestrator/pull/45)의 병합 커밋 `0d0e255b081bded9c5170b7ba7bfa7756612e82a`에서 시작했다. 시작 시 로컬 `main`, `origin/main`, GitHub의 `main`이 이 커밋과 일치했고 작업 트리는 깨끗했다. 변경분은 같은 커밋을 HEAD로 하는 `feat/46-domain-verification` 작업 트리에서 검증했다.

실행 환경은 Linux amd64, Go 1.27.2다. [go.mod](../../go.mod)의 선언은 `go 1.24.0`이다. Go 1.24 환경 실행은 이번 검증에 포함하지 않았다. 기준 커밋에서 다시 측정한 구문 커버리지는 94.4%로 #44 구현 보고의 수치와 일치했다.

계약의 기준은 [도메인 모델](domain-model.md), [Job 상태 머신](job-state-machine.md), [Attempt 상태 머신](attempt-state-machine.md), [도메인 불변 조건](domain-invariants.md), [통신 계약](communication-contract.md)과 [현행 ADR](../adr/README.md)이다. 복구 판정은 [ADR 0006](../adr/0006-attempt-dispatch-and-recovery.md)을 따른다. ADR 0001은 대체된 결정으로 기록한다.

## INV-01~INV-20 추적성

범위는 도메인에서 검증 가능한 7개, 일부만 가능한 10개, 후속 구현이 필요한 3개로 구분한다. 검증 결과는 각 행의 테스트가 확인한 범위에 적용한다. 설계 원문과 Event의 생성 계약은 [도메인 불변 조건](domain-invariants.md)에 둔다.

| 조건 | 구현 근거 | 테스트에서 확인한 정상·위반 사례 | 검증 결과와 후속 책임 |
| --- | --- | --- | --- |
| INV-01 | [identity.go](../../internal/domain/identity.go)의 `IsValid`, [record_validation.go](../../internal/domain/record_validation.go)의 `validateAttempts`, `validateEvents` | `TestIDValidity`는 비어 있지 않은 정의 타입의 ID를 허용하고 빈 값을 거절한다. `TestJobRecordValidateAttemptHistory`, `TestRecordChangeRejectsInvalidEventIDsAtomically`는 Job 내부 Attempt·Event 중복과 빈 사용 Event ID를 거절한다. | **부분 통과.** 모델의 최소 조건과 Job 내부 비교를 확인했다. 저장소가 전체 ID 고유성을 검사하고 접수 계층이 외부 ID와 내부 접수 키를 관리한다. |
| INV-02 | [job_state_machine.go](../../internal/domain/job_state_machine.go)의 `NewInitialJobRecord`, [record_validation.go](../../internal/domain/record_validation.go)의 `Validate`, [record_changes.go](../../internal/domain/record_changes.go)의 `replaceCurrentAttempt` | `TestNewInitialJobRecord`와 `TestRecordChangeReplacesMiddleAttemptAndAppendsOnlyRetry`는 최초 Attempt 연결과 명시적 현재 ID에 따른 교체를 확인한다. `TestJobRecordValidateAttemptHistory`는 외부 Job 소속, 첫 Attempt 누락, 끊긴 현재 참조를 거절한다. | **도메인 통과.** 주어진 스냅샷과 후보의 참조를 검증했다. |
| INV-03 | [record_validation.go](../../internal/domain/record_validation.go)의 `validateAttempts`, [job_state_machine.go](../../internal/domain/job_state_machine.go)의 `nextRetryGeneration`과 `PlanRetry` | `TestPlanRetryAtScheduleBoundary`는 재시도 시 다음 세대를 생성한다. `TestJobRecordValidateAttemptHistory`는 중복·누락·최신 참조 불일치를 거절하고 `TestNextRetryGenerationAtInt64Boundary`는 정수 경계에서 증가와 소진을 확인한다. | **도메인 통과.** 첫 세대 1, 연속된 세대 집합, 최신 참조와 증가 경계를 확인했다. |
| INV-04 | [record_validation.go](../../internal/domain/record_validation.go)의 `validateAttempts`, [job_state_machine.go](../../internal/domain/job_state_machine.go)의 `retryEligible` | `TestJobRecordValidateAttemptHistory`는 Agent 자체 중단 이후의 비정렬 이력을 허용하고 이전 미종결·성공·사용자 취소를 거절한다. `TestDomainVerificationRetryAndCancelOrdering`은 재시도에서 이전 종결 Attempt를 보존한다. | **도메인 통과.** 새 후보의 Guard와 스냅샷에서 확인 가능한 이력을 검증했다. 해당 과거 명령의 모든 판정을 단일 스냅샷에서 재구성하지는 않는다. |
| INV-05 | [validation.go](../../internal/domain/validation.go)의 `ExecutionSpec.Validate`, `RetryPolicy.Validate`, [job_state_machine.go](../../internal/domain/job_state_machine.go)의 `retryEligible` | `TestExecutionSpecValidate`, `TestRetryPolicyValidate`는 정상 설정과 필수 항목·범위 위반을 비교한다. `TestPlanRetryRejectsInvalidGuardsWithoutMutation`은 저장된 정책과 평가 버전의 불일치를 거절한다. 통합 순서 테스트는 실행 입력과 정책의 보존을 확인한다. | **부분 통과.** 후보의 저장된 값 보존 및 버전 귀속을 확인했다. 입력 정규화, 모듈별 입력 검증과 재배포 간 정책 버전 의미의 보존은 접수·실행 계층의 책임이다. |
| INV-06 | `allowsJobTransition`, `allowsAttemptTransition`, [record_validation.go](../../internal/domain/record_validation.go)의 `validateCurrentAttempt` | `TestJobTransitionPairs`, `TestAttemptTransitionPairs`, `TestJobRecordValidateStatusMatrix`와 `TestJobRecordValidateStatusGuards`는 허용 행렬과 금지 조합, 허용 조합의 추가 Guard를 검증한다. `TestNewInitialJobRecord`는 초기 Job과 Attempt를 확인한다. | **도메인 통과.** 두 상태 집합과 초기 진입을 포함한 전이·조합 조건을 확인했다. |
| INV-07 | [record_validation.go](../../internal/domain/record_validation.go)의 `validateCurrentAttempt`, [job_state_machine.go](../../internal/domain/job_state_machine.go)의 `PlanRetry`, `retryEligible` | `TestJobRecordValidateUsesManagerDecisionTimeForRetry`, `TestPlanRetryAtScheduleBoundary`는 원래 판정 시각과 지연을 적용하며 경계 직전은 거절한다. `TestPlanRetryRejectsInvalidGuardsWithoutMutation`과 `TestPlanAttemptObservationTerminalJobOutcome`은 판단 귀속, 실패·시간 초과·Agent 자체 중단·LOST, 횟수 소진을 확인한다. | **부분 통과.** 예약·시각·잔여 횟수와 전달받은 정책 판단을 검사한다. 실패 분류 제공, 정확한 스케줄 실행, 재시작 시 예약 복원은 실행 계층의 책임이다. |
| INV-08 | [job_state_machine.go](../../internal/domain/job_state_machine.go)의 `PlanCancelRequest`, `PlanCancelCompletion`, `startEligibleAttempt`, [job_observation.go](../../internal/domain/job_observation.go)의 `jobStatusFromTermination` | `TestPlanCancelRequest`, `TestDomainVerificationStartAndCancelOrdering`, `TestDomainVerificationRedispatchAndCancelOrdering`, `TestDomainVerificationTerminalAndCancelOrdering`, `TestDomainVerificationRetryAndCancelOrdering`은 최초 취소 시각 보존, 취소 뒤 신규 시작·승인·재전송·재시도 차단, 실제 종결 결과 보존을 확인한다. | **도메인 통과.** 전달받은 최신 후보 기준의 취소 Guard를 확인했다. 원격 차단 자체는 INV-17·18에서 다룬다. |
| INV-09 | [job.go](../../internal/domain/job.go)의 `SuccessfulAttemptID`, [record_validation.go](../../internal/domain/record_validation.go)의 `validateCurrentAttempt` | `TestJobSuccessfulAttemptID`, `TestCancelledJobRetainsSuccessfulAttemptResult`, `TestJobRecordValidateStatusMatrix`는 Job 성공 참조와 취소된 Job의 성공 Attempt 보존을 확인하며 성공 Job에 다른 Attempt 상태를 거절한다. | **도메인 통과.** 성공 참조와 소속·현재 상태를 확인했다. |
| INV-10 | [attempt_observation.go](../../internal/domain/attempt_observation.go)의 `observationTarget`, [attempt_termination.go](../../internal/domain/attempt_termination.go)의 `checkTerminalObservation`, `sameTerminalValues` | `TestAttemptObservationMatchesStoredHistory`, `TestTerminalComparisonMustBindBothValues`, `TestRecordChangeExecutionLifecycle`, `TestDomainVerificationTerminalAndLostOrdering`은 기존 이력·동일 관찰은 무변경, 미래 참조·상충하는 현재 종결은 오류, 이전 세대의 늦은 성공은 무변경임을 확인한다. | **부분 통과.** 종결 불변성과 의미 비교의 입력 귀속을 확인했다. 모듈별 결과의 의미 비교 및 외부 보고 진위는 실행·통신 계층이 검증한다. |
| INV-11 | [attempt_validation.go](../../internal/domain/attempt_validation.go)의 `Attempt.Validate`, [attempt_observation.go](../../internal/domain/attempt_observation.go)의 `mergeTransmission`, `mergeAdmission`, `mergeRunRef` | `TestAttemptValidateAdmissionAndTransmission`, `TestAttemptObservationTransmissionMerge`, `TestAttemptObservationPendingTransmissionKeepsIndependentFacts`, `TestAttemptObservationRunRefCorrection`은 승인·전송·접수·실행 참조를 구분하고 확정 시각과 비교 기준의 충돌을 거절한다. | **도메인 통과.** 관찰 입력의 구조, 동일 바인딩 귀속 및 증거 병합을 확인했다. 런타임에서의 전송과 접수는 INV-17·18에서 다룬다. |
| INV-12 | [attempt_validation.go](../../internal/domain/attempt_validation.go)의 `validateTermination`, `validateEvidence`, [attempt_termination.go](../../internal/domain/attempt_termination.go)의 `planAttemptLoss` | `TestPlanAttemptTerminationPaths`, `TestPlanAttemptTerminationGuards`, `TestAttemptValidateTerminalEvidenceConflicts`, `TestDomainVerificationTerminalAndLostOrdering`은 여섯 근거, 양쪽 LOST 경로, 근거 누락과 모순, 신뢰 확인을 마친 종결 우선을 확인한다. | **부분 통과.** 경로별 Fact와 바인딩·출처의 구조를 확인했다. 운영 증거의 수집·진위·권위, 모듈 결과 계약과 환경별 자동 LOST 허용은 통신·운영 계층의 책임이다. |
| INV-13 | [attempt_termination.go](../../internal/domain/attempt_termination.go)의 `terminalReportOutcome`, [attempt_observation.go](../../internal/domain/attempt_observation.go)의 `mergeAdmission`, [record_changes.go](../../internal/domain/record_changes.go)의 `assembleChange` | `TestAttemptValidateRequiredTimesAndIdentity`, `TestCheckTerminalObservationComparison`, `TestPlanAttemptObservationRecoveryKeepsKnownExecutionEnd`는 미확인 시각 생략, 알려진 시각 보존, 충돌 및 영값 거절을 확인한다. `TestRecordChangeExecutionLifecycle`은 지정 Manager 시각의 Event 기록을 확인한다. | **부분 통과.** 모델과 후보의 시각 계약을 확인했다. Agent가 접수 기준 실행 타이머를 적용하고 전송·호출 제한과 실행 제한을 구분해야 한다. |
| INV-14 | [validation.go](../../internal/domain/validation.go)의 `Event.Validate`, [record_validation.go](../../internal/domain/record_validation.go)의 `validateEvents`, [record_changes.go](../../internal/domain/record_changes.go)의 `assembleChange` | `TestJobRecordValidateEventHistory`, `TestRecordChangeExecutionLifecycle`, `TestRecordChangeRejectsInvalidEventIDsAtomically`는 정확한 참조·이력 추가 순서·사용 ID의 거절과 이력 보존을 확인한다. `TestRecordChangeObservationCanChangeEvidenceWithoutEvents`는 Event가 없는 실제 변경을 확인한다. | **부분 통과.** 후보의 논리 순서와 소유권을 확인했다. 저장소는 Event의 실제 영속 확정 순서 및 저장소 전체 고유성을 보장해야 한다. |
| INV-15 | [record_changes.go](../../internal/domain/record_changes.go)의 `With*`, `assembleChange` | `TestRecordChangeExistingGuardsAndFinalReferenceValidation`, `TestRecordChangeRejectsInvalidEventIDsAtomically`, `TestDomainVerificationRejectsInvalidSourceSnapshots`는 완성 후보 검증, 잘못된 원본 스냅샷·참조와 두 번째 Event ID 오류에서 부분 후보·원본 변경이 없음을 확인한다. | **부분 통과.** 단일 후보 조립을 확인했다. 실제 레코드 최신성 검증, 부분 실패 복구, 동시성 제어 및 원자적 저장·공개는 State Store의 책임이다. |
| INV-16 | 영속 커밋 결과와 대조 계약은 State Store 및 호출 계층에 있다. | 도메인 후보 오류와 영속 커밋 불확실성은 서로 다른 경계다. 후자의 실행 사례는 없다. | **미검증.** 저장 확정·미반영·불확실 구분과 후속 호출·응답 보류 및 권위 있는 재대조를 검증해야 한다. |
| INV-17 | [attempt_state_machine.go](../../internal/domain/attempt_state_machine.go)의 `PlanAttemptReselection`, `PlanAttemptDispatchAuthorization`, `CheckAttemptRedispatch`, [attempt_observation.go](../../internal/domain/attempt_observation.go)의 `observationTarget` | `TestPlanAttemptDispatchAuthorizationAndRedispatch`, `TestPlanAttemptReselectionRejectsProofFromPriorBinding`, `TestRecordChangeReselectionHistory`, `TestDomainVerificationAuthorizationAndReselectionOrdering`은 현재 바인딩의 승인, 이전 바인딩의 근거 재사용 및 승인 뒤 재선정 거절을 확인한다. | **부분 통과.** 후보와 읽기 전용 검사 범위를 확인했다. 최신 영속 상태에서의 승인 확인, 승인과 호출 사이 경합, 실제 조회·취소·시작과 원격 차단은 Manager 실행 계층에서 검증한다. |
| INV-18 | Agent의 슬롯·중복·Tombstone·종결 결정 경계에 해당한다. | Manager가 받은 Fact의 구조를 검사하는 테스트는 존재한다. 실제 Agent 슬롯·접수·차단 경합 테스트는 없다. | **미검증.** Agent 인스턴스 귀속, 원자적 로컬 결정, 단일 종결과 기록 보존을 Agent 실행 계층에서 검증해야 한다. |
| INV-19 | `NewInitialJobRecord`에는 접수 키 저장이나 외부 소유권 확인이 없다. | 초기 후보의 ID 및 Event 검증을 실행했다. 같은 키에 대한 영속 접수나 입력 충돌은 실행하지 않았다. | **미검증.** 사용자 키·소유권은 platform-api, 내부 키와 정규화 입력의 접수·재전송 판정은 Manager와 State Store가 검증한다. |
| INV-20 | [record_validation.go](../../internal/domain/record_validation.go)의 `JobRecord.Validate`와 [record_changes.go](../../internal/domain/record_changes.go)의 완성 후보 검증 | `TestJobRecordValidateReturnsDeterministicRedactedError`, `TestJobRecordValidatePreservesSnapshot`, `TestRecordChangeExistingGuardsAndFinalReferenceValidation`, `TestDomainVerificationRejectsInvalidSourceSnapshots`는 오류의 정확한 범위와 민감 정보 비노출, 잘못된 입력·후보 거절 및 원본 보존을 확인한다. | **부분 통과.** 메모리의 스냅샷과 변경 경로를 확인했다. 손상된 영속 상태의 원본 보존, 자동 복구 억제 및 실행 경로 차단은 State Store와 Manager의 책임이다. |

## 상태 및 명령 검증

| 검증 대상 | 확인한 계약 |
| --- | --- |
| Job 상태 쌍 | 기존 8개 상태의 64개 쌍 중 허용 14개, 금지 50개. 신규 `QUEUED` 진입은 초기 생성에서 검증한다. |
| Attempt 상태 쌍 | 기존 8개 상태의 64개 쌍 중 허용 13개, 금지 51개. 신규 `CREATED`는 최초 접수 또는 업무상 재시도에 포함한다. 동일 상태의 증거 보강은 별도로 검사한다. |
| Job·Attempt 조합 | 64개 중 조건부 허용 24개, 금지 40개. 기존 상태 행렬의 기대값은 설계에서 정하고 별도 테스트에서 취소 의도, 종결 근거, 재시도 예약 등 추가 Guard를 확인한다. |
| 통합 후보와 Event | `NewInitialJobRecord` 및 7개 `With*` 성공 경로의 `JobRecord.Validate()`, 기존 이력과 새 Event의 정확한 종류·개수·순서·참조·시각을 확인한다. 최초 종결 관찰 뒤 소급 `RUNNING` Event가 생기지 않고, 상태를 유지하는 증거 보강에는 Event가 없다. |
| 잘못된 스냅샷 | 정상 동작을 먼저 확인한 동일 명령 입력으로 7개 `With*`와 2개 `Check*`에 잘못된 Event Attempt 참조 및 영값 레코드를 전달한다. 스냅샷 검증 오류, 빈 후보, 효과·변경 플래그, 원본 보존을 확인한다. |

순서 검증은 같은 유효 스냅샷의 독립 사본에서 시작해 첫 후보를 다음 명령에 전달한다. 최초 의도와 취소, 승인과 취소, 승인과 재선정, 재전송 자격과 취소, 실제 종결과 취소, 재시도와 취소, 신뢰할 수 있는 종결과 LOST를 양방향으로 검사한다. 양쪽 LOST 경로에서 현재 Attempt의 늦은 성공은 상충 오류이며 새 세대가 확정된 후보에서 같은 이전 Attempt 관찰은 무변경이다. 실제 저장 경합과 트랜잭션은 별도 실행 환경에서 검증할 책임이다.

## 발견 사항 및 보완

- 기존 통합 테스트의 일부 비교는 호출 후 원본에서 이전 Event 이력을 읽었다. 호출 전에 깊은 사본을 남겨 비교하고, 사전 이력에서 기대값을 구성하도록 수정했다. 두 Event 생성의 성공과 두 번째 ID의 빈 값·중복 오류에서 기존 이력과 여유 배열 영역을 검사한다.
- 정책 판단이 필요한 실패에서 RetryAssessment의 Job·Attempt ID, 세대, 상태, 정책 버전, 사유 귀속을 독립적으로 확인했다. 전송 비교 기준, 바인딩과 승인, 종결 Fact 검증의 빠진 경계도 보완했다.
- README의 재시도 설명을 실제 실패 정책과 일치시키고, 후보에 기록한 Manager 시각과 영속 확정 시점의 차이를 명시했다. 기존 도메인 통합 후보가 구현된 범위와 후속 저장 범위를 갱신했다.

## 실행 결과

| 명령 또는 검사 | 결과 |
| --- | --- |
| `go fmt ./internal/domain` | 통과. 추가 서식 변경 없음. |
| `go test -count=1 ./internal/domain` | 통과. |
| `go test -count=1 -cover ./internal/domain` | 통과. 구문 커버리지 95.9%. 기준 커밋은 94.4%. |
| `go vet ./...` | 통과. |
| `go test -count=1 ./...` | 로컬 루프백을 허용한 재실행에서 통과. |
| `CGO_ENABLED=1 go test -race -count=1 ./...` | GCC를 사용해 통과. 로컬 루프백을 허용한 재실행 결과다. |
| `git diff --check` 및 신규 파일 공백 검사 | 통과. |
| 변경 문서 내부 링크와 계약 표 검증 | 통과. 기준 커밋과 상태·전이·조합 표, INV-01~20 원문, Event 생성 표를 비교했다. |
| 독립 코드 리뷰 | 테스트의 사전 기대값, 오류·무변경 경로, 검증 책임과 후속 범위에서 완료를 막는 문제를 발견하지 않았다. |

기본 Sandbox에서는 기존 Agent·Manager·HTTP 서버 테스트가 `127.0.0.1` 소켓 생성 제한으로 실패했다. 도메인 패키지는 그 실행에서도 일반 테스트와 race 테스트를 통과했다. 전체 두 명령은 승인받은 로컬 루프백 환경에서 다시 실행했다.

## 완료 판정과 Milestone 03 인계

완료 기준은 채택된 상태·Guard·Event 계약과 INV별 현재 책임을 시험으로 추적할 수 있고, 필수 회귀 및 문서 검증을 통과하며, 해결되지 않은 도메인 계약 위반이 없는 것이다. 이번 검증은 이 기준을 충족했다. 재현된 운영 코드 결함은 없었다. 저장과 원격 실행의 인수 검증은 다음 범위를 다룬다.

- **State Store.** 최신 스냅샷과 기반 버전 검사, Job·Attempt·Event의 원자적 저장, 전역 ID·접수 키 고유성, 확정된 순서, 커밋 불확실성 대조와 손상 데이터의 보존·격리를 검증한다. 대상 불변 조건은 INV-01, 14~16, 19~20이다.
- **Manager 실행 경계.** 스케줄러의 재시도 시각, 실행 정책 버전과 분류, 승인 저장을 확인한 뒤의 원격 호출, 기존 대상에서의 조회·취소, 운영 근거 기반 복구와 커밋 불확실 시 동작 보류를 검증한다. 대상 불변 조건은 INV-05, 07, 10, 12~13, 16~17이다.
- **Agent와 실행기.** 실제 슬롯 및 중복 검사, Tombstone과 접수의 원자적 결정, 실행 제한과 단일 종결, 인스턴스 생존 기간의 기록 보존, 실행기·모듈 결과 계약과 외부 종료 의미를 검증한다. 대상 불변 조건은 INV-05, 10, 12~13, 17~18이다.
- **접수 호출 경계.** 사용자별 키의 범위와 소유권 검사, 정규화된 입력 비교, 같은 내부 키의 재응답과 입력 충돌 처리를 검증한다. 대상 불변 조건은 INV-05, 19다.

Issue #54의 커밋 대조, 원시 바이트 복구와 운영 승인 검증은 State Store에서 별도로 기록한다. 검증 근거는 INV-15·16·20의 저장소 경계에 적용된다. 위 표의 Core Domain 판정과 Manager·Agent의 실행 검증 책임은 각각 해당 범위에 적용한다. [State Store 복구 및 검증](state-store.md#커밋-복구와-로컬-관리)
