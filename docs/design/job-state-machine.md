# Job 상태 머신

**상태** 검토 완료

## 배경 및 기존 설계 기준

[핵심 도메인 모델](domain-model.md)은 Job과 Attempt의 수명을 구분한다. Manager는 사용자 요청인 Job의 상태와 최종 결과를 확정하고, Agent는 개별 Attempt의 실행 사실을 관리하고 보고한다. Manager는 Job과 첫 Attempt가 함께 저장된 뒤에 접수를 확정한다. Event에는 확정된 도메인 변경을 저장 순서대로 기록한다. [README의 작업 모델과 저장](../../README.md#작업-모델과-저장)

시작 요청의 응답이 유실되면 원래 Agent 인스턴스와 동일 Attempt를 대조한다. 새 ID와 Generation은 업무상 재시도로 새 Attempt를 생성할 때 부여한다. Agent의 실행 제한 시간은 슬롯 확보 및 Attempt 접수 시점부터 적용한다. [ADR 0006](../adr/0006-attempt-dispatch-and-recovery.md) · [ADR 0002](../adr/0002-attempt-timeout.md)

## 설계 대안과 선택 근거

| 대안 | 장점 | 비용 |
| --- | --- | --- |
| 프로토타입의 9개 상태 유지 | Job 조회에서 전달 단계에 들어갔는지 바로 볼 수 있다. | `DISPATCHING`에는 슬롯 부족, 전송 중, 응답 유실, 접수 후 관찰 대기가 섞인다. 실행 가능성 판단과 복구에는 별도의 Attempt 정보가 필요하다. |
| **Job 상태 8개, Attempt에 전달 정보 보관** | Job에서 실행 진행, 재시도 대기, 취소 진행을 구분하고, 전달과 복구의 증거를 Attempt에 모을 수 있다. | `QUEUED`가 포함하는 전달 단계를 구별하려면 Attempt 정보를 확인해야 한다. |
| 재시도 대기와 취소 진행도 별도 정보로 표현 | Job 상태값의 수가 줄어든다. | 호출자가 여러 값을 조합해야 대기와 취소 진행을 구분할 수 있다. |

8개 상태를 채택한다. 프로토타입의 `DISPATCHING`은 Manager가 시작 의도를 저장하는 시점부터 사용됐다. 이 설계에서는 Attempt의 **실행 의도, 대상 바인딩, 전송 가능 기록, 접수 증거, 실행 참조**가 그 정보를 담는다. 대상 바인딩은 실행 의도와 대상 `AgentInstanceID`의 확정된 연결이다. Agent는 대상 인스턴스 ID가 자신의 ID와 일치하는 요청만 접수한다. [통신 계약의 식별자와 동일성](communication-contract.md#식별자와-동일성)

## 상태별 의미와 종결 여부

| Job 상태 | 의미 | 종결 |
| --- | --- | --- |
| `QUEUED` | Manager가 현재 Attempt의 실행 접수를 아직 확정하지 않았다. 초기 상태이며 슬롯 대기, 전달 중, 시작 응답 유실을 포함할 수 있다. Agent에서는 이미 실행 중일 수 있다. | 아니요 |
| `RUNNING` | Manager가 현재 Attempt의 Agent 슬롯 확보와 접수 또는 그에 준하는 신뢰할 수 있는 실행 중 관찰을 저장했다. 실행기의 실제 작업 시작 시각은 별도 실행 사실이다. | 아니요 |
| `RETRY_WAIT` | 현재 Attempt가 종결됐고 업무상 재시도가 허용되어, 다음 Attempt의 생성 예정 시각을 기다린다. | 아니요 |
| `CANCELLING` | Manager가 사용자 취소 의도를 저장했고, 취소 완료를 별도로 확정하는 중이다. | 아니요 |
| `SUCCEEDED` | Manager가 현재 Attempt의 성공을 Job의 최종 결과로 확정했다. | 예 |
| `FAILED` | 마지막 Attempt의 확정 결과가 실패, `LOST` 또는 사용자 취소 의도 없는 Agent 자체 중단이며, 업무상 재시도를 진행할 수 없다. | 예 |
| `TIMED_OUT` | 마지막으로 확정된 Attempt가 실행 제한 시간을 초과했고, 업무상 재시도를 진행할 수 없다. | 예 |
| `CANCELLED` | Manager가 사용자 취소 의도에 따라 Job 취소를 확정했다. | 예 |

`QUEUED`만으로 실행 요청을 보낼 수 있는지, 즉시 취소할 수 있는지 판단할 수 없다. Manager는 현재 Attempt의 실행 의도와 대상 바인딩, 전송 가능 기록, 접수·시작 가능성에 대한 증거를 함께 확인한다.

## 전체 상태 전이표

여러 출발 상태가 적힌 행은 각 상태에서 같은 Guard를 적용한다. 이 표는 **Job 상태가 바뀌는 전이**를 정의한다. 같은 상태에서 Attempt 정보만 바뀌는 동작은 다음 절에서 다룬다.

| 출발 | 도착 | Trigger | Guard | 원자적으로 반영할 변경 |
| --- | --- | --- | --- | --- |
| 신규 | `QUEUED` | Job 접수 | 요청이 검증됐고 새 접수임 | Job, 첫 Attempt ID와 Generation 1, 관련 생성 Event |
| `QUEUED` | `RUNNING` | Agent 접수 또는 실행 중 관찰 확인 | 현재 Attempt와 대상이 일치하는 신뢰할 수 있는 관찰이며, 취소 의도가 없음 | 확인된 Attempt 정보, Job 상태, 관련 Event |
| `QUEUED`, `RUNNING` | `SUCCEEDED` | 성공 결과 확인 | 현재 Attempt의 유효한 종결 결과이며, 취소 의도가 없음 | Attempt 성공 결과, Job 상태 및 성공 Attempt 참조, 관련 종료 Event |
| `QUEUED`, `RUNNING` | `RETRY_WAIT` | 실패 계열의 종결 결과 확인 | 현재 Attempt가 종결됐고, 취소 의도가 없으며, 실패 유형이 재시도를 허용하고 남은 시도 횟수가 있음 | Attempt 결과와 사유, Job 상태와 다음 재시도 예정 시각, 관련 Event. 현재 ID와 Generation 유지 |
| `QUEUED`, `RUNNING` | `FAILED` | 실패·`LOST`·Agent 자체 중단 확인 | 현재 Attempt의 확정 결과이며, 취소 의도가 없고, 실패 유형이나 남은 시도 횟수에 따라 재시도할 수 없음 | Attempt 결과와 사유, Job의 최종 판정, 관련 종료 Event |
| `QUEUED`, `RUNNING` | `TIMED_OUT` | Attempt 실행 제한 시간 초과 확인 | 현재 Attempt의 `TIMED_OUT`이 확정됐고, 취소 의도가 없으며, 실패 유형이나 남은 시도 횟수에 따라 재시도할 수 없음 | Attempt의 시간 초과 결과, Job의 최종 판정, 관련 종료 Event |
| `RETRY_WAIT` | `QUEUED` | 재시도 예정 시각 도달 | 예정 시각 이상이고, 대기 중인 현재 Attempt ID와 Generation이 일치하며 해당 Attempt가 이미 종결됨. 취소 의도가 없고 재시도 정책 및 남은 시도 횟수가 여전히 허용함 | 새 Attempt ID와 다음 Generation, 현재 Attempt 교체, 예정 시각 제거, 관련 생성 Event |
| `QUEUED`, `RUNNING`, `RETRY_WAIT` | `CANCELLING` | 첫 사용자 취소 의도 저장 | 최신 Job이 활성 상태이며 기존 취소 의도가 없음 | Job 상태와 취소 의도, 남아 있는 재시도 예정 시각 제거, 취소 의도 Event |
| `CANCELLING` | `CANCELLED` | 취소 완료 확정 | 현재 Attempt가 시작할 가능성이 없다고 확인했거나, 실제 종료 또는 ADR 0006에 따른 `LOST`를 확정함. 재시도 대기에서 취소한 경우에는 이미 종결된 현재 Attempt를 확인함 | 미실행인 현재 Attempt도 종결하거나 확인된 실제 종료 결과를 기록함. 이미 종결된 Attempt는 보존함. Job의 취소 완료와 관련 Event |

첫 신뢰할 수 있는 관찰이 종결 결과라면 `QUEUED`에서 바로 판정한다. 실제 관찰하지 않은 `RUNNING` 전이나 Event를 소급해 만들지 않는다.

### Go 구현과 변경 후보

`NewInitialJobRecord`는 호출자가 전달한 Job·Attempt·Event ID와 Manager 시각, 실행 설정과 재시도 정책으로 `QUEUED` Job, Generation 1의 `CREATED` Attempt 및 `JOB_ACCEPTED`·`ATTEMPT_CREATED` Event를 구성하고 검증한다. 이후 `Plan*`은 전달받은 `JobRecord`를 검증하고 개별 변경 후보를 계산한다. 전체 후보가 필요한 호출부는 `WithAttemptObservation`, `WithCancelRequest`, `WithCancelCompletion`, `WithRetry`를 사용한다. 이 메서드들은 각 Plan의 결과와 관련 Event를 하나의 검증된 `JobRecord` 후보로 조립한다. [Go 통합 변경 후보](domain-invariants.md#go-통합-변경-후보)

| API | 반환 계약과 검증 범위 |
| --- | --- |
| `PlanAttemptObservation` | 검증된 보고의 귀속을 확인하고 Job·Attempt 변경 후보와 `ObservationEffect`를 반환한다. 첫 접수나 종결로 Job의 상태가 바뀌면 기존 결과 매핑을 적용한다. |
| `PlanCancelRequest` | 최초 취소 의도와 `CANCELLING` Job을 제안하며 기존 예약을 지운다. 반복 취소와 종결 Job의 취소 요청은 변경 없이 반환한다. |
| `PlanCancelCompletion` | 이미 종결된 현재 Attempt를 승계한 `CANCELLING` Job의 `CANCELLED` 후보를 제안한다. 취소 중 처음 확정되는 종결은 `PlanAttemptObservation`으로 Job과 Attempt 결과를 함께 반영할 후보를 만든다. |
| `PlanRetry` | 예약 도달, 현재 ID·세대, 잔여 횟수, 결과의 재시도 자격을 검사하고 새 `CREATED` Attempt와 현재 참조를 교체할 `QUEUED` Job을 반환한다. 증가 전 잔여 횟수를 검사하고 같은 Job에 이미 있는 ID를 거절한다. |
| `CheckStartEligibility` | 현재 Attempt의 ID·세대와 취소 의도가 없는 `QUEUED` Job을 확인한다. Attempt 명령은 이 Job 검사를 공유하며 바인딩과 발송 전제를 추가로 확인한다. |

`AttemptObservation`에는 원래 보고의 참조와 검증된 사실을 전달한다. 이전 입력의 `Proposed`와 전체 `Comparison`을 대체하며, 전달받은 스냅샷에서 Attempt 변경과 효과를 계산한다. 발송 승인이 필요한 보고는 동일 바인딩의 기존 승인과 대조한다. 원격 증거의 진위와 모듈 결과의 의미상 비교는 해당 계약을 아는 호출 경계에서 수행한다. [Attempt 관찰 증거 갱신](attempt-state-machine.md#관찰-증거-갱신)

`ObservationUnchanged`는 기존 Job 사본과 빈 Attempt 후보를 반환한다. 실제 이력에 있는 이전 보고, 동일 종결 보고, 종결 뒤 도착한 진행 보고에는 이 효과를 적용한다. `ObservationAttemptOnly`는 Job의 `UpdatedAt`을 보존하고 Attempt 후보를 반환한다. `ObservationJobAndAttempt`는 두 후보를 같은 변경에 반영해야 한다. 알려진 참조와 모순되거나 확정 종결과 상충하는 보고는 오류를 반환한다.

실패별 재시도 분류가 필요한 명령은 `RetryAssessment`를 받는다. 판단은 저장된 정책 버전과 동일한 Job·Attempt·세대·종결 결과에 귀속되어야 한다. 신규 예약의 기준은 해당 Attempt의 종결 판정 시각이며, 저장된 `Delay`를 적용한다. 확정된 `LOST`에는 ADR 0006의 잔여 횟수 규칙을 적용한다.

`WithAttemptObservation`은 기존 효과와 함께 전체 후보를 반환한다. `ObservationUnchanged`이며 오류가 없으면 기존 내용의 분리된 사본을 반환한다. 오류가 발생하면 후보를 폐기한다. Scheduler와 State Store는 실제 예약 도달의 실행 처리와 최신 상태의 원자적 확정을 담당한다. [Event 생성 계약](domain-invariants.md#event-생성-계약)

## Trigger, Guard 및 원자적 변경

Trigger는 접수, 사용자 취소, 재시도 시각 도달, 검증된 실행 관찰과 같이 저장 판단을 시작하게 하는 사실이다. Guard는 그 판단을 최신 레코드에 적용할 수 있는 조건이다. Manager는 관련된 현재 Attempt ID와 Generation, 취소 의도, 전이 조건을 같은 변경 단위에서 확인하고 Job·Attempt·Event 변경을 함께 저장한다.

| Job 상태를 유지하는 동작 | Guard | 반영할 내용 |
| --- | --- | --- |
| `QUEUED`에서 시작 의도 승인 | 현재 Attempt가 일치하고 시작 자격을 충족하며 취소 의도가 없음 | 실행 의도와 대상 `AgentInstanceID`를 함께 저장함 |
| `QUEUED`에서 현재 대상에 대한 발송 승인 | 최신 Job에서 현재 Attempt ID·Generation과 대상 바인딩이 일치하고 취소 의도가 없으며 시작 전제를 충족함 | 해당 바인딩의 전송 가능 기록을 확정하고 그 저장을 확인한 뒤 외부 요청을 보낼 수 있음 |
| `QUEUED`에서 최초 전달 대상 재선정 | 현재 바인딩의 전송 가능 기록이 없고 이전 송신 권한과 지연 전달 가능성이 없으며 취소 의도가 없음 | 같은 Attempt ID·Generation·입력을 유지하며 새 대상을 확정하고 이전 바인딩 이력을 보존함 |
| 전달 결과나 실행 참조 대조 | 저장하려는 관찰이 현재 Attempt와 저장된 대상 바인딩에 귀속됨 | 새로 확인된 접수 관련 정보 또는 실행 참조만 저장함. `RUNNING`이나 종결의 Guard가 충족되면 전이표를 적용함 |
| `RUNNING` 또는 `CANCELLING`에서 진행 사실 확인 | 신뢰할 수 있는 현재 Attempt 관찰이며 새로운 정보임 | Attempt의 확인된 진행 사실을 갱신함. `CANCELLING`은 취소 완료 조건까지 유지함 |
| 반복 조회, 같은 정보 재수신, 대기 조건 미충족 | 확정할 새 도메인 사실이 없음 | 저장 상태, 갱신 시각, Event를 유지함 |

Event는 실행 의도 최초 저장이나 종료 확정처럼 새로 성립한 도메인 사실을 남긴다. 관찰이나 조회마다 Event를 추가하지 않는다. 원격 시작·조회·취소 호출은 저장 경계 밖에서 수행하며, 그 결과를 반영할 때 최신 Guard를 다시 검사한다.

전송 가능 기록은 현재 바인딩에 대한 발송 허가를 나타낸다. 실제 전송이나 접수는 별도 증거로 확인한다. 대상 재선정과 이전 대상의 발송 승인은 같은 영속 변경 경계에서 순서를 결정한다. 먼저 확정된 바인딩과 맞지 않는 늦은 발송 승인이나 재선정은 거절한다. 같은 시작 요청을 재전송할 때도 현재 바인딩과 발송 전제, 취소 의도를 다시 확인한다. [통신 계약의 대상 재선정](communication-contract.md#동일-attempt의-대상-재선정)

## 금지 전이

- 종결 Job을 다시 활성화하거나 다른 종결 상태로 덮어쓰는 전이. 사용자가 새 실행을 접수하면 새 Job으로 처리하며, 기존 접수 멱등성 기준에 따른 재전송이면 기존 Job을 반환한다. [ADR 0004](../adr/0004-job-ownership.md)
- 같은 Attempt에서 `RUNNING`을 `QUEUED`로 되돌리는 전이. 늦게 도착한 진행 관찰이나 통신 장애를 근거로 상태를 후퇴시키지 않는다.
- `CANCELLING`에서 `CANCELLED` 이외의 상태로 전이하거나, 취소 의도가 저장된 Job에서 업무상 재시도 또는 신규 시작을 승인하는 동작.
- 이전 Attempt 결과를 다시 받아 `RETRY_WAIT`을 종결 또는 다른 활성 상태로 바꾸는 전이. `RETRY_WAIT`에서 벗어나는 조건은 재시도 생성 또는 취소 의도 저장이다.
- 접수 불확실, 일시적 연결 실패, 단순 기록 부재만으로 상태를 종결하거나 Generation을 올리는 동작.

## Attempt 결과와 Job 판정 규칙

| 현재 Attempt의 확정 결과 | 사용자 취소 의도가 없는 Job의 판정 |
| --- | --- |
| `SUCCEEDED` | `SUCCEEDED` |
| `FAILED` | 재시도 허용 시 `RETRY_WAIT`, 재시도 불가 시 `FAILED` |
| `TIMED_OUT` | 재시도 허용 시 `RETRY_WAIT`, 재시도 불가 시 `TIMED_OUT` |
| `LOST` | 남은 시도가 있으면 `RETRY_WAIT`, 소진했으면 `FAILED` |
| Agent 자체 중단(`CANCELLED`) | 재시도 허용 시 `RETRY_WAIT`, 재시도 불가 시 `FAILED` |

재시도하려면 **남은 시도 횟수와 실패 유형에 대한 정책을 모두 충족**해야 한다. 확정된 `LOST`는 ADR 0006에 따라 재시도 가능한 유형으로 다룬다. 재시도가 허용되면 Manager가 현재 Attempt의 종결을 확정하는 시각에 Job의 재시도 간격을 더하고, 그 예정 시각을 같은 변경에서 저장한다. 예정 시각에 도달한 뒤 실제로 새 Attempt를 저장할 때만 새 ID와 Generation을 부여한다. 세부 실패 유형 분류는 후속 설계에서 정한다. [ADR 0006](../adr/0006-attempt-dispatch-and-recovery.md)

Job의 최종 실패 유형은 **마지막으로 확정된 Attempt**를 기준으로 한다. 예를 들어 첫 Attempt가 시간 초과되고 마지막 Attempt가 실패하면 Job은 `FAILED`다. Job `TIMED_OUT`은 마지막 Attempt의 실행 제한 시간 초과로 종결됐음을 의미한다. 초기 큐 대기와 재시도 대기는 이 제한 시간에 포함되지 않는다. [ADR 0002](../adr/0002-attempt-timeout.md)

사용자 취소 의도가 먼저 저장됐다면 Job은 취소 완료 조건에 따라 `CANCELLED`로 확정하며 Attempt의 실제 결과는 보존한다. Agent 자체 중단은 Attempt의 관찰 결과로 보존하고, 사용자 취소 의도가 없는 Job에는 실행 실패의 재시도 및 최종 판정 규칙을 적용한다.

## 취소, 완료, 재시도 및 시작 승인 경합

취소 요청 접수는 사용자의 의도를 저장하는 단계다. 취소 완료는 Manager가 시작 가능성이나 종료 사실을 확인해 Job을 종결하는 단계다. 두 판단은 현재 Job 레코드의 성공적인 저장 순서에 따른다.

| 경합 또는 시점 | 판정 |
| --- | --- |
| 취소 의도가 완료 판정보다 먼저 저장됨 | 실제 Attempt 결과는 보존하고 Job은 `CANCELLED`로 확정한다. |
| Job의 종결 판정이 취소보다 먼저 저장됨 | Job과 Attempt의 확정 결과를 보존한다. 이전에 완료된 취소에 대한 재요청도 새 Event를 만들지 않는다. |
| 취소 의도가 재시도 생성보다 먼저 저장됨 | 다음 Attempt와 Generation을 생성하지 않는다. 재시도 대기의 기존 Attempt는 이미 종결됐으므로 기존 결과를 보존하고 Job의 취소를 마무리한다. |
| 재시도 생성이 취소 의도보다 먼저 저장됨 | 취소는 새 현재 Attempt에 적용된다. 해당 Attempt의 시작 가능성 또는 종료를 확인해 취소를 마무리한다. |
| 취소 의도가 신규 시작 또는 발송 승인보다 먼저 저장됨 | 신규 시작·발송을 승인하거나 대상을 재선정하지 않는다. 시작 가능성이 없다고 확인한 미실행 Attempt를 Job과 함께 종결한다. |
| 전송 가능 기록이 취소 의도보다 먼저 저장됐고 요청이 이미 전송 중이거나 전송 여부가 불확실함 | 원래 바인딩의 동일 Attempt를 대조한다. Agent의 취소가 시작 접수보다 먼저 확정되면 Tombstone으로 지연된 시작을 차단한다. 취소 접수 응답이나 단순 기록 부재만으로 취소 완료를 확정하지 않는다. [통신 계약의 지연 시작 차단](communication-contract.md#지연-시작-차단과-tombstone) |

`LOST`로 인한 `CANCELLED`는 Manager의 Job 최종 판정이다. 이 경우 외부 실행이 물리적으로 종료됐는지 또는 외부 시스템에 부수 효과가 남았는지는 확인할 수 없을 수 있다. [도메인 모델의 취소와 복구](domain-model.md#복구-판단의-경계)

## 중복 관찰과 장애 복구

- 현재 Attempt의 종결 결과와 같은 보고는 Job과 Attempt의 상태, 결과, Event, 갱신 시각을 유지한다. 같은 상태명이라도 확정 결과나 실패 사유가 상충하면 기존 기록을 보존하고 운영에서 진단한다. [통신 계약의 식별자와 동일성](communication-contract.md#식별자와-동일성)
- 이전 Attempt ID·Generation 또는 이전 대상 바인딩의 관찰은 반영하지 않는다. 현재 Attempt의 종결 이후 도착한 진행 보고도 기존 상태를 되돌릴 수 없다.
- Manager 재시작 시 저장한 현재 Attempt ID와 Generation, 대상 바인딩, 전송 가능 기록, 취소 의도, 재시도 예정 시각을 사용한다. 전송이 확인됐거나 전송 가능 기록이 남아 있으면 원래 인스턴스·동일 Attempt·동일 입력으로 대조한다. 재시작으로 재시도 예정 시각을 다시 계산하지 않는다.
- 전달 또는 전달 시도가 확인된 실행에는 원래 인스턴스의 검증된 교체·퇴역이나 해당 실행 기록의 실제 유실을 바탕으로 `LOST`를 판정하는 경로를 적용한다. 실행에 귀속되는 근거와 지연 시작의 신규 접수 차단을 확인하고, 확보할 수 있는 신뢰할 수 있는 종결 결과를 우선 반영한다.
- 실제 전송 여부가 불확실하면 전송 가능 기록의 확정, 원래 인스턴스의 검증된 퇴역, 지연 시작의 신규 접수 차단, 실행 기록의 복구 불가를 모두 확인한 경우 `LOST`를 판정할 수 있다.
- 권위 있는 퇴역 및 기록 복구 불가 증거를 제공하는 기능이 없는 환경에서는 자동 `LOST`를 허용하지 않는다. 일시적 연결 장애, 단순 기록 부재, 새 인스턴스 ID 또는 시간 경과만 확인됐다면 기존 상태를 유지한다. 이미 저장한 종결 결과는 보존하며, `LOST`가 확정되면 기존 취소·재시도 정책을 적용한다. [ADR 0006](../adr/0006-attempt-dispatch-and-recovery.md) · [통신 계약의 복구 판정](communication-contract.md#전송-불확실성과-복구-판정)

## 불변 조건 및 검증 사례

### 불변 조건

- Job에는 첫 Attempt부터 이력이 있다. 현재 Attempt는 ID와 Generation으로 식별하며 업무상 재시도의 성공적인 저장에서만 교체한다.
- 재시도 예정 시각은 `RETRY_WAIT`에서만 유효하다. Job이 취소 의도를 저장하면 남은 시도 횟수와 무관하게 새 Attempt와 신규 시작 승인이 금지된다.
- 종결 Job의 상태와 확정 결과, 종결 Attempt의 결과와 실패 사유를 보존한다. `RETRY_WAIT` 단계에서 Job을 취소해도 이전 Attempt의 결과는 유지된다.
- 부분 저장을 허용하지 않는다. 저장 실패가 확정되면 이전 레코드를 유지한다. 실행 의도, 대상 재선정 또는 전송 가능 기록의 저장 여부가 불확실하면 권위 있는 영속 상태를 대조할 때까지 관련 시작 요청을 보류한다. 저장 응답 유실 등에서 확정 상태를 제공하는 방법은 State Store 설계에서 정한다.

### 검증 사례

| 시나리오 | 기대 결과 |
| --- | --- |
| 첫 접수, 동일 접수 재전송 | 신규 접수에만 Job, Generation 1의 Attempt와 관련 Event가 함께 생기고, 재전송은 기존 Job을 사용한다. |
| 슬롯 대기, 실행 의도·전송 가능 기록 저장, 접수 확인 | 같은 ID와 Generation을 유지한다. 실행 의도나 전송 가능 기록 또는 반복 미접수 관찰에는 `QUEUED`가 유지되고, 검증된 접수에 `RUNNING`을 확정한다. |
| 실행 제한 시간보다 긴 슬롯 대기 후 Agent 접수 | 대기만으로 `TIMED_OUT`이 되지 않는다. 슬롯 확보와 접수부터 해당 Attempt의 제한 시간을 적용한다. |
| 첫 관찰이 성공, 실패 또는 시간 초과 | `RUNNING` 전이와 Event 없이 결과를 확정하거나 정책에 따라 `RETRY_WAIT`에 들어간다. |
| 재시도 허용 실패와 재시도 불가 실패 | 같은 시도 잔여 횟수에서도 실패 유형에 따라 대기 또는 종결로 구분한다. 재시도 예정 시각 이전에는 기존 Attempt를 유지하고, 시각에 도달하면 한 번만 새 ID와 Generation을 저장한다. |
| 마지막 Attempt가 실패·시간 초과·`LOST`·Agent 자체 중단 | `FAILED` 또는 `TIMED_OUT` 매핑을 확인한다. 첫 시도의 시간 초과 후 후속 시도가 성공하면 Job은 `SUCCEEDED`이며 각 Attempt 결과가 남는다. |
| 미실행, 접수 불확실, 재시도 대기 중 취소 | 시작 가능성이 없는 미실행 Attempt를 Job과 함께 종결한다. 불확실한 접수는 `CANCELLING`에서 대조한다. 재시도 대기 취소 시 기존 종료 결과를 보존하고 예정 시각을 제거한다. |
| 취소와 완료·재시도·시작 또는 발송 승인 경합 | 각각의 저장 순서를 재현해 확정 결과와 새 Attempt·발송 승인 여부를 확인한다. Agent의 취소가 접수보다 앞서면 Tombstone이 지연 시작을 막는다. |
| `CANCELLING`에서 실행 중 보고 또는 확정된 `LOST` 도착 | 실행 중 보고는 Agent 사실만 갱신한다. `LOST` 확정은 Attempt에 남고, Job은 취소 완료된다. |
| 동일 종결 보고, 상충 보고, 늦은 진행 보고, 이전 세대 보고 | 기존 상태·결과·Event·갱신 시각을 보존한다. 상충 보고는 진단한다. |
| 발송 승인과 대상 재선정 경합, 커밋 결과 불확실 | 한 바인딩으로만 발송하고 같은 Attempt의 ID·Generation을 유지한다. 저장 결과가 불확실하면 대조 전까지 관련 시작을 보류한다. |
| 응답 유실, Manager 재시작, 일시적 단절 | 원래 인스턴스와 동일 Attempt를 대조하며 기존 상태와 재시도 일정을 유지한다. |
| 전송 가능 기록 뒤 실제 호출 전 종료, 원래 Agent 퇴역 | 권위 있는 퇴역, 지연 시작의 신규 접수 차단, 기록 복구 불가를 모두 확인하면 `LOST`와 Job 판정을 함께 저장한다. 검증 기능이 없거나 근거가 부족하면 자동 판정을 보류한다. 확보할 수 있는 신뢰할 수 있는 종결 결과를 우선한다. |
| 종결 Job에 취소 또는 재시도 요청, 개별 변경 저장 실패 | 종결 상태와 결과가 유지되고, Job·Attempt·Event의 부분 저장이 발생하지 않는다. |

## 기존 ADR과의 일관성

| ADR | 반영 기준 |
| --- | --- |
| [0002 — Attempt 실행 제한 시간](../adr/0002-attempt-timeout.md) | Agent의 슬롯 확보와 접수부터 Attempt 제한 시간을 잰다. 슬롯 대기와 재시도 대기는 타이머에서 제외한다. |
| [0003 — 실행 정책과 입력 검증](../adr/0003-input-validation.md) | 검증된 실행 정책으로 전이한다. 모듈 검증과 Agent의 로컬 실행 가능 여부는 각 책임 경계에 둔다. 슬롯 부족은 같은 Attempt에서 대기한다. |
| [0004 — Job 소유권과 멱등성](../adr/0004-job-ownership.md) | `platform-api`의 사용자 소유권 및 접수 멱등성 범위를 유지한다. 기존 접수의 재전송은 기존 Job을 반환한다. |
| [0005 — 설정 정책](../adr/0005-configuration-policy.md) | 전이는 검증된 Job 실행 정책을 사용하며, 프로세스 설정의 입력 방식과 우선순위에 의존하지 않는다. |
| [0006 — Attempt 전송 불확실성과 장애 복구](../adr/0006-attempt-dispatch-and-recovery.md) | 원래 대상에 대한 발송 근거와 복구 증거를 확인한다. 확정된 `LOST`에는 현재 취소 의도와 기존 재시도 정책을 적용한다. |

## 미결정 사항 및 후속 설계 범위

- **Attempt State Machine**에서 미실행 Attempt의 구체적 종결 상태와 시간 정보, 접수·실행·종료의 세부 상태 및 전이를 정한다.
- **운영 및 Agent 설계**에서 [통신 계약](communication-contract.md)의 퇴역·기록 복구 불가 증거를 제공하는 절차와 Tombstone 및 실행 기록의 용량·보존 구현을 정한다.
- **재시도 상세 정책**에서 실패 유형을 분류하고 어떤 유형에 업무상 재시도를 허용할지 정한다.
- **State Store 및 API 설계**에서 원자적 갱신의 구현, 커밋 결과가 불확실한 경우의 복구 계약, 저장소 스키마, Event 조회와 HTTP 요청·응답 형식을 정한다.
