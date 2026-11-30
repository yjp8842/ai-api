# AI-API (AI-MCMP 개방형 API Facade)

BESP가 맡은 AI-API 저장소다. 컨소시엄 각 기관의 API를 표준 규격 하나로 묶어 내보내는 개방형 API Facade다(설계서 TM-AI-MCMP-02 4장). 이번 범위는 Facade와 기관별 어댑터까지이고, API Gateway(APISIX)와 인증·인가(Keycloak)는 다음 단계다.

```
포털 BFF(AI-Web) · CLI · MCP · 외부 시스템 ─▶ AI-API :8081 ─▶ CB-Tumblebug :1323 (infra, ETRI)
                                                       └─▶ AI-App :8090 (app, 이노그리드)
```

| 위치 | 내용 |
| --- | --- |
| `cmd/ai-api/` | 시작점 |
| `internal/api/` | Facade 경로(`/v1/infra/*`, `/v1/app/*`), 표준 봉투, 오류 매핑, 비밀값 가리기 |
| `internal/tumblebug/`, `internal/aiapp/` | 기관별 어댑터 (요청 변환, 응답 표준화, 오류 매핑) |
| `internal/mock/`, `internal/fixtures/` | mock 모드: 통합 VM에서 받아 둔 응답과 쓰기 흉내(노드 생성, 배포 진행, 내리기) |
| `api/openapi.yaml` | 경로 명세 |
| `.env.example` | 설정 견본. 기관 계정은 AI-API에만 둔다 |

## 규격 (TM-02 4-2)

- 경로 `/v1/{domain}/{resource}[/{id}[/{action}]]`, 상태 전이는 `/{id}/{action}` POST
- 응답은 모두 `{data, meta{traceId, mode, total?}, error{code, message, details?}}` 봉투. `X-Trace-Id`를 받으면 그대로 쓰고 Tumblebug에도 넘긴다(호출마다 뒤에 번호를 붙임. Tumblebug는 같은 id가 두 번 오면 거절한다)
- 오류: 400 `VALIDATION`, 404 `NOT_FOUND`, 501 `NOT_ENABLED`(쓰기 꺼짐), 기관이 거절하면 그 상태 코드와 메시지 그대로 `UPSTREAM_REJECTED`, 기관 장애 502 `UPSTREAM_ERROR`, 504 `UPSTREAM_TIMEOUT`

| 메서드 · 경로 | 하는 일 |
| --- | --- |
| GET `/v1/status` | 모드, 쓰기 허용 여부, Tumblebug · AI-App 상태 |
| GET `/v1/infra/connections`, `/v1/infra/nodes`, `/v1/infra/infras/{infra}/nodes/{node}`, `/v1/infra/specs/{spec}` | 조회 |
| POST `/v1/infra/infras/{infra}/node-groups/review`, `/node-groups` | 노드 그룹 추가 검토 · 생성 (생성은 VM이 준비될 때까지 응답을 붙잡음). `zone`으로 리전 안의 zone을 고를 수 있음. 실패하면 노드가 Failed로 남고, 노드 조회의 `failure.class`(`ZoneCapacity` · `RegionCapacity` · `AccountQuota` …)로 이유를 앎 |
| POST `/v1/infra/infras/{infra}/nodes/{node}/{suspend\|resume\|reboot\|terminate}` | 노드 제어 |
| DELETE `/v1/infra/infras/{infra}/nodes/{node}` | 노드 기록 삭제 (terminate 뒤 Terminated로 남은 기록). `?force=true`는 생성에 실패한(Failed) 노드의 기록만 terminate 없이 지움. 다른 상태면 409 — 실행 중인 VM의 기록만 지워 VM과 비용이 남는 일을 막음 |
| DELETE `/v1/infra/infras/{infra}/node-groups/{group}/security-group` | 노드 그룹의 보안 그룹(`{infra}-{group}`) 삭제. 노드가 지워져도 남는 것이라 따로 지움. 그 그룹에 노드가 남아 있으면 409 |
| GET `/v1/app/runtimes`, `/v1/app/models?q=&runtimeId=&…`, `/v1/app/models/{id}`, `/v1/app/apps` | 카탈로그. `q`는 걸러진 카탈로그 전체에서 이름 검색 |
| GET `/v1/app/deployments`, `/{id}`, `/{id}/progress`, `/{id}/logs` | 배포 조회. 기록에 env · compose 원문은 없음, 로그의 키 · 비밀번호는 가림 |
| POST `/v1/app/deployments`, `/{id}/redeploy`, DELETE `/{id}` | 배포, 같은 요청 다시 보내기(env 일부만 바꾸고 나머지는 AI-API 안에 둠), 내리기 |
| GET `/v1/app/endpoints`, POST `/v1/app/endpoints/api-key` | 주소(키는 끝 4자리), 키 원문(no-store, 로그에는 본 사실만) |

