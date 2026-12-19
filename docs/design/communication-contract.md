# Manager–Agent 통신 계약

**상태** 검토 완료

**관련 작업** [Issue #32 — Manager–Agent Communication Contract](https://github.com/OZAM0415/Orchestrator/issues/32) · [Issue #56 — 상태 조회](https://github.com/OZAM0415/Orchestrator/issues/56)

R01에서 두 서비스의 생존 확인과 [상태 조회](#상태-조회)를 연결했다. Attempt 시작·조회·취소·복구는 후속 단계의 설계 계약이다. [첫 번째 릴리스 로드맵](../roadmap/first-release.md)

**복구 정책** [ADR 0006 — Attempt 전송 불확실성과 장애 복구](../adr/0006-attempt-dispatch-and-recovery.md)을 따른다.

## 통신 구조와 책임

초기 구성은 단일 Manager, 단일 슬롯 Agent 한 대, 고정된 단일 Endpoint다. Manager는 HTTP로 상태를 조회하고 Attempt 시작·조회·취소를 요청한다. Agent는 실행 접수, 슬롯 확보, 실행기 호출, 자신이 관리하는 실행의 종결 사실을 제공한다. Manager는 관찰을 대조해 Job·Attempt·Event를 영속적으로 확정한다. Agent의 능동 보고나 브로커 없이 조회로 유실된 응답을 대조할 수 있다. 조회 주기와 관찰 지연은 Controller 설계에서 다룬다. [README의 요청 흐름](../../README.md#요청-한-건의-실행-흐름) · [핵심 도메인 모델](domain-model.md)

논리적 계약은 명령, 접수 증거, 관찰 결과의 의미를 정의한다. HTTP 계층은 이 의미를 경로·상태 코드·메시지에 매핑한다. Manager는 최신 Job과 Attempt의 Guard를 확인한 후 원격 동작을 준비하고, 호출은 영속 변경 경계 밖에서 수행한다. 응답을 적용할 때 현재 ID·Generation·대상 바인딩·취소 의도를 다시 검증하고 관련 Event와 함께 확정한다. [Job의 전이와 Guard](job-state-machine.md#trigger-guard-및-원자적-변경) · [도메인 불변 조건](domain-invariants.md#원자적-변경과-event-일관성)

## 식별자와 동일성

| 항목 | 의미와 검증 규칙 |
| --- | --- |
| `JobID`, `AttemptID`, `Generation` | 시작·조회·취소에서 해당 시도의 소속과 세대를 식별한다. Agent의 중복 검사 키는 인스턴스 내 `AttemptID`다. 같은 ID의 다른 소속·세대·고정 실행 입력은 충돌이며, 별개 실행을 만들지 않는다. |
| `AgentInstanceID` | 요청에는 기대 대상, 응답에는 실제 인스턴스를 싣는다. 대상이 불일치하면 Agent는 실행·슬롯·차단 기록을 변경하지 않는다. Manager는 다른 인스턴스의 실행 보고를 원래 시도에 적용하지 않는다. |
| 대상 바인딩 | Manager가 현재 Attempt에 대해 확정한 실행 의도와 대상 인스턴스의 연결이다. 응답, 복구 증거와 발송 승인은 그 바인딩에 귀속된다. 재선정 뒤 같은 인스턴스 ID가 다시 선택돼도 과거 바인딩의 발송 권한을 재사용하지 않는다. |
| `RunRef` | 원래 인스턴스의 실행을 가리키는 선택적 참조다. 존재만으로 접수를 확정하지 않는다. 참조가 없더라도 원래 대상, Job ID, Attempt ID, Generation으로 조회·취소할 수 있다. |

같은 실행 요청인지는 **접수 시 확정한 계약 버전의 정규화된 값**으로 판단한다. 모듈·버전·실행 백엔드·파라미터·Attempt 제한 시간과 실행을 바꾸는 고정 옵션이 비교 대상이다. 소속과 세대도 일치해야 한다. 변경된 기본값으로 다시 정규화하지 않는다. JSON 객체의 키 순서와 전송 공백, 추적 정보는 제외하며, 실행 입력의 문자열과 배열 순서는 모듈 계약에 따른다. Manager의 재시도 횟수와 간격은 실행 명령에 포함하지 않는다.

종결 보고는 같은 인스턴스와 Attempt에 귀속된 **종결 상태, 모듈 계약에 따른 결과 또는 안정된 사유 코드와 의미 있는 세부 값**으로 비교한다. 취소 출처나 시간 초과의 종류처럼 판정에 영향을 주는 사유도 비교 대상이다. 같은 의미의 보고는 상태·결과·Event·갱신 시각을 유지한다. 결과나 사유가 상충하면 최초 확정을 보존하고 진단한다. 관찰·저장 시각은 비교에 사용하지 않으며, 이미 확인한 Agent 접수·실제 종료 시각의 충돌은 별도로 진단한다. [Attempt의 시간과 종결 불변성](attempt-state-machine.md#시간-정보와-종결-불변성)

## 상태·시작·조회·취소 계약

**상태 조회.** `/healthz`는 프로세스 생존을 확인한다. `/v1/status`는 실제 인스턴스 ID, 실행기 준비, 슬롯 총량과 가용량, 신규 접수 가능 여부와 사유를 반환한다. 상태 조회는 슬롯을 예약하지 않는다. Agent는 신규 시작 처리에서 슬롯과 접수 여부를 결정한다. 기존 접수·종결·차단 기록을 반환하는 경로는 신규 접수 제한과 분리한다.

**시작.** Manager는 실행 의도와 현재 바인딩의 전송 가능 기록을 영속적으로 확정한 뒤 고정 입력을 보낸다. Agent는 인증, 통신 버전, 대상과 시도 식별자를 검사한다. 기존 접수의 입력 일치, 차단 기록 확인, 신규 요청의 준비 상태·슬롯·기록 보존 용량 확인, 실행 접수 기록을 하나의 결정으로 처리한다. 최초 접수에만 슬롯과 제한 시간을 할당한다. [도메인 모델의 중복 접수](domain-model.md#중복-접수와-취소) · [ADR 0002](../adr/0002-attempt-timeout.md)

| 시작 결과 | 의미와 Manager 판단 |
| --- | --- |
| `ACCEPTED` / `ALREADY_ACCEPTED` | 새로 슬롯을 확보해 접수했거나, 이미 같은 실행을 접수했다. 기존 관찰을 반환할 수 있으며, 신뢰할 수 있는 접수 또는 종결 결과를 상태 머신에 따라 반영한다. |
| `ATTEMPT_CONFLICT` / `INSTANCE_MISMATCH` | 식별·고정 입력이 충돌했거나 대상 인스턴스가 다르다. 응답 인스턴스에서는 해당 요청으로 실행을 변경하지 않는다. 원래 대상의 접수·유실은 별도로 대조한다. |
| `BUSY` / `NOT_READY` / `RECORD_CAPACITY_EXHAUSTED` | 해당 요청을 접수하지 않았다. 기존 Attempt와 Generation을 보존하며, 앞선 요청이나 지연 요청의 접수 가능성을 이 응답으로 배제하지 않는다. |
| `REJECTED` | 요청 자체가 거절됐다. Attempt 전체가 한 번도 접수되지 않았고 이후에도 시작될 수 없다는 충분한 증거 없이 영구 실행 실패를 확정하지 않는다. |
| `BLOCKED_BEFORE_START` | 해당 ID는 미접수이고 이 인스턴스에서 다시 접수할 수 없도록 차단됐다. 차단 원인은 사용자 취소와 실행 전 영구 거절로 구분한다. 영구 거절에 의한 차단은 원래 대상에 대한 기존 요청까지 배제할 수 있는지 대조한 뒤 `FAILED` 판정의 근거로 사용한다. 먼저 저장한 취소 의도가 있다면 미실행 취소 규칙을 적용한다. |

**조회.** 원래 대상과 시도 ID로 `OBSERVED`의 접수·실행 중·종결 사실, `BLOCKED_BEFORE_START`의 차단 증거, `NOT_FOUND`의 조회 시점 기록 부재를 구분한다. 첫 신뢰할 수 있는 관찰이 종결이면 중간 `RUNNING`이나 그 Event를 소급 생성하지 않는다. `RunRef`를 받기 전에도 이 계약을 사용한다. [Attempt 상태 전이표](attempt-state-machine.md#상태-전이표-및-금지-전이)

**취소.** Manager는 저장된 취소 의도에 따라 원래 대상의 동일 Attempt를 취소한다. Agent는 아직 접수되지 않은 시도의 차단을 `BLOCKED_BEFORE_START`, 접수된 실행의 중단 요청을 `CANCEL_REQUESTED`, 이미 확정된 실행 결과를 `ALREADY_TERMINAL`로 응답한다. `CANCEL_REQUESTED`를 받은 뒤에는 종결 관찰을 계속한다. Job의 취소 여부와 Attempt의 실제 결과는 Manager가 기존 상태 머신에 따라 확정한다. [Job의 취소 경합](job-state-machine.md#취소-완료-재시도-및-시작-승인-경합)

## 전송 불확실성과 복구 판정

[ADR 0006](../adr/0006-attempt-dispatch-and-recovery.md#결정)은 실행 의도와 **전송 가능 기록**을 구분한다. Manager는 실제 전송 전에 해당 바인딩의 전송 가능 기록을 영속적으로 확정한다. 이 기록은 실제 요청이 전송됐다는 증거가 아니다. 해당 기록이 없고 이전 송신 권한과 지연 요청도 없다고 확인한 경우에만 확실한 최초 미전송으로 판단한다. 이 저장의 결과가 불확실하면 권위 있는 영속 상태를 대조할 때까지 그 결과에 의존하는 시작을 보류한다. [불확실한 커밋 처리](domain-invariants.md#잘못된-상태-및-불확실한-커밋-처리)

State Store는 과거 전송 승인 커밋의 증표와 현재 권위 있는 Job 상태를 구분한다. Manager는 실제 발송 자격을 최신 바인딩과 취소 의도에 따라 판단한다. 현재 쓰기를 확정할 수 없으면 새 상태에 의존하는 발송을 보류한다. 진행 중인 원격 작업의 종료·취소·복구 판단은 기존 실행 계약을 따른다. [커밋 토큰과 대조](state-store.md#커밋-토큰과-대조)

전송 가능 기록을 확정할 때 Manager는 최신 Attempt ID·Generation·대상 바인딩·취소 의도와 전송 Guard를 원자적으로 검증한다. 취소 의도가 먼저 저장됐다면 새로운 전송 승인이나 시작 재전송을 허용하지 않는다. 대상 재선정이 먼저 확정됐다면 이전 바인딩의 전송 승인을 거절한다. 이미 있던 전송 가능 기록을 이후 재전송의 승인으로 재사용하지 않는다.

| 확인한 근거 | Manager의 처리 |
| --- | --- |
| 확실한 최초 미전송 | ID·Generation을 유지한다. 취소 의도가 있으면 미실행 취소를 확정할 수 있다. 그 외에는 재선정 조건을 확인할 수 있다. |
| 시작 응답 유실이나 전송 여부 불확실, 원래 대상에 접수·종결 기록이 있음 | 같은 Attempt에 반영한다. 확인 가능한 종결 결과를 우선하며, 참조 유실은 새로운 Attempt 생성의 근거가 되지 않는다. |
| 원래 대상에 단순 기록 부재, 기존 접수 확정 없음 | 상태를 유지한다. 원래 인스턴스의 기록 무결성과 중복 방지 계약이 유효하고 취소 의도가 없을 때만 같은 인스턴스·ID·입력으로 안전하게 재전송할 수 있다. 취소 중에는 조회·취소로 대조한다. |
| 접수가 이미 확인됐으나 원래 대상에서 기록 부재 | 증거 상충을 진단한다. 일시적 조회 오류, 원래 대상의 기록 손상과 실제 기록 유실을 대조한다. 단순 부재로 재전송하거나 `LOST`를 확정하지 않는다. |
| 전달 또는 전달 시도가 확인됐고 원래 인스턴스의 교체·퇴역이나 기존 기록 유실을 확인 | ADR 0006의 확인된 전달·시도 복구 경로를 적용한다. 해당 Attempt의 유실과 지연 요청의 신규 접수 차단을 확인한 뒤 `LOST`를 판정한다. 신뢰할 수 있는 종결 결과가 있으면 우선 반영한다. |
| 실제 전송 여부 불확실, 전송 가능 기록은 확정, 원래 대상 퇴역과 기록 복구 불가 확인 | 원래 대상의 지연 요청 신규 접수가 차단되고 신뢰할 수 있는 종결 결과를 확보할 수 없으면 ADR 0006에 따라 `LOST`를 판정할 수 있다. 실제 미전송이었어도 한 시도가 소진될 수 있다. |
| 통신 오류, 단순 부재, 새로운 인스턴스 ID, 시간 경과만 확인 | 대조를 계속하고 상태를 유지한다. 권위 있는 퇴역 증거나 유실 근거가 없으면 자동 `LOST`를 보류한다. |

권위 있는 퇴역 및 복구 불가 증거를 제공하는 기능이 구현되지 않은 환경에서는 자동 `LOST` 판정을 허용하지 않는다. 기존에 확인한 신뢰할 수 있는 종결 결과를 우선 반영하며, 이미 확정된 결과는 늦은 보고로 변경하지 않는다. `LOST`는 기존 실행을 더 이상 추적할 수 없다는 Manager 판정이다. 원래 Agent의 접수나 외부 Executor의 물리적 종료를 입증하지 않는다. 이후 Job 취소 또는 업무상 재시도는 기존 Job 정책을 적용한다. [Job의 결과 매핑](job-state-machine.md#attempt-결과와-job-판정-규칙)

### Agent 퇴역과 기록 복구 불가

초기 MVP의 교체 절차는 구 Agent의 종료를 확인한 뒤 같은 Endpoint에서 신규 Agent를 시작하는 순서다. Rolling Deployment와 다중 Agent 로드밸런싱은 이 범위에서 제외한다. 퇴역을 인정하려면 신뢰된 운영 제어 주체 또는 권한을 부여받은 관리자가 다음 두 사실을 검증하고, 원래 인스턴스와 확인 근거를 제공해야 한다.

1. **대상이 일치한다.** 영속 의도의 원래 `AgentInstanceID`가 제어 주체가 관리한 구 프로세스와 연결된다. 재사용될 수 있는 PID나 주소만으로 그 프로세스를 식별하지 않는다.
2. **구 프로세스 종료가 확인된다.** 종료 요청 발송 단계와 구분한다. 구 프로세스가 이전 연결이나 이미 도착한 요청으로 새 접수를 할 수 없고, 같은 인스턴스 ID를 사용해 다시 기동되지 않는다. 신규 Agent는 새 ID를 사용하며 이전 ID를 대상으로 한 요청을 거절한다.

기록 복구 불가는 퇴역과 별도로 확인한다. 증거 제공 주체는 구 인스턴스의 기록과 권위 있는 보존 경로에서 해당 Attempt의 기록을 복구할 수 있는지 확인한다. Manager는 이 근거를 현재 Attempt와 원래 바인딩 및 자신이 확보한 관찰과 대조한다. 신뢰할 수 있는 종결 결과가 있으면 우선 반영한다.

새 Agent의 상태 응답과 `INSTANCE_MISMATCH`는 실제 응답자를 알려준다. 퇴역 증거는 원래 프로세스의 종료 확인을 포함한다. 원래 인스턴스가 살아 있지만 기록의 무결성이 깨졌다면 빈 기록으로 다시 초기화해 신규 접수를 받아서는 안 된다. 퇴역 및 기록 복구 불가 증거의 제공·확인 수단과 예외 복구 절차는 운영 설계에서 결정한다.

### 동일 Attempt의 대상 재선정

취소 의도가 없고 현재 바인딩에 전송 가능 기록이 없으며, 이전 송신 권한과 지연 전달 가능성이 없다고 확인한 경우로 한정한다. 새 ID·Generation이나 실행 입력을 만들지 않는다. 이전 대상·의도·근거를 보존한 채 새 대상을 확정한다. 사용자 취소로 차단됐다면 실행 대상 재선정이나 업무상 재시도를 허용하지 않는다.

대상 재선정과 이전 대상에 대한 전송 가능 기록 확정은 같은 영속 변경 경계에서 최신 바인딩을 검증한다. 재선정이 먼저 저장되면 오래된 대상의 발송 승인은 실패한다. 전송 가능 기록이 먼저 저장되면 해당 Attempt의 대상은 유지한다. 어느 쪽이 저장됐는지 불확실하면 영속 상태 대조 전 관련 시작 요청을 보류한다. 실제 외부 호출 직전에 종료했어도 확정된 전송 가능 기록을 지워 미전송으로 해석하지 않는다. [도메인 불변 조건의 변경 경계](domain-invariants.md#원자적-변경과-event-일관성)

## 지연 시작 차단과 Tombstone

Agent는 시작 접수와 취소에 따른 차단 기록 생성의 순서를 하나의 원자적인 결정으로 정한다. 실행 기록이 없고 대상과 시도 식별이 유효하면 차단 기록인 **Tombstone**을 남긴다. 입력이 아직 없는 Tombstone은 인스턴스 내 `AttemptID`를 키로 하고 `JobID`·`Generation`에 연결한다. 같은 ID의 다른 입력·소속·세대도 이 차단을 우회해 새 실행을 만들 수 없다. 동일 취소를 다시 받으면 이미 확정된 차단이나 기존 실행 결과를 반환한다.

사용자 취소의 차단은 취소 요청으로 생긴 사실이다. 실행 전 영구 거절의 차단은 해당 시도가 수락된 적이 없고 이후에도 시작할 수 없음을 근거와 함께 보존한 사실이다. 어떤 차단이든 이미 접수된 실행을 미접수로 바꾸지 않는다. Agent는 차단 사유를 반환하고 Manager가 저장된 취소 의도, 원래 바인딩과 실제 관찰을 대조해 종결을 결정한다.

시작이 먼저 접수되면 취소 요청은 실행 중단을 요청하거나 이미 확정된 종결 결과를 돌려준다. 빈 조회 뒤 늦은 시작이 도착할 수 있으므로 빈 조회와 취소 접수 응답을 합쳐 미실행으로 확정하지 않는다. 전송 승인과 네트워크 호출 사이에는 경합이 남는다. 취소 의도 저장 전에 승인돼 전달될 수 있는 요청은 원래 대상에서 조회·취소하며, Agent의 원자적 접수와 Tombstone으로 처리한다. 저장 이후 새 접수를 일으킬 수 있는 시작 재전송을 금지한다. 외부 실행의 실제 중단 여부는 종결 관찰이나 후속 실행기 계약으로 확인한다. [Attempt의 취소와 영구 거절](attempt-state-machine.md#취소와-실행-전-영구-거절)

## 기록 보존과 용량

Agent 인스턴스가 살아 있는 동안 접수 기록, 종결 결과와 Tombstone을 보존한다. 단순 TTL 만료나 용량 확보를 위한 임의 삭제를 허용하지 않는다. 신규 실행을 접수할 때 해당 실행의 접수 기록과 크기가 제한된 종결 결과를 보존할 수 있는 용량을 함께 고려한다. 이를 보존할 수 없으면 신규 접수를 제한한다. 기존 실행 조회, 동일 요청의 기존 응답, 접수된 실행의 취소와 종결은 신규 접수 제한과 분리한다. 새 차단 기록을 남길 수 없는 경우에는 차단 확정을 응답하지 않으며, Manager는 관련 판정 근거를 확보할 때까지 취소 완료를 보류한다.

새 Agent는 이전 인스턴스 ID로 온 명령을 접수하지 않는다. 이 검사는 새 인스턴스의 접수만 막는다. 구 인스턴스의 접수 여부는 퇴역 근거로, 외부 Executor의 종료와 부수 효과는 실행기 계약으로 판단한다. 계약의 중복 방지 범위는 같은 인스턴스와 Attempt의 접수이며 외부 실행의 물리적인 Exactly-once를 보장하지 않는다. 구체적인 용량 예약·상한, 종결 결과의 크기 제한, 메모리 관리와 인스턴스 교체 구현은 후속 Agent 및 운영 설계에 둔다. [도메인 모델의 복구 판단](domain-model.md#복구-판단의-경계)

## 상태 조회

[ADR 0008](../adr/0008-status-http-authentication.md)에 따라 두 상태 경로는 정상 기동 시 항상 등록한다. [인증 방식·기동 옵션](../../README.md#상태-조회)은 프로세스별로 선택한다. 이 계약은 Job이나 Attempt의 명령 권한, 실행 근거, 로컬 관리 승인에 적용하지 않는다.

두 서비스의 `GET /healthz`는 인증이나 하위 호출 없이 프로세스가 응답할 수 있으면 `200 {"status":"ok"}`를 반환한다. Executor 준비 상태나 슬롯 가용성을 검사하지 않는다.

### 요청과 인증

호출자가 Manager에 요청하면 Manager가 고정된 Agent 한 대에 새 요청을 만든다. 본문은 필요 없다. 기본 `none` 요청은 아래와 같다.

```http
GET /v1/workers HTTP/1.1
Host: 127.0.0.1:8080
```

```http
GET /v1/status HTTP/1.1
Host: 127.0.0.1:8091
Accept: application/json
Cache-Control: no-cache
```

| 상태 경로 | 수신 검사와 실패 응답 | Manager에서 Agent로 보내는 헤더 |
| --- | --- | --- |
| `none` | 루프백 수신에서 외부 Host는 400 `INVALID_HOST`. Authorization 헤더가 있으면 빈 값·중복도 400 `UNEXPECTED_AUTHORIZATION` | Authorization 생략 |
| `bearer` | `Authorization: Bearer <해당 서비스 토큰>` 한 개. 누락·중복·불일치 시 401 `UNAUTHORIZED`와 `WWW-Authenticate: Bearer` | Agent 전용 Bearer 토큰 |

수신 거절은 하위 호출보다 앞선다. Manager는 호출자의 자격·쿠키를 전달하지 않는다. 상태 경로의 JSON 응답은 `Content-Type: application/json`을 사용한다. 오류 본문은 `{"error":{"code":"UNAUTHORIZED","message":"Authentication required"}}` 형식이다. HEAD에는 GET과 같은 정책을 적용하고 서버가 본문을 생략한다. 다른 메서드는 `ServeMux`가 405로 처리한다.

| HTTP 상태 | code | message |
| --- | --- | --- |
| 400 | `INVALID_HOST` | `Loopback host required` |
| 400 | `UNEXPECTED_AUTHORIZATION` | `Unexpected authorization header` |
| 401 | `UNAUTHORIZED` | `Authentication required` |
| 500 | `INTERNAL_ERROR` | Manager는 `Workers unavailable`, Agent는 `Status unavailable` |

루프백 `none`의 Host 거절이 Authorization 검사보다 앞선다. 서비스 내부 처리 실패와 응답 시작 전의 직렬화 실패에는 해당 경로의 500을 사용한다. 전송이 시작된 뒤 실패하면 본문이 불완전할 수 있다. 수신자는 이 경우 상태를 확인한 것으로 처리할 수 없다. [응답 작성 경계](error-handling.md#http-응답-작성-경계)를 따른다.

두 방식의 상태 GET·HEAD 응답은 `Cache-Control: no-store`를 사용한다. Manager는 요청마다 한 번 조회하며 백그라운드 조회, 캐시, 애플리케이션 재시도, 리다이렉트 추적 및 환경 프록시를 사용하지 않는다. 상위 요청 취소를 전달하고 기본 2초 기한을 적용한다. TCP 연결과 TLS 협상에도 각각 같은 상한을 둔다. 클라이언트와 전송 객체는 공유하되, 유휴 연결로 유입된 비정상 데이터가 표준 로그에 노출되지 않도록 조회마다 HTTP/1.1 연결을 닫는다.

평문 Bearer 통신은 루프백 개발·테스트에 한정한다. 비루프백 무인증은 격리 환경에서 `none`을 명시하고 방향별 기동 경고를 확인한다. [주소·Host 검증](http-authentication.md#네트워크-노출-정책)을 따른다. 서비스 간 운영 통신에는 HTTPS를 적용하고 배포별 TLS 구성은 추후 확정한다.

### Agent 응답

실행기가 연결되지 않은 현재 Agent의 HTTP 200 응답 예시다.

```json
{
  "agent_instance_id": "agent-0123456789abcdef0123456789abcdef",
  "executor_ready": false,
  "slots_total": 1,
  "slots_available": 1,
  "accepting": false,
  "reason": "NOT_READY"
}
```

Agent는 시작할 때 암호학적 난수 128비트를 소문자 16진수로 인코딩하고 `agent-`를 붙인다. 이 ID는 한 인스턴스에서 유지되며 재기동하면 새로 발급한다. Manager는 이를 영문자·숫자·점·밑줄·하이픈으로 구성된 비어 있지 않은 식별자로 취급한다. 장기적인 논리 Worker ID는 별도 개념이다.

| executor_ready | slots_total | slots_available | accepting | reason |
| --- | --- | --- | --- | --- |
| false | 1 | 0 또는 1 | false | `NOT_READY` |
| true | 1 | 0 | false | `BUSY` |
| true | 1 | 1 | true | `READY` |

실행기 미준비가 슬롯 부족보다 우선한다. 상태는 조회 시점의 관찰이다. 조회로 슬롯을 확보하거나 Attempt를 시작할 수 없다.

Manager는 HTTP 200, 단일 `Content-Type: application/json`과 UTF-8 본문을 요구한다. charset을 명시하면 UTF-8이어야 한다. 최대 16 KiB를 허용하고 초과 판별을 위해 한 바이트만 더 읽는다. 최상위 JSON 객체 한 개를 허용하며 여섯 필드의 정확한 이름·자료형과 위 조합을 검사한다. 누락, null, 대소문자 변형, 중첩 객체를 포함한 중복 키, 알 수 없는 사유, 잘못된 UTF-8, 뒤따르는 다른 값은 거절한다. 명시적 false와 0은 유효한 값이다. 새로운 필드는 무시하고 검증한 여섯 필드만 클라이언트에 전달한다.

### Manager 응답

**HTTP 200은 Workers 조회 요청을 처리했다는 의미다.** 현재 `workers`는 원소 한 개다. 아래는 상태를 확인한 경우와 응답 헤더를 받은 뒤 본문 기한이 만료된 경우다.

```json
{"workers":[{"reachable":true,"status":{"agent_instance_id":"agent-0123456789abcdef0123456789abcdef","executor_ready":false,"slots_total":1,"slots_available":1,"accepting":false,"reason":"NOT_READY"}}]}
```

```json
{"workers":[{"reachable":true,"status":null,"error_code":"AGENT_TIMEOUT"}]}
```

`reachable`은 지정한 Agent에서 최종 HTTP 응답 헤더를 수신했는지 나타낸다. 검증 성공 시 `error_code`를 생략한다. 아래 오류에서는 모두 `status: null`을 사용하고 이전 상태나 슬롯 값을 채우지 않는다.

| 관찰 결과 | reachable | error_code |
| --- | --- | --- |
| 연결·TLS 등 응답 헤더 수신 전 실패 | false | `AGENT_UNREACHABLE` |
| 헤더 수신 전 기한 만료 | false | `AGENT_TIMEOUT` |
| 헤더 수신 후 본문 기한 만료 | true | `AGENT_TIMEOUT` |
| Agent가 401 또는 403 반환 | true | `AGENT_AUTH_FAILED` |
| 그 외 200 이외의 응답, 리다이렉트 포함 | true | `AGENT_HTTP_ERROR` |
| 응답 형식·필드 오류 또는 본문 읽기 실패 | true | `AGENT_INVALID_RESPONSE` |
| 본문 16 KiB 초과 | true | `AGENT_RESPONSE_TOO_LARGE` |

Manager가 `none`이고 Agent가 `bearer`이면 Agent의 401은 `AGENT_AUTH_FAILED`다. 반대 조합의 400은 `AGENT_HTTP_ERROR`다. 모두 Manager는 HTTP 200과 `reachable=true`, `status=null`을 반환하며 다른 방식으로 재시도하지 않는다.

Agent의 500도 Manager가 관찰한 `AGENT_HTTP_ERROR`다. Manager 내부에서 위 표의 코드와 `reachable` 조합을 확정할 수 없으면 Manager 자체의 500 `INTERNAL_ERROR`로 처리한다. 검증되지 않은 코드나 내부 오류 문구는 전달하지 않는다.

Manager는 하위 호출 실패 시 검증된 오류 코드와 헤더 수신 여부를 한 번 기록한다. [호출자 취소와 별개 실패](error-handling.md#취소와-로그)를 구분한다. 인증정보와 응답 원문을 로그에 남기지 않는다. 이 경로는 State Store를 열거나 상태를 변경하지 않는다. 통신 실패만으로 실행 실패나 유실을 판정하지 않는다.

## HTTP API와 메시지 구조

| 경로 | 최소 요청 정보 | HTTP와 정형 `outcome` |
| --- | --- | --- |
| `GET /healthz` | 없음 | `200` 생존 확인 |
| `GET /v1/status` | 선택한 상태 조회 정책 | `200` 실제 인스턴스 ID, 실행기 준비, 슬롯 정보, 신규 접수 가능 여부·사유 |
| `POST /v1/attempts` | 기대 인스턴스 ID, Job ID, Attempt ID, Generation, 고정 실행 입력 | `201 ACCEPTED`, `200 ALREADY_ACCEPTED`, `409 ATTEMPT_CONFLICT`, `409 INSTANCE_MISMATCH`, `409 BLOCKED_BEFORE_START`, `503` 일시 미접수, `422 REJECTED` |
| `GET /v1/attempts/{attempt_id}` | 기대 인스턴스 ID, Job ID, Generation | `200 OBSERVED`, `200 BLOCKED_BEFORE_START`, `404 NOT_FOUND`, `409` 인스턴스·식별 충돌 |
| `POST /v1/attempts/{attempt_id}/cancel` | 기대 인스턴스 ID, Job ID, Generation | `202 CANCEL_REQUESTED`, `200 BLOCKED_BEFORE_START` 또는 `ALREADY_TERMINAL`, `409` 인스턴스·식별 충돌, `503` 차단 기록을 확정할 수 없음 |

기대 대상은 `X-Expected-Agent-Instance-ID`로 전달하는 안이다. 시작 명령은 시도 식별자와 `execution`을 본문에 싣는다. 조회는 경로의 Attempt ID와 쿼리의 `job_id`, `generation`을 사용하고 취소는 경로의 Attempt ID와 본문의 `job_id`, `generation`을 사용한다. 정형 Attempt 응답은 실제 `agent_instance_id`, `job_id`, `attempt_id`, `generation`, `outcome`을 담는다. 인스턴스 불일치의 기대 값과 실제 값을 구분한다. 아래는 시작 입력의 예시다.

```json
{
  "job_id": "job-1",
  "attempt_id": "attempt-1",
  "generation": 1,
  "execution": {
    "module": "ai.text.generate",
    "module_version": "v1",
    "backend": "llama",
    "params": { "prompt": "hello", "max_tokens": 16 },
    "timeout_seconds": 30
  }
}
```

접수·진행 응답은 접수 사실과 현재 관찰을 전달할 수 있다. 종결 관찰은 `state`와 모듈 결과 또는 안정된 사유 코드·의미 있는 세부 값을 전달한다. 확인된 시각과 `run_ref`는 선택적이다. 시작 요청에 대한 `BLOCKED_BEFORE_START`는 사용자 취소와 영구 거절 모두 `409`이며, 정형 차단 사유로 둘을 구분한다. `REJECTED`는 개별 요청 거절을 나타내며 `422`로 반환한다. 기존 차단 기록을 정상 반환하는 조회와 취소는 `200 BLOCKED_BEFORE_START`다. 요청 ID 등 운영 추적 정보는 접수 증거로 사용하지 않는다. [README의 HTTP 인터페이스](../../README.md#http-인터페이스)

## 오류와 버전 호환성

HTTP 상태 코드와 정형 응답을 함께 검사한다. 유효한 Agent 응답의 `BUSY`, `NOT_READY`, `NOT_FOUND`는 응답이 다루는 요청 또는 조회 시점에만 적용한다. 프록시의 일반 `404`·`503`, 응답 유실, 잘리거나 해석할 수 없는 본문, 인증·버전 오류, 식별자가 다른 `2xx`는 실행 판정에 사용하지 않는다. 정상적인 조회로 확인한 `FAILED`, `TIMED_OUT`, `CANCELLED`는 `200` 본문의 실행 결과다. `LOST`는 Manager의 복구 판정이다.

Manager–Agent 호출 기한 만료는 통신 결과다. Agent–Executor 호출 기한 때문에 Agent가 실행 실패를 확정하면 `FAILED`의 사유로 다룰 수 있다. `TIMED_OUT`은 Agent가 슬롯을 확보하고 접수한 뒤 적용한 해당 Attempt의 기한 만료에 따른 종결에만 사용한다. [Attempt의 세 가지 제한 시간](attempt-state-machine.md#세-가지-제한-시간)

Agent API의 Bearer 토큰은 Manager API 토큰과 분리한다. Manager는 신뢰할 수 있는 경로에서 Agent의 응답과 식별자를 검증하며 캐시된 조회를 최신 복구 증거로 사용하지 않는다. `/v1` 통신 계약과 모듈 버전은 독립적으로 검증한다. 호환되지 않는 버전이나 알 수 없는 `outcome`으로 영속 상태를 바꾸지 않는다. 지원 필드와 버전 배포 호환 규칙은 후속 API 명세에서 정한다. [README의 인증 방향](../../README.md#http-인터페이스) · [ADR 0003](../adr/0003-input-validation.md)

## 정상·장애·경합 검증 사례

| 상황 | 확인할 결과 |
| --- | --- |
| 슬롯 또는 준비 상태가 조회 직후 바뀜, 동일 시작 동시 재전송 | 접수 경계에서 실제 가용성을 검사하고 동일 ID의 슬롯·실행 제한 시간을 한 번만 할당한다. |
| 처음 얻은 관찰이 종결임, 응답 비교 표현이 다름 | 중간 `RUNNING`과 Event를 만들지 않고 종결을 반영한다. 표현만 다른 동일 보고는 무변경, 실제 결과나 사유가 다르면 상충으로 진단한다. |
| Agent 접수 후 응답 유실, Manager가 참조 저장 전에 재시작 | 원래 대상의 ID·Generation으로 조회해 해당 실행을 찾는다. 신규 슬롯 할당과 Generation 생성 없음 |
| 의도 저장 직후 종료, 전송 가능 기록 직후 호출 전 종료 | 전자는 미전송 조건을 확인한다. 후자는 전송 불확실을 보존하고 퇴역·지연 접수 차단·복구 불가가 확인될 때 `LOST`를 판정한다. 증거를 제공하는 기능이 없으면 자동 판정을 보류한다. |
| 취소·대상 재선정과 이전 대상의 전송 가능 기록 확정 경합 | 취소 또는 재선정이 먼저면 이전 대상의 전송 승인을 거절한다. 전송 승인이 먼저였으면 원래 대상의 조회·취소·차단 계약을 적용한다. 이전 바인딩의 늦은 응답이나 퇴역 증거를 새 바인딩에 적용하지 않는다. |
| 같은 Endpoint에서 새 ID만 관찰, 구 인스턴스 종료 및 기록 복구 불가 확인 | 첫 경우는 보류한다. 두 번째 경우는 실제 전송·전송 불확실의 경로를 구분하고, 회수 가능한 종결 결과가 있으면 우선 반영한다. |
| 취소가 시작보다 먼저 도착, 빈 조회와 취소 사이에 시작 접수 | 첫 경우 Tombstone으로 실행 0회. 두 번째 경우 취소 접수만으로 종결하지 않고 실제 종료를 관찰한다. 다른 입력·세대로 차단을 우회할 수 없다. |
| 개별 요청 거절, 사용자 취소 또는 영구 거절로 차단 확정 | 개별 요청 거절은 `422 REJECTED`이고 종결 근거가 아니다. 시작이 차단됐으면 사유와 관계없이 `409 BLOCKED_BEFORE_START`를 반환한다. 조회와 취소는 기존 차단을 `200 BLOCKED_BEFORE_START`로 반환하며 사유를 보존한다. |
| 기록 용량 소진과 새 취소 차단 | 접수 기록과 제한된 종결 결과를 보존할 수 없으면 신규 시작을 받지 않는다. 기존 실행과 기록은 유지한다. 새 차단을 기록할 수 없을 때 차단 완료를 응답하지 않는다. |
| 잘못된 인스턴스의 성공 응답, 프록시의 `404`, 호출 기한 만료 | 상태·결과·Event를 보존한다. 전달 지연이나 반복 오류가 유실 또는 실행 제한 시간 초과에 해당하지 않는다. |

## 기존 설계와의 일관성

Job·Attempt 상태 집합, 허용 전이의 쌍, Job과 Attempt의 유효한 조합은 기존 상태 머신을 따른다. ADR 0006의 변경점은 `LOST`의 증거 조건이다. Manager의 원자적 변경, 종결 불변성, 취소의 우선순위, 새 업무상 시도의 ID·Generation 생성은 유지한다. ADR 0002~0005의 제한 시간, 입력 검증, 사용자 소유권과 멱등성, 애플리케이션 설정 정책도 유지한다. [Job 상태 머신](job-state-machine.md) · [Attempt 상태 머신](attempt-state-machine.md) · [도메인 불변 조건](domain-invariants.md)

다음 문서에서 ADR 0006에 따른 현재 규범과 검증 기준을 확인할 수 있다.

| 문서 | 관련 규칙 |
| --- | --- |
| [README](../../README.md#실패-처리와-복구) | 요청 전달과 Agent 교체 이후의 복구 판단 |
| [도메인 모델](domain-model.md#복구-판단의-경계) | 실행 의도·전송 가능 기록·접수 증거와 복구 판단의 관계 |
| [Job 상태 머신](job-state-machine.md#중복-관찰과-장애-복구) | 취소·승인·전송 경합과 `LOST` 이후 Job 판정 |
| [Attempt 상태 머신](attempt-state-machine.md#상태-전이표-및-금지-전이) | `LOST` Guard와 복구·대상 재선정 |
| [도메인 불변 조건](domain-invariants.md#inv-01inv-20의-정의) | 전송 근거, 바인딩 검증, 지연 시작 차단 및 기록 보존 |
| [ADR 목록](../adr/README.md) | ADR 0006이 대체한 [ADR 0001](../adr/0001-attempt-recovery.md)의 역사적 결정 |

## 미결정 사항

- 저장소 구현과 장애 복구 수용 검증을 마친 뒤 영속 전송 승인과 실제 발송을 연결한다. [State Store 설계](state-store.md)
- 배포 환경에서 권위 있는 퇴역 증거를 제공·확인하는 구체 절차, 기록 무결성 장애의 운영 복구, Agent 용량 상한·예약·계획 교체를 별도로 설계한다.
- Attempt API의 상세 HTTP 스키마와 필드별 정규화 규칙, 배포 호환성, 요청·응답 크기와 조회 간격의 운영 한도는 후속 구현 명세에서 확정한다.
