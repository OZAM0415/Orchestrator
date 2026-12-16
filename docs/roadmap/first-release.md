# 첫 번째 릴리스 로드맵

첫 릴리스에서는 단일 Manager와 단일 슬롯 Agent로 `ai.text.generate` v1 요청을 비동기로 처리한다. 호출자는 Job ID로 결과와 시도별 이력을 조회하고 작업을 취소할 수 있다. 실패나 재시작 이후에도 Manager는 저장된 상태와 Agent의 관찰 결과를 대조해 작업을 이어간다. 릴리스 버전은 추후 결정한다.

## 진행 현황

| 범위 | 상태 | 근거 |
| --- | --- | --- |
| 서비스 실행 기반 | Manager·Agent HTTP 서버, 생존 확인, 설정, 구조화 로그, 정상 종료 구현 | [01. Application Foundation](https://github.com/OZAM0415/Orchestrator/milestone/1) |
| Core Domain | 모델, 상태 전이, 불변 조건 검증, 변경 후보 생성 및 도메인 회귀 검증 완료 | [02. Core Domain](https://github.com/OZAM0415/Orchestrator/milestone/2) · [검증 결과](../design/domain-verification.md) |
| State Store | 영속화, 원자적 변경, 접수 멱등성, 커밋 대조, 복구, Linux 로컬 관리 구현. 실제 ext4 전원 장애 수용은 미검증 | [PR #55](https://github.com/OZAM0415/Orchestrator/pull/55) · [State Store 계약](../design/state-store.md) |
| R01 | 두 HTTP 진입점에 선택적 인증 상태 조회 구현. 실행기 미연결 시 `NOT_READY` 반환 | [03. Execution Engine](https://github.com/OZAM0415/Orchestrator/milestone/3) · [Issue #56](https://github.com/OZAM0415/Orchestrator/issues/56) |
| R02~R09 | 진행 순서와 목표 범위 승인. 단계별 상세 설계와 구현은 별도 검토 예정 | 각 단계 착수 시 확정된 Issue와 Milestone을 이 표에 연결한다. |

R01~R09는 이 문서의 단계 식별자다. 실제 배포와 원격 발송은 R09에서 저장소 운영 수용을 통과한 뒤 활성화한다.

## 목표 아키텍처

```mermaid
flowchart LR
    P["platform-api"] -->|HTTP / JSON| M["Manager · Workers / Job API · Controller"]
    M -->|Go| D["Core Domain"]
    M -->|Go| S[("State Store")]
    O["storectl"] -->|로컬 관리 소켓| M
    M -->|HTTP / JSON| A["Agent · Status / Attempt API · 단일 슬롯"]
    A --> E["AI Executor"]
    E -->|HTTP / JSON| L["llama-server"]
```

- **platform-api**가 사용자 인증과 Job 소유권을 확인하고 사용자별 멱등성 키를 내부 접수 키로 연결한다. [ADR 0004](../adr/0004-job-ownership.md)
- **Manager**가 요청을 검증하고 상태와 이력을 저장한다. Controller가 실행 의도와 발송 전제를 확인한 뒤 Agent를 호출하고 결과를 대조한다.
- **Core Domain**은 Job·Attempt·Event의 규칙과 검증된 변경 후보를 제공하는 Go 패키지다. **State Store**는 Manager가 단독 소유하며 변경을 원자적으로 확정한다. Agent는 저장소 파일에 접근하지 않는다. 운영자는 소유 프로세스의 로컬 관리 소켓으로 진단·복구·승인을 수행한다.
- **Agent**가 인스턴스별 접수 기록과 실행 슬롯을 관리하고 실행의 시작·중단·종결을 확인한다. **AI Executor**는 공용 SDK와 버전별 모듈 계약을 사용해 독립 빌드하며, llama-server 요청 변환과 결과 해석을 담당한다.

## 개발 단계와 완료 조건

### R01 — Manager와 Agent 상태 조회

두 HTTP 진입점은 루프백 기본 무인증과 서비스별 Bearer 인증으로 읽기 전용 상태 조회를 제공한다. Store를 열거나 작업을 발송할 필요가 없다. [통신 계약](../design/communication-contract.md)

[ADR 0008](../adr/0008-status-http-authentication.md)과 [선택적 HTTP 인증 설계](../design/http-authentication.md)에 따라 무설정 조회, 명시적 무인증의 비루프백 노출 조건, Host 검사, Bearer 자격 공급과 인증 불일치를 검증한다. 이 무인증 정책은 R02 이후의 Store 운영 승인, Job·Attempt 접근 정책 및 R09 수용 조건에는 적용하지 않는다.

**완료 조건**은 실제 Manager의 `GET /v1/workers`에서 실제 Agent의 `GET /v1/status`까지 자동 호출해 인증 분리, 인스턴스 식별, 실행기 미준비, 슬롯 사용 중, 통신 장애를 구분하는 것이다. 실행기가 연결되지 않은 Agent의 생존 확인은 성공하고 상태 조회는 `NOT_READY`를 반환해야 한다.

### R02 — Manager의 State Store 수명 주기

R01의 서비스 구성과 기존 Store를 바탕으로 Manager의 소유권, 열기·종료, 로컬 관리 IPC, 운영 승인과 정상 종료를 연계한다. 명시적인 초기화 경로로 `storectl init` 추가를 우선 검토한다. 기존 Store 열기 실패 시 자동 초기화를 금지한다.

**완료 조건**은 격리된 Linux 환경에서 임시 Store의 중복 소유 거절, 승인 전 접근 차단, 승인 후 정상 사용, 장애 시 접근 차단, 종료 후 잠금 해제 및 재기동·복구 후 재승인을 확인하는 것이다. Manager가 소유한 경로에 `storectl serve`를 함께 실행하지 않는다.

### R03 — Job 접수와 조회

R02에서 검증한 Store를 이용해 Job 접수, 상태·결과·Attempt·Event 조회와 기본 커밋 대조를 구현한다. 독립 빌드할 실행기와 공유할 SDK 경계, `ai.text.generate` v1의 입력·결과 규칙, 기본값 적용 전 정규화를 확정한다. [ADR 0003](../adr/0003-input-validation.md)

**완료 조건**은 유효한 요청에서 `QUEUED` Job과 Generation 1의 `CREATED` Attempt 및 생성 이력을 함께 저장하고 조회하는 것이다. 같은 내부 키와 같은 요청은 기존 Job을 반환하고 입력 충돌은 HTTP 409를 반환해야 한다. 저장이 불확실하면 확정 응답을 보류한다. 이 단계의 접수는 실행을 시작하지 않는다.

### R04 — Attempt 전달과 Agent 실행 관리

R01의 통신과 R03의 접수·모듈 계약을 이용한다. Controller가 실행 의도·대상·전송 가능 기록을 영속 확정하고 최신 발송 조건을 확인한 뒤 저장소 잠금 밖에서 Agent를 호출한다. Agent는 실행 기록과 차단 여부, 보존 용량, 슬롯 확보 및 접수를 한 번에 판단한다. 최초 접수 시 실행 Context와 타이머를 만들고 Executor를 호출한다.

**완료 조건**은 격리된 HTTP 통합 테스트에서 Fake Executor로 Job 접수부터 성공·실패 결과와 Event 조회까지 확인하는 것이다. Agent는 인스턴스가 살아 있는 동안 접수·종결 기록을 보존한다. 시작 응답 유실과 중복 요청에서도 같은 실행을 대조하며, 슬롯 부족이나 실행기 미준비만으로 새 Attempt를 만들지 않는다.

### R05 — 취소·시간 초과·재시도

R04의 실행 관리에 대기·실행 중 취소, 지연 시작 차단 기록(Tombstone), 제한 시간 판정, 버전별 재시도 분류와 예약 실행을 연결한다. Agent는 시작 접수와 차단 기록의 순서를 원자적으로 정한다. [ADR 0002](../adr/0002-attempt-timeout.md) · [도메인 불변 조건](../design/domain-invariants.md)

**완료 조건**은 취소와 종결이 경합할 때 확정 순서를 따르고 Attempt의 실제 결과를 유지하는 것이다. 슬롯 대기와 재시도 대기는 실행 시간에서 제외한다. 재시도 자격과 예약 시각을 충족해야 새 Attempt ID와 다음 Generation을 발급한다.

### R06 — 장애 복구와 상태 대조

R03~R05의 확정 기록을 이용해 Manager 재시작, Agent 교체, 응답 유실, 지연 요청과 이전 세대의 보고를 대조한다. 커밋 증표는 과거 반영 여부를 확인하는 데 사용하고 발송 전에는 최신 상태를 다시 검사한다. [ADR 0006](../adr/0006-attempt-dispatch-and-recovery.md)

**완료 조건**은 신뢰할 수 있는 실제 종결 결과를 우선하고 두 `LOST` 경로에 필요한 원래 대상의 근거와 지연 접수 차단을 검증하는 것이다. 통신 오류, 기록 부재, 새 인스턴스 ID만으로는 자동 판정을 보류한다. 이전 세대의 응답으로 현재 실행이 바뀌지 않아야 한다.

### R07 — AI Executor와 llama-server 연동

R03의 모듈 계약과 R04~R06의 실행·복구 정책에 맞춰 실제 어댑터를 구현한다. 실행기 준비 상태, 비스트리밍 `POST /v1/chat/completions`의 요청·응답 변환, 오류와 취소 처리를 연결한다.

**완료 조건**은 Fake Llama HTTP Server를 상대로 실제 어댑터가 생성 결과, 정상 종료, 출력 제한 및 오류를 구분하는 것이다. HTTP 취소 이후 외부 연산의 종료를 확인할 수 있는 범위를 명시한다. 실제 GPU 검증은 R09에서 수행한다.

### R08 — 기능 개발 마감

R01~R07을 함께 검증한다. **기능 개발 완료**는 전체 회귀·경합 및 격리된 자동 연동 검증을 통과하고, 독립 빌드와 배포 호환성, 보안·로그·오류 처리를 검토한 상태다. API·설정·운영 절차와 미검증 항목을 정리해 R09에 전달한다.

### R09 — 운영 수용과 릴리스 판단

R08 결과를 바탕으로 다음 순서로 진행한다.

1. Store와 IPC의 수동 상세 테스트, 잠금·복구 검증을 진행한다. 별도 승인된 격리 볼륨에서 [ext4 전원 장애 수용 절차](../design/state-store.md#격리된-ext4-운영-수용-절차)를 수행한다. 운영 VM, 시스템 디스크, NAS 및 다른 서비스의 볼륨은 시험 대상에서 제외한다.
2. 대상 구성의 내구성 수용을 통과한 뒤 실제 Manager 진입점의 Store 소유와 운영 승인 절차를 연결한다. Docker에서 Manager·Agent를 실행하고 서비스 간 인증과 TLS 구성을 검증한 뒤 원격 발송을 활성화한다. [ADR 0007](../adr/0007-state-store-durability.md)
3. 실제 llama-server와 GPU로 작업 등록, 결과·이력 조회, 취소, 재시도, Manager 재시작, Agent 교체 및 전체 장애 복구를 검증한다. 배포·롤백 절차를 확인한다.

**릴리스 판단**은 저장소 운영 수용 결과와 실제 서비스 통합 결과, 배포·롤백 검증 및 남은 위험을 함께 검토해 내린다. 내구성 기준을 충족하지 못하면 실제 서비스 연결과 출시를 보류한다.

## 개발과 검증 방식

각 단계는 해당 기능에 필요한 Manager와 Agent 코드를 함께 개발한다. 기존 코드·계약 분석과 상세 설계 검토를 거쳐 Issue에 범위와 완료 기준을 기록한다. 승인 후 작업 브랜치에서 구현·검증하고, 독립 리뷰와 개발자 검토를 거쳐 커밋 및 PR을 진행한다.

- R01~R08은 실제 서비스용 라우터·클라이언트·애플리케이션 로직을 조립해 단위·패키지·로컬 HTTP 연동 테스트를 수행한다. 정상 경로와 오류, 취소, 동시 접근을 검증하고 기존 회귀 테스트와 Race Detector를 유지한다.
- Store가 필요한 자동 테스트는 임시 저장소를 사용하고 승인 경로는 Linux에서 검증한다. Fake Executor로 실행 순서와 상태 전이를, Fake Llama HTTP Server로 실제 어댑터의 HTTP 계약을 검증한다.
- 소프트웨어 장애 주입과 자식 프로세스 강제 종료는 각각 독립된 검증 결과로 기록한다. 실제 장치의 전원 장애 내구성은 R09에서 별도로 판정한다.

## 첫 릴리스 이후 검토

다중 Agent 스케줄링과 다중 슬롯, Manager 고가용성, MariaDB·Redis Streams, Kubernetes Job·Spark·Python 실행 환경, Web UI, 스트리밍 및 고급 스케줄링은 이후 확장 후보로 둔다.