## 실행

```bash
cp .env.example .env && chmod 600 .env   # 처음 한 번
make run                                 # mock 모드, :8081
make test
```

| 환경변수 | 기본값 | 뜻 |
| --- | --- | --- |
| `AIAPI_MODE` | `mock` | `mock`: 받아 둔 응답, 쓰기는 흉내 · `live`: 실제 기관 API, 조회만(쓰기는 501) · `live-write`: 실제 기관 API, 쓰기까지 (실제 VM 생성 · 배포, CSP 비용) |
| `AIAPI_ADDR` | `:8081` | 듣는 주소 |
| `NS_ID` | `gpu-vm` | 요청에 `?ns=`가 없을 때의 Tumblebug 네임스페이스 |
| `TB_URL`, `TB_API_USERNAME`, `TB_API_PASSWORD` | `http://localhost:1323/tumblebug` | Tumblebug Basic 인증 (live 필수) |
| `AIAPP_URL`, `AIAPP_AUTH_TOKEN` | `http://localhost:8090/aiapp` | AI-App (토큰은 있으면 붙임) |
| `AIAPI_MOCK_SPEED` | `1` | mock 대기 배율 |
| `AIAPI_MOCK_SOLD_OUT` | 없음 | mock에서 재고 부족을 흉내 냄. 쉼표로 `specId@zone`(그 zone만) 또는 `specId`(리전 전체). 예: `aws+us-east-1+g6.2xlarge@us-east-1a` |
| `AIAPI_UPSTREAM_TIMEOUT_SECONDS` | `30` | 기관 API 타임아웃 (노드 그룹 생성은 30분) |

통합 VM에 붙여 실데이터를 보려면 SSH 터널(1323 · 8090)을 열고 `.env`의 `AIAPI_MODE=live`로 바꾼다. 실제 쓰기는 `live-write`이며, 시험 노드가 합의된 뒤에만 쓴다.

## 통합 VM 배포 (docker compose)

`~/ai-api`에서 다른 기관처럼 docker compose로 띄운다. 컨테이너는 `host.docker.internal`로 같은 호스트의 Tumblebug(1323) · AI-App(8090)에 붙는다. AI-Web(`~/ai-web`)보다 먼저 띄운다.

```bash
cd ~ && git clone <ai-api 저장소 주소> ai-api                          # 처음 한 번 (~/ai-api는 비어 있어야 함)
cd ~/ai-api && cp -n .env.example .env && chmod 600 .env && vi .env   # AIAPI_MODE=live, TB 계정
docker compose up -d --build && curl -s localhost:8081/v1/status      # make docker-up
```

고친 것 반영은 `cd ~/ai-api && git pull && docker compose up -d --build`. `.env`만 바꿨으면 `docker compose up -d`로 컨테이너를 다시 만든다(`restart`는 바뀐 `.env`를 읽지 않는다).

AI-API에는 이번 단계에 인증이 없다. 보안 그룹에서 8081을 외부에 열지 않는다(AI-Web 컨테이너는 같은 호스트에서 붙는다).
