# EAC 企业 Agent 业务连接与治理平台｜详细软件设计

**文档编号** EAC-SDD-004　 **文档版次** V2.3　 **产品目标** V1.0　 **状态** 研发与验收基线，基础组件已验证，产品功能待实现

[产品总体技术规划](EAC_01_产品总体技术规划_V2.3.md) · [产品规格书](EAC_03_产品规格书_V2.3.md) · [开源源码核查与选型验证](EAC_04_开源源码核查与选型验证_V2.3.md)

> **V2.3 决议**　[独立产品仓库](https://github.com/jhzhfree/eac) 采用 [工程布局](engineering/02-Repository-Architecture.md)、[编码规范](engineering/03-Coding-Standard.md) 和 [发布门禁](engineering/04-Contribution-Release.md)。[ADR-001](engineering/01-Identity-Selection.md) 确认自托管 Casdoor。当前代码包含 Compose 基础组件和 Go 集成测试，业务模块按下文计划交付。

## 1. 实现边界与代码布局

EAC 核心用 Go 实现。一个代码库生成控制、运行、执行和迁移入口，小规模环境允许同进程加载前三个角色。内置 Agent IAM 在控制面提供命令，在运行面提供验证与状态查询，二者共享相同的领域代码与 PostgreSQL 权威记录。请求不经过旧 Agent IAM 的独立校验服务。

```text
cmd/eac/                  control / runtime / worker / all
cmd/migrate/              版本化 SQL、校验和与迁移锁
internal/
  iam/                    agent, app, instance, credential, enrollment, federation
  platform/               organization, ownership, sharing
  portal/                 catalog-view, subscription, sandbox
  broker/                 auth-profile, connection, rotation, lease
  gateway/                manifest, adapter, reconciliation
  policy/                 grant, binding, delegation, decision
  catalog/                system, operation, capability, release
  invocation/             ledger, approval, job, reconciliation
  connector/              http, mapping, egress, secrets
  audit/                  events, redaction, archive
  transport/              admin, rest, mcp, enrollment, worker
  infra/                  postgresql, redis, oidc/casdoor, kms, otel
  bootstrap/              装配、启动与优雅停机
  kernel/                 稳定 ID、时间、错误类别
contracts/                openapi, jsonschema, events, mcp, test-vectors
web/                      apps/console, apps/mobile, packages
sdk/                      typescript, go, python, java
db/migrations/            PostgreSQL 迁移与校验
deploy/                   compose, helm, offline
tests/                    integration, contract, security, e2e, load, recovery
extensions/               python-worker, rust-worker, camel-adapter（按需）
```

入口只做协议解析和可信上下文构建。应用服务组织事务，领域包声明接口，基础设施层实现接口。运行角色无身份创建和发布权限，Worker 不持有全库凭证。跨模块调用以 Go 接口为主，进程间以有版本的 HTTPS 契约交互。禁止将不可信脚本或二进制插件加载进核心进程。

| 模块 | 核心接口 | 线程与资源 |
|---|---|---|
| Identity | authenticate、resolveSubject、resolveDelegation | 内置校验，JWKS 缓存有界，内省独立连接池与超时 |
| Catalog | listVisible、loadRelease、activateRelease | 快照本地有界缓存，指针/撤权主库或验证后缓存 |
| Policy | decide、dataConstraints、obligations | 默认拒绝，PDP 失败关闭 |
| Invocation | submit、execute、getStatus、cancel | 每租户/连接器配额；HTTP 与长任务分离 |
| Connector | validateConfig、healthCheck、invoke、reconcile | 每目标独立并发和连接池，隔离网络 |
| Approval | request、approve、reject、expire | 事务、状态 CAS、审批与业务结果独立 |
| Audit | record、query、export | 安全关键事件需持久化；脱敏、分页、保留策略 |

### 1.1 网关适配与唯一执行入口

原生路径由 EAC 直接终止 MCP 或 REST。候选网关路径只暴露已批准的虚拟服务，业务网络仅允许执行器访问。任何网关重试只能针对无副作用的同步和查询。工具调用必须落到同一个 InvocationService，受理后凭 invocationId 查状态。

```go
type GatewayAdapter interface {
    Validate(context.Context, Manifest) (Compatibility, error)
    Stage(context.Context, Manifest) (RevisionRef, error)
    Observe(context.Context, RevisionRef) (ObservedState, error)
    Retire(context.Context, RevisionRef) error
}
type CredentialBroker interface {
    Acquire(context.Context, ExecutionPermit) (LeaseRef, error)
    Revoke(context.Context, LeaseRef) error
}
```

发布事务写入期望修订、内容摘要和 outbox。控制器以租户、服务、修订和网关实例为幂等键执行 Stage。用 Observe 核对实际工具、方法、地址、策略版本与摘要，通过探测后 CAS 切换活动指针。网关只能路由到带修订号的内部入口。运行面发现修订不符时返回 RELEASE_NOT_ACTIVE，禁止回退到未审核工具。同步失败保持原版本，新候选超时清理。停用先在主库生效，再异步撤除路由。

网关和 EAC 间双向 TLS。优先由 EAC 核验原始凭证和对外规范 URL，网关不得改写持有证明绑定的受众和目标。若必须由受信入口消费证明，则传递签名的短期内部断言，绑定 issuer、aud、jti、时间、租户、实例、应用、外部方法与 URI、请求摘要和目标服务。EAC 校验来源、过期、防重放及主体实时状态。两种模式单选。清除客户端伪造的身份头，不能证明请求对应关系的候选不准上线。参见 S01、S04、S09。

## 2. 领域模型及关键约束

```mermaid
erDiagram
  TENANT ||--o{ BUSINESS_SYSTEM : owns
  BUSINESS_SYSTEM ||--o{ SYSTEM_INSTANCE : has
  CONNECTOR_TEMPLATE ||--o{ CONNECTOR_INSTANCE : instantiates
  SYSTEM_INSTANCE ||--o{ CONNECTOR_INSTANCE : connects
  CONNECTOR_INSTANCE ||--o{ CONNECTOR_REVISION : revisions
  TENANT ||--o{ OPERATION : owns
  OPERATION ||--o{ OPERATION_REVISION : revisions
  CONNECTOR_REVISION ||--o{ OPERATION_REVISION : binds
  OPERATION_REVISION ||--o{ CAPABILITY_REVISION : exposes
  CAPABILITY ||--o{ CAPABILITY_REVISION : revisions
  SERVICE ||--o{ RELEASE : publishes
  RELEASE ||--o{ RELEASE_ITEM : snapshots
  CAPABILITY_REVISION ||--o{ RELEASE_ITEM : pins
  AGENT ||--o{ INSTANCE : installs
  INSTANCE ||--|| SUBJECT : identifies
  INSTANCE ||--o{ CREDENTIAL : owns
  SUBJECT ||--o{ APP_BINDING : acquires
  APPLICATION ||--o{ APP_BINDING : accepts
  SUBJECT ||--o{ GRANT : receives
  SUBJECT ||--o{ IDENTITY_BINDING : maps
  SUBJECT ||--o{ INVOCATION : invokes
  RELEASE_ITEM ||--o{ INVOCATION : executes
  INVOCATION ||--o| APPROVAL : requires
  INVOCATION ||--o| JOB : schedules
  INVOCATION ||--o{ AUDIT_EVENT : records
```

| 对象 | 字段与约束（摘要） |
|---|---|
| Tenant | tenant_id、code、status、policy_epoch；所有业务对象显式租户 |
| BusinessSystem | system_code、name、owner_org、classification、state |
| SystemInstance | system、env、network_zone、data_domain、system_auth_mode，prod/test 独立 |
| ConnectorTemplate | type、template_version、config_schema、allowed_ops、签名及版本 |
| ConnectorInstance/Revision | instance、revision_no、endpoint_ref、credentials_ref、network_zone、timeout/concurrency、TLS profile；发布后不可变 |
| Operation/Revision | op_code、input/output schema、method/path、映射、风险、业务权限、幂等策略、超时、结果分类、连接器修订 |
| Capability/Revision | capability_code、kind TOOL/RESOURCE/PROMPT、description、operation_revision、参数契约、版本、可见性标签 |
| Service/Release/Item | service_slug、protocol_profile、release_version、manifest_hash、固定资源项、active_release、revision |
| Subject | EAC 内部 ID、instance_ref、principal_type、owner_ref、status、epoch；不保存身份证明 secret |
| IdentityBinding | subject_id、system_instance、mode、business_principal_ref、credential_ref、scope、status、version/epoch |
| Grant | subject 或组、service/capability、DISCOVER/INVOKE、条件、有效期、风险上限、状态、版本；组归属来源可信 |
| Invocation | invocation_id、tenant、subject、delegator、release/item、input_hash、decision snapshot、状态、业务回执、trace |
| Approval | invocation、request_digest、所需审批角色、审批人、decision、expiry、version；绑定精确请求 |
| Job | invocation、state、lease_owner、lease_until、attempt、next_run_at、fencing_token |
| AuditEvent | actor、target、action、decision、reason_code、trace、redacted metadata、发生时间、schema_version |
| Outbox | event_id、aggregate_version、payload、status、retry_at、created_at |

能力的稳定 key 在租户内唯一；MCP 工具名在服务内唯一，同时在 Host 维护 service + tool identifier 避免重名。版本号用于展示与兼容，不替代真实 revision ID/hash。发布快照包含操作、连接器、映射、schema、风险基线、协议 profile，不冻结实时撤权、密钥状态、系统禁用和授权；执行仍重新核验实时策略。

## 3. 业务系统和连接器详细设计

### 3.1 接入流程

```mermaid
sequenceDiagram
  actor Dev as 集成开发者
  participant CP as 控制面
  participant Sec as 出站凭证代理
  participant W as Worker
  participant B as 业务测试系统
  Dev->>CP: 登记系统/实例、网络区、责任人
  Dev->>Sec: 申请受限测试连接
  Dev->>CP: 新建连接器草稿，选择已核准的认证配置
  CP->>W: 经校验的限定 health-check
  W->>Sec: 取得限定目标的测试句柄
  W->>B: 经白名单地址测试只读请求
  B-->>W: 状态/有限结果
  W-->>CP: 脱敏测试报告
  Dev->>CP: 定义 Operation / Schema / 映射 / 风险
  CP->>CP: 静态检查、Mock 测试、版本评审
```

具体步骤：业务管理员提供 API 契约和授权；连接器维护者配置环境及账号引用；发布审核人确认 schema、数据范围、风险、写入安全；租户管理员授权指定 Agent；Agent 平台通过目录消费。配置者不能任意填写 URL 后测试；控制面须验证已批准的 endpoint_ref 和 network_zone。

### 3.2 Go 连接器接口

```go
type Connector interface {
    Validate(Revision) error
    Probe(context.Context, ApprovedProbe) (Health, error)
    Invoke(context.Context, Execution, json.RawMessage) (Result, error)
    Reconcile(context.Context, Execution) (Result, error)
}
type Execution struct {
    TenantID, InvocationID, SubjectID, InstanceID string
    BusinessRequestID, DecisionID, BindingID string
    RevisionID, Zone, DelegationID string
    Deadline time.Time
    Constraints map[string]string
}
type Result struct {
    Outcome string // SUCCESS, DEFINITIVE_FAILURE, UNKNOWN
    Receipt, Code string
    Data json.RawMessage
}
```

以上为接口节选。每个执行器只接受冻结的修订 ID，复制约束后再传给适配器。取消信号通过 context 传递，远端可能已受理的写请求即使返回 error 也必须标记 UNKNOWN。接入外部 Worker 时把上述字段编码成版本化任务，不传 Go 对象或任意目标地址。Python 侧校验同一 JSON Schema，Rust 侧使用同一批契约样例测试。

Result 是内部契约，连接器不能自定义任意出站地址/有限权限外的 credential。秘密由凭证代理在受控传输层就近注入，不在 Execution、数据库、日志、队列或 MCP 响应中传播原文。Credential provider 输出只驻留在短生命周期内存，避免错误日志打印 header。

### 3.3 可配置映射示例（工单创建）

```yaml
operation: itsm.ticket.create
revision: 2
connectorRef: itsm-prod-rest@4
semantics: WRITE
risk: R1
requiredPermission: ticket.create
request:
  method: POST
  routeId: approved-itsm-ticket-create
  path: /api/v1/tickets
  body:
    title: "$.input.title"
    description: "$.input.description"
    priority: "$.input.priority"
    projectId: "$.enforced.projectId"
    requesterId: "$.businessPrincipal.id"
  headers:
    X-Business-Request-Id: "$.execution.businessRequestId"
response:
  allowlist: [ticketId, status, createdAt]
  successStatus: [201]
  receiptPath: "$.ticketId"
  reconcileRouteId: approved-itsm-request-lookup
idempotency:
  mode: DOWNSTREAM_REQUEST_ID
  replayRetentionHours: 168
timeouts:
  connectMs: 2000
  readMs: 10000
```

映射支持有限路径取值、常量、枚举转换、类型转换、限定模板；禁止 SpEL 任意类调用、JavaScript/Python 执行、反射、动态函数加载。Agent input 不能覆盖系统注入的 projectId、requesterId、credentials 或 routeId。服务端先验证 schema，再应用注入的可信约束，构造出站 body 并校验最终契约。只读列表必须分页、排序和 limit 有界。

JSON Schema 示例（具体 dialect 依协议 profile 锁定）：

```json
{
  "type":"object",
  "properties":{
    "title":{"type":"string","minLength":1,"maxLength":120},
    "description":{"type":"string","maxLength":4000},
    "priority":{"enum":["LOW","NORMAL","HIGH"]}
  },
  "required":["title","description","priority"],
  "additionalProperties":false
}
```

### 3.4 网络出口与 OpenAPI 导入

- Endpoint Registry：记录协议、host/port/路径前缀、证书策略、网络区、批准人；允许明确批准的内网网段，**不是一律禁止内网**；拒绝未批准回环、链路本地、云元数据、不同租户/网区。
- DNS 每次建连验证解析后的 IP 对集合；防 DNS 重绑定，重定向默认禁用，允许时重新校验目标；使用网络 egress 策略及 TLS hostname 验证，禁止 trust-all。
- 请求大小、响应大小、递归/JSON schema 深度、重定向、连接与读取超时、并发限制；不缓存敏感原文。
- OpenAPI P2 导入只接受上传文件或审批过的地址；禁用远程外部 $ref 自动解析，限制文件类型、体积、引用层级，选择性导入 operation，绝不自动发布。审核移除管理/删除等危险接口、稳定 operationId、参数映射、风险及数据分类。
- 既有 MCP 接入 P3：上游 server 注册、信任和工具白名单，发现版本变化生成候选修订，不能自动曝光新工具；上游 OAuth 鉴别受众独立，禁止 Token passthrough。

### 3.5 从 OpenAPI 到候选版本

参考 S01、S05。上传源文件时先限制大小、节点深度和引用次数。禁用任意远程引用和代码执行。原文在隔离区处理，审计只记摘要和问题位置。清除认证示例、Cookie、默认密钥及 x-defaultCredential 等扩展，遇疑似秘密时阻止提交并提示轮换。禁止把 servers 地址直接作为批准端点。

| 输入 | 处理 | 输出与失败策略 |
|---|---|---|
| operationId、method、path | 按来源与规范化方法路径生成稳定来源键，operationId 作为显示候选 | 名称冲突要求人工改名，禁止覆盖已有能力 |
| 参数、请求体、响应 | 分离 path、query、body 和受控 header，计算必填、枚举、数组与对象结构 | 无法无损表达的组合或循环引用标记待处理，不能退化成任意输入 |
| security、示例和描述 | 仅保留认证类型与所需 scope，扫描原文及展示文案 | 输出认证配置槽位和告警，不生成可执行密钥 |
| 上游描述或 Schema 变化 | 分别计算原始说明、展示文案、映射及契约摘要 | 即使自定义文案不变也触发复核。目标、写语义、权限或输出扩大时冻结受影响入口 |

发布工具与资源的集合构成虚拟服务。按租户、服务和种类约束外部名称，联邦工具固定上游修订和命名空间。变更只创建草稿，不能直接把上游新增工具暴露给已订阅的 Agent。

## 4. 能力、服务与版本发布

### 4.1 服务管理

Service 只负责能力集合和对外端点。Capability 是面向 Agent 的契约；Operation 是受控业务动作。TOOL 支持执行，RESOURCE/RESOURCE_TEMPLATE 仅通过受控读取或静态内容，PROMPT 是模板；提示词不含 secret，不能授权任何操作。

```mermaid
stateDiagram-v2
  [*] --> DRAFT
  DRAFT --> VALIDATED: 校验/测试通过
  VALIDATED --> REVIEWING: 提交
  REVIEWING --> REJECTED: 审核拒绝
  REJECTED --> DRAFT: 基于失败修订
  REVIEWING --> APPROVED: 审核
  APPROVED --> STAGING: 同步目标网关
  STAGING --> PUBLISHED: 核对摘要并激活
  STAGING --> APPROVED: 同步失败，原版本继续服务
  PUBLISHED --> SUPERSEDED: 更新/回滚切换
  SUPERSEDED --> PUBLISHED: 再激活经审核版本
  PUBLISHED --> DISABLED: 紧急停用
```

Service draft 支持乐观锁 version；数据保留所有历史 Release。发布审核应包含 Manifest 差异：新增、删除、schema 必填变化、映射、风险、权限、凭证模式、目标地址。任一安全相关变更触发重审；紧急 disabled 为独立服务开关，不借回滚复活已撤销账号或授权。

发布步骤：
1. 事务中检查候选版本引用、审批结果、乐观锁及所有静态安全检查。
2. 生成规范化清单、摘要、Release 与 ReleaseItem，提交暂存记录及同步事件。事务外完成 Stage、Observe 和探测。
3. 新事务中复查批准摘要、状态、同步结果和旧指针版本，通过后 CAS 更新 active_release_id，并在同一事务写 Audit 和 Outbox。
4. 各 RP 获取版本化事件并原子替换缓存，读取请求开始时既定快照；缓存失效时查权威源，不能拉草稿。
5. 发布 API 返回实际激活版本/传播状态；配置事件可重复/乱序，以版本或 epoch 判断。
6. 回滚复用旧快照，但不得复用已经撤销的 secret 或 grant。版本停用后执行前阻断排队任务。

### 4.2 服务门户与订阅状态

门户搜索使用脱敏的可申请目录，只暴露标为可申请的服务摘要。MCP tools/list 只返回具备发现权限的项目。任何调用都重新判断 INVOKE。沙箱使用独立环境、测试账号和低配额，禁止取用生产连接或复用生产审批。

```text
DRAFT -> SUBMITTED -> APPROVED -> ACTIVE -> EXPIRED / REVOKED
                   -> REJECTED
SUBMITTED -> WITHDRAWN
ACTIVE -> SUSPENDED -> ACTIVE（仅重新审核后）
```

申请绑定申请人、目标实例、应用、服务、能力集合、数据范围、风险上限和到期时间。审批采用版本条件更新，禁止自批。激活事务创建来源为 subscriptionId 的限时 grant，并写审计和通知。外部工单回调需校验签名、来源、时间、事件号与待处理版本。重复通知只确认接收。撤订仅撤回该来源的授权，再计算是否还有其他有效来源。新版本新增能力和扩大范围必须另行申请。服务停用与主体封禁高于所有来源。

## 5. 内置 Agent IAM 与授权

### 5.1 身份关系和注册协议

Agent 是具有责任人的逻辑身份。Instance 是持有独立凭证的运行实例。Application 表示被访问的资源应用，登记受众、资源 URI、认证要求和允许服务。Subject 是授权与调用账本使用的稳定标识。每个独立实例分配一个主体，凭证轮换保留主体 ID，替换实例默认重新授权。共用凭证的上游只能映射为一个共享主体。

```mermaid
sequenceDiagram
  actor Admin as 身份管理员
  participant CP as EAC 控制面
  participant IAM as 内置 IAM
  participant A as Agent 实例
  participant IDP as Casdoor
  participant RP as EAC 运行面
  Admin->>CP: 登记 Agent、责任人、应用及实例
  CP->>IAM: 创建限时一次性注册邀请
  IAM-->>Admin: 仅一次返回邀请
  Admin-->>A: 经受控渠道交付
  A->>IAM: 邀请和公钥指纹
  IAM-->>A: 一次性挑战及有效期
  A->>IAM: 提交认证公钥和持有证明
  IAM->>IAM: 原子消费挑战，登记待开通实例
  IAM->>IDP: 核验已登记应用及签名凭证
  IDP-->>IAM: 客户端与主体标识
  IAM->>IAM: 关联并激活实例，记录审计
  A->>IDP: 以机器客户端身份申请目标受众令牌
  A->>RP: MCP 或 REST 请求
  RP->>IAM: 验证令牌、实例、应用与凭证状态
  IAM-->>RP: 可信主体上下文
  RP->>RP: 授权、数据约束、审批与调用登记
```

#### 注册与开通

1. 管理员由 Casdoor OIDC 登录，在租户下创建 Agent、实例和目标应用。邀请默认 10 分钟，挑战默认 120 秒，均为建议配置。邀请码只存带密钥摘要，绑定租户、实例、应用、认证模式和截止时间。领取挑战即消费邀请，超时需重新签发。
2. 实例本地生成认证密钥。DPoP 模式另生成持有证明密钥。服务端挑战包含随机 nonce、challengeId、实例、目标受众、两个适用的公钥指纹与失效时间。使用约定的规范化字节和用途标签分别签名。服务端验证算法白名单、公钥类型、时间和全部签名，拒绝私钥字段。
3. 同事务条件更新未使用且未过期的挑战，写入 PROVISIONING 实例、待关联凭证、审计和 outbox。仅影响一行时继续。异步开通用稳定外部关联号，超时先查询，禁止重复创建客户端。外部成功但本地提交失败时由对账任务修复，确认前拒绝调用。
4. 默认由管理员在 Casdoor 预建应用，EAC 核对既有客户端及其密钥控制权、签发方、受众和主体后激活。批量开通是可选能力，须另配最小权限的 Casdoor 管理应用。API Key 模式不要求注册 OAuth 客户端。激活身份不会自动创建 grant。
5. 状态为 PENDING → PROVISIONING → ACTIVE。开通失败保留 ERROR 和可脱敏诊断。SUSPENDED 可经复核恢复，REVOKED 为终态。禁用 Agent 或应用覆盖其全部关联实例或访问关系。

#### Casdoor 接入配置

| 使用方 | Casdoor 配置 | EAC 强制检查 |
|---|---|---|
| Web 管理与门户 | OIDC Web 应用，后端换码，授权码 + PKCE S256 | 精确回调地址、state、nonce、签名、受众和有效期。ID Token 只建立登录会话 |
| Android / iOS | 单独的原生应用，系统浏览器、授权码 + PKCE | 已登记回调、应用隔离和安全存储。安装包不得内置客户端秘密 |
| Agent 机器身份 | 独立应用，仅开放 client_credentials，请求携带已批准的 resource | 固定受众、azp、sub、实例状态与授权。机器令牌不代表员工 |
| 可选管理自动化 | 隔离管理应用并限制 API、组织和网络来源 | 对账与开通留审计，管理凭证禁止用于业务调用 |

配置示意使用保留示例域。实际 issuer 必须与租户发现文档逐字一致，不能从请求参数推导。

```yaml
identity:
  provider: casdoor
  loginIssuer: https://id.example.com
  runtimeIssuer: https://id.example.com
  runtimeAudience: https://eac.example/runtime
  algorithms: [RS256]
  requireExplicitBinding: true
  autoProvision: false
  allowCredentialFallback: false
```

1. 分环境登记 issuer、JWKS 地址、应用白名单、允许的 grant 与目标资源。Web、移动、机器及管理自动化隔离。发现文档只能从预配地址获取，issuer 必须精确匹配。禁止根据请求里的 URL 下载密钥。
2. 固定算法和签名用途，按可信 kid 选取唯一公钥，验签并核对 exp、nbf、iat、iss、aud，再按本节令牌契约识别主体。拒绝其他签发方、ID Token、用户令牌冒充机器或未知绑定。不同租户不得按同名用户合并。
3. 需要独立身份的实例优先一实例一客户端。共享客户端且缺少可验证的实例密钥绑定时仅识别为共享主体。不能仅凭注册时的挑战推断每次请求的发送方。DPoP、mTLS、机器客户端断言和委托各自按租户、grant、SDK 实测后启用，不承诺任意组合。
4. 发现和 JWKS 请求使用受信 HTTPS、缓存与限速刷新。Casdoor 故障期间仅在允许离线验签、密钥仍可信、令牌未过期且本地授权有效时接受存量请求。敏感操作需要在线核验而不可用时返回 503。新登录和令牌获取失败时提示稍后重试。
5. 本地停用和撤权立即写主库，撤权目标从 EAC 提交时计时。Casdoor 侧停用到 EAC 知悉的时间单独测量，可采用受信事件与周期对账，必要时内省。仅离线检查 JWT 无法保证远端即时撤权。身份管理员可从 EAC 先行封禁。OIDC 登录不能直接转换成后端业务委托。

#### Casdoor v4.37.0 机器令牌契约

下表来自开发镜像的实际响应。仅适用于本次 JWT 应用配置。变更应用类型、声明映射、证书或版本后重新采样，兼容性检查未通过不得切流。

| 字段或端点 | 本地观测 | 生产约束 |
|---|---|---|
| 发现与密钥 | /.well-known/openid-configuration 和 /.well-known/jwks | 精确核对 HTTPS issuer、主机与路径。拒绝重定向及令牌指定的密钥源 |
| 取令牌 | POST /api/login/oauth/access_token，表单含 grant_type、client_id、client_secret、resource | 示例仅测试短期机器访问。生产秘密经凭证系统下发，禁止记录请求体 |
| alg / kid | RS256 / cert-built-in | 独立生产证书与算法白名单，按应用限定可接受的密钥集 |
| type / tokenType | application / access-token | 两者同时满足，再匹配允许使用机器授权的应用 |
| azp / sub | eac-probe / admin/eac-probe | 查找启用的绑定，禁止截取斜杠后缀推断租户 |
| aud | 单元素数组，值随 resource 改变 | 精确匹配登记资源，拒绝缺失或额外受众。不得把资源参数作为权限来源 |
| scope | 该样本无此声明 | 要求 scope 的接口遇缺失即拒绝。无 scope 的专用配置须明确批准，权限上限由本地授权限定 |

**绑定流程**　先从受控入口选择租户和环境，按 (tenant_id, issuer, azp, sub) 唯一查询活动绑定。管理员需核实组织归属与实例证明。跨租户复用必须有单独审核的共享关系。删除并重建同名应用时重新登记、换发客户端和密钥，禁止继承旧映射。禁止将管理应用加入机器白名单。业务决策取实例状态、有效授权、允许的 scope、委托和数据约束的交集。认证无效返回 401，已认证但未授权返回 403，必要状态无法确认返回 503。日志只记录原因码、关联号与内部主体 ID。

**轮换**　新公钥提前发布，在缓存刷新后切换签名。未知 kid 触发一次合并刷新，仍未知则拒绝。常规轮换允许旧密钥保留至旧令牌最长寿命加允许时钟偏差。泄露时立即隔离旧密钥、强制缓存失效并冻结关联绑定。轮换验收覆盖新旧签名、过期令牌和离线节点。

**已有身份源迁移**　若曾试接旧提供方，先盘点应用、回调及授权，按环境新建 Casdoor 应用，双人复核显式映射。影子验证只比较决策，不执行请求。切换时冻结变更、作废旧会话、切换允许的签发方并强制重新认证。核对拒绝率与审计后解除冻结。回滚要恢复已核准配置并保留最新撤销记录，禁止并行信任未审批来源。

#### 验证契约

```go
type Principal struct {
    TenantID, AgentID, InstanceID, SubjectID string
    AppID, CredentialID, AuthMethod, DelegationID string
    Scopes []string
    SubjectEpoch, AppEpoch, CredentialEpoch uint64
    ExpiresAt time.Time
}
type Identity interface {
    Authenticate(context.Context, Evidence, Resource) (Principal, error)
    Revalidate(context.Context, Principal, Resource) error
    Suspend(context.Context, SubjectRef, uint64, string) error
}
```

- **管理员**使用授权码和 PKCE，独立管理受众与角色。Web 会话采用服务端会话、Secure/HttpOnly Cookie、SameSite 和 CSRF 校验。移动安装包走系统浏览器和已登记回调。机器令牌不能进入管理接口。
- **JWT** 先按受信资源路由选择配置。验证配置内 issuer、算法、签名、aud、exp、nbf、客户端、主体、scope 与实例映射。只从预置来源取 JWKS，未知 kid 限速刷新一次，无可用可信密钥则拒绝。禁止根据请求任意定位签发方。Opaque Token 仅向已登记提供方内省。
- **持有证明** private_key_jwt 用于客户端认证。DPoP 另核对 typ、alg、签名、公钥、cnf.jkt、已登记指纹、htm、外部 htu、iat、jti、ath 和适用 nonce。外部地址由可信代理配置还原。Redis 以安全域、指纹和 jti 的摘要原子 SET NX EX，TTL 覆盖接受窗口及时间偏差。只在入口消费一次。重放存储异常时拒绝，不降级为 Bearer。mTLS 配置单独匹配证书绑定。
- **API Key** 由安全随机源生成至少 256 位秘密，公开前缀定位凭证。持久化 HMAC-SHA-256、密钥版本和到期时间，服务端密钥由 KMS 管理，常量时间比较。签发只返回一次并禁止响应缓存。轮换创建新记录，设定明确重叠截止时间。紧急吊销不保留重叠窗口。不可用 API Key 回退绕过强认证要求。
- **委托** 记录用户、实例、应用、动作、数据范围、用途、凭证来源及失效时间。用户权限、实例权限和委托范围取交集。禁止凭输入的 userId 建立委托。
- **撤权** 主库事务修改状态、递增相应 epoch 并写审计与 outbox。提交即本地生效，异步同步提供方、清缓存、隔离队列任务。提供方同步失败不得恢复本地权限。停用后恢复不得重新激活旧授权或失效审批。外部身份状态必须按已验收的内省或事件机制同步，无法确认敏感授权时拒绝。
- **出站前检查** 在执行器领取后核验 Agent、应用、实例、凭证、授权、委托、业务绑定、版本和审批。短期票据限本次执行，过期要求重新授权，不持久化原始 Token。已发出的业务请求无法靠撤权撤回，需记录在途结果。撤权传播从主库提交计时，逐副本探测，P2 目标 ≤5 秒。

### 5.2 授权决策

```text
ALLOW = authenticated
    AND tenant is active
    AND subject/instance is active
    AND service and capability are published/active
    AND effective credential scope is sufficient
    AND matching effective grant exists (not expired)
    AND no explicit deny and ABAC constraints satisfied
    AND subject-to-business binding is valid
    AND network/operation/risk quotas are satisfied
    AND approval obligation, if any, valid at execution
    // Downstream independently enforces its business ACL after dispatch.
```

统一 PEP：目录发现时过滤可见能力，调用时重新判断 INVOKE。资源/Prompt read/get 同样受权限控制。静态 scope 映射到动作并与 grant 取交集；默认拒绝，显式 deny 优先；多个允许 grant 的数据范围按策略明确计算，禁止隐式合并成更高权限。请求数据范围必须是授权范围子集，无法确定时拒绝；字段级返回 allowlist、脱敏或按业务 ACL 过滤。

示例策略输入/输出：

```json
{
  "subject":"sub-001","tenant":"t-001","action":"INVOKE",
  "capability":"itsm.ticket.create","risk":"R1",
  "system":"itsm-prod","inputFacts":{"priority":"NORMAL"},
  "delegation":null,"policyEpoch":42
}
```

```json
{
  "effect":"ALLOW","decisionId":"pd-001","policyVersion":42,
  "reasonCode":"GRANT_MATCHED",
  "obligations":{"projectId":"p-001","maxResponseRows":50,"approvalRequired":false}
}
```

Policy decision 不把前端/模型的请求内容当可信身份；policyEpoch 与主体/mapping epoch 用于识别过期缓存。策略审计记录命中的 grant、义务及拒绝理由，避免泄漏未经授权资源的具体信息。

### 5.3 组织关系与复合决策

平台登记 platformId、受信 issuer、允许环境、责任组织和上游客户端标识。租户内组织共享只授予元数据可见性，不携带实例密钥、连接、委托或数据权限。取消共享时递增 orgEpoch，撤销依赖该关系的授权来源，触发缓存失效及待执行复核。部门变更不自动继承旧岗位授权。参考 S02、S10、S11。

1. 主库读取当前身份、应用绑定、订阅来源、服务状态和限制版本。RBAC 校验管理角色，机器端要求显式 grant。
2. 当能力要求组织关系时，内置解析器或 OpenFGA 在指定租户及模型版本上完成关系判断。元组来自已核验的组织和授权记录。关系副本落后于撤权水位时拒绝敏感操作。
3. 内置条件或 OPA 校验参数、时间、网络、环境、风险及配额。禁止未签名策略包，只有明确 allow 能通过。外部判断不能扩大主库授权，所需引擎错误或无结果时返回 POLICY_UNAVAILABLE。
4. 合并数据约束时取交集并保留更严格的脱敏、审批与期限。记录 decisionId、modelId、bundleDigest、关系水位、命中规则和脱敏原因。预览只解释，不能签发执行许可。未配置外部引擎时使用完整内置规则，禁止故障时自动降级。

### 5.4 业务凭证代理

IAM 验证进入 EAC 的主体。Broker 在执行阶段为目标业务系统选择出站身份。AuthProfile 定义提供方、认证类型、授权端点、允许 scope 和密钥引用。Connection 代表某一业务账号在具体租户、系统实例和环境中的授权关系。一个模板可有多条连接，必须通过确定的绑定选中唯一连接。零条或多条均拒绝，禁止默认选择管理员账号。

```mermaid
sequenceDiagram
  participant E as 执行器
  participant I as IAM 与策略
  participant C as 凭证代理
  participant V as 密钥服务
  participant B as 业务系统
  E->>I: 复核实例、委托、审批、版本与租约
  I-->>E: 限定执行许可
  E->>C: 许可与目标修订
  C->>C: 核验连接、scope、凭据版本和目的地
  C->>V: 限定身份读取或租赁
  V-->>C: 秘密材料或短期凭据
  C-->>E: 受限句柄
  E->>B: 受控传输层注入身份并发送
  B-->>E: 回执或明确拒绝
  E->>C: 释放句柄并记录使用结果
```

**连接开通**　OAuth 回调一次性 state 绑定会话、租户、环境、目标和到期时间。使用固定回调地址、PKCE、服务端换码和最小 scope。核对实际账号与申请人。仅将密钥引用、账号别名、授权范围及到期记录入业务库。用户取消、错租户或重复回调不能激活。连接状态为 PENDING、ACTIVE、REAUTH_REQUIRED、SUSPENDED、REVOKED。重新授权若账号或范围变化，撤销旧授权并重新评审。

**并发刷新**　按租户、环境、配置和连接 ID 合并请求。主库事务 CAS 领取刷新任务并递增 fence，事务外再读版本、调用提供方。新秘密写入独立版本，只有原连接仍有效且 version、fence 均匹配时才能切换引用。失去租约的迟到结果不得覆盖新值。轮换型 refresh token 遇超时、进程崩溃或 invalid_grant 时，先核对提供方状态，不能证明可安全重试则转 REAUTH_REQUIRED；不以 Redis 锁作为唯一正确性保障。清理孤立版本并告警。参考 S06、S07。

**凭证使用**　许可绑定 invocationId、tenantId、connectionId、endpointDigest、method、path、requestHash、fence、jti、截止时间及授权版本。领取和消费均需验证。出站前再次核验状态、固定目标与 TLS，禁止跨域转发。凭据只在受控传输层短时注入，插件、队列、日志、Agent 及模型上下文不接收原值。区域执行采用区域内代理与密钥服务。静态密钥按策略轮换，动态租约到期前释放。撤销时先阻断本地使用，再异步请求提供方吊销，失败保持阻断并产生告警。参考 S12。

## 6. 风险、审批、幂等、任务和对账

### 6.1 风险分级

| 风险 | 示例 | 处置 |
|---|---|---|
| R0 | 查询工单、读取获授权知识 | 执行授权、页数、脱敏、审计；敏感读可提升等级 |
| R1 | 创建普通工单（可追踪、可幂等） | 可靠业务幂等、配额、结果回执；不具备条件禁用 |
| R2 | OA 提交、变更申请、敏感数据导出 | 独立审批、绑定内容和主体、短有效期、执行前重校验；P2 前禁止发布 |
| R3 | 任意 Shell/SQL、任意 URL、批量删除/破坏性运维 | V1.0 不提供通用能力；若未来业务确需，另立独立能力、安全评审及双重控制 |

风险按操作及上下文动态提升，不允许低风险 Tool 描述掩盖危险映射；模型不决定最终风险。

### 6.2 调用状态机

```mermaid
stateDiagram-v2
  [*] --> RECEIVED
  RECEIVED --> DENIED: 身份/授权/参数拒绝
  RECEIVED --> PENDING_APPROVAL: 需要审批
  RECEIVED --> QUEUED: 允许
  PENDING_APPROVAL --> QUEUED: 审批批准
  PENDING_APPROVAL --> REJECTED: 拒绝
  PENDING_APPROVAL --> EXPIRED: 超期
  QUEUED --> DENIED: 执行前再校验失败
  QUEUED --> CANCELLED: 执行前取消
  QUEUED --> RUNNING: 获得租约
  RUNNING --> SUCCEEDED: 确定成功
  RUNNING --> FAILED: 确定失败
  RUNNING --> UNKNOWN: 状态不明
  UNKNOWN --> SUCCEEDED: 对账确认成功
  UNKNOWN --> FAILED: 对账确认失败
  UNKNOWN --> MANUAL_REVIEW: 无法自动确认
  MANUAL_REVIEW --> SUCCEEDED: 审核确认成功
  MANUAL_REVIEW --> FAILED: 审核确认失败
```

初始拒绝事件也必须持久化必要 audit（未通过认证不可信的 subject 仅记录安全指纹等最小化元数据）。终态只可依据确凿业务证据改变 UNKNOWN/MANUAL_REVIEW；禁止 UI 将网络超时显示为业务失败；取消是未开始任务取消，不宣称撤销已经完成的业务副作用。

### 6.3 审批

审批请求 digest 绑定 tenant、subject/actor、目标、release/item、operation revision、规范化输入、可信范围、binding epoch、业务请求号、风险及有效期。审批人独立于请求主体，不能自审高风险，仅在授权组织/角色范围可处理。审批期间不将密钥放入记录。approve 事务 CAS 对版本、状态、有效期、digest，记审计及 outbox；不直接标记成功。执行前重校验 release 仍可调用、主体/授权/业务绑定、参数 digest、授权策略、证书及审批有效性。任何不一致重新提交审批或拒绝，不自动扩大授权；EAC 审批不替代 OA/ITSM 本身审批。

### 6.4 幂等与重试

REST 写入要求 Idempotency-Key；MCP 可通过能力的业务 requestId 输入或受控 SDK 标准化扩展传递（不把它伪装成 MCP 必选字段）；无法可靠获得稳定请求键的写能力不得发布。键域=tenant+subject+stable capability+client key，存 request_hash、release、invocation ID。hash 覆盖应用、委托、目标及规范化业务输入，排除协议包装和短期证明。相同 key+相同 hash 经过当前读取授权后返回原调用状态；不同 hash 409；不得因新发布版本重置旧请求键。保留期 ≥ 客户预期重试周期，过期后可能产生新业务调用，应由业务唯一 requestId 防重。

对首次写入：同事务写入调用、幂等记录、审计和 outbox。需审批时只建审批记录，批准后再创建可领取的任务。其余请求同事务创建任务，提交后才执行。调用协调模块预先分配稳定 businessRequestId 并在预约事务中持久化，传给支持幂等的业务系统。重复投递时查 invocation/job，并对下游使用同 request ID。系统能达到本地幂等及在业务系统兼容的条件下防重复效果，**不承诺分布式 exactly-once**。下游不支持幂等或没有可靠对账接口，禁止自动化写入。读请求在 deadline 内对明确瞬时失败有限重试（退避+jitter）；写请求仅在已确认未执行或下游保证同键幂等时可重试。超时/断连不能确认是否落单时 UNKNOWN，先查询业务 requestId，不盲目再发。

### 6.5 异步作业和区域 Worker

数据库为 Job 事实源。领取使用短事务 FOR UPDATE SKIP LOCKED 和条件 UPDATE RETURNING，记录 lease_owner、lease_until、fencing_token、自增 attempt；不在数据库事务内做远程 I/O。心跳延租，状态写回校验 fencing_token。租约失效后读任务可重领；写任务先对账；过期 worker 即使返回也不能覆盖较新状态（业务侧仍需幂等）。队列消息仅通知、有界重试，重复消息由主库去重；outbox 记录 eventId/version，消费方 inbox 去重。

分区 Worker 主动建立受认证加密连接（P3，双向 TLS），注册代码与身份绑定租户/zone；任务 envelope 包括 invocationId、revisionHash、deadline、zone、fencingToken、nonce，服务端签名和重放校验。禁止跨区接单、随意访问其他连接器、临时注入 URL；worker 不信任 Agent 可控内容。断网 > deadline 不执行；回执认证并核对租约，状态恢复对账。规模大后可引入持久队列，但不取消 DB 状态机。

## 7. 统一调用处理链与协议适配

### 7.1 Runtime 顺序

```mermaid
flowchart TD
  A["TLS入口 / 大小与速率预限制"] --> B["认证/主体解析"]
  B --> C{"身份可信？"}
  C -- 否 --> R["拒绝并审计"]
  C -- 是 --> D["加载已发布快照"]
  D --> E["输入 Schema/数据范围验证"]
  E --> F["实时策略、身份映射、风险"]
  F --> G{"允许？"}
  G -- 否 --> R
  G -- 是 --> H["幂等预约 / 持久化调用"]
  H --> I{"需审批？"}
  I -- 是 --> J["待审批，不调用后端"]
  J --> K["同意后重新授权"]
  I -- 否 --> K
  K --> L{"仍有效？"}
  L -- 否 --> R
  L -- 是 --> M["调度到限定执行器"]
  M --> N["凭据获取、可信映射、出站校验"]
  N --> O["业务端授权/真实操作"]
  O --> P["结果分类、过滤、回执/对账"]
  P --> Q["审计/指标/响应"]
```

在可靠审计记录和本地 invocation 预约失败时不执行写入；业务已执行但回执持久化失败转入恢复/对账流程。端到端 deadline 从入口传递，各阶段预算受限。

### 7.2 MCP 协议边界

- /mcp/{serviceSlug} 为平台服务端点方案；按租户可信路由解析，不依赖模型自报 tenant。

- P0 按真实 Host 选择 MCP revision，记录 Go SDK 版本、传输、会话、认证方式和支持的方法。存量 Legacy 与 Modern 样本分别回放。未通过一致性测试的配置禁止对外声明兼容。两个适配器使用同一授权、审计和幂等实现。

- 针对锁定 Legacy，依规范处理 initialize、协商版本与能力、tools/list、tools/call、resources/list/read、prompts/list/get（实现哪些就声明哪些）；Streamable HTTP 为目标，若试点需旧 SSE 则独立 profile 验证。会话如果存在，必须绑定认证主体和服务，不能作为鉴权凭据；Modern 无会话则按其独立规范处理。
- MCP OAuth profile 使用对应 revision 的资源元数据、挑战、resource/audience 等要求。支持 DPoP/API Key 为明确企业 profile，未测试的通用 Host 不宣称兼容。禁止按工具描述、会话 ID 等授权。
- MCP 工具参数 schema 来自已审核 revision。写入的业务 requestId 如列为 Tool 入参，描述客户端稳定生成要求，角色/tenant/userId 不可控制；不支持稳定键则禁用写 Tool。
- 协议错误（非法消息、未知方法、认证、会话/版本等）按实际 MCP 规范处理；已执行 Tool 返回业务错误以该 revision 的正规错误表达（Legacy 可用 isError），不是所有业务失败都发 HTTP 500。异步能力用明确 create/status Tool 或受验证任务特性，避免发明 MCP 标准方法。
- REST 管理和运行 API 是平台契约，不等于 MCP。对业务端模型无关，不要求其实现 MCP。
- 提示词/第三方结果中的文本视为数据，绝不能指令 Runtime 提权、绕开审批或调用新能力。Tool descriptions 经审核，禁止在 prompt 中植入秘密。

Legacy Tool 示例，仅作为已认证会话/请求上下文中的业务参数示意，实际请求头、session 与 profile 由 SDK 决定：

```json
{"jsonrpc":"2.0","id":7,"method":"tools/call",
 "params":{"name":"itsm_ticket_create","arguments":{
   "requestId":"request-abc123","title":"VPN访问异常",
   "description":"用户已提交问题","priority":"NORMAL"}}}
```

### 7.3 会话隔离和分页

有状态 MCP 连接以租户、实例、应用、服务和委托主体生成不可逆隔离 ID。SDK 的 UserID 显式设置并绑定会话。Bearer、DPoP、API Key 各自鉴别后构造相同上下文。每个请求再次校验，连接断开和 SSE 重连均不能绕过停用。无状态配置不接受历史会话作为身份。

仅共享不可变发布元数据。主体可见目录默认不跨请求缓存。若启用，键包含租户、主体、应用、服务、发布、委托、scope 摘要、策略与组织版本、过滤条件和游标。签名游标绑定这些字段及期限，权利变化返回 CURSOR_STALE 并要求从第一页开始。先按权限过滤再分页，避免泄露不可见总数。命中缓存也需重新核验有效状态。参考 S08、S09。

### 7.4 统一内部结果

```json
{
  "invocationId":"inv-001","traceId":"trace-001",
  "status":"SUCCEEDED","code":"OK",
  "data":{"ticketId":"IT-1001","status":"OPEN"},
  "businessReceipt":"IT-1001","releaseVersion":"1.0.0"
}
```

待审批返回 PENDING_APPROVAL 和 invocationId（不含审批人隐私）；UNKNOWN 返回业务结果未知说明和查询方式，不输出假成功。敏感数据裁剪后才返回；大结果允许受控短期对象引用，下载再次校验权限和过期。

## 8. 数据库及事务设计

### 8.1 表清单（PostgreSQL 17 逻辑 schema）

所有租户实体包含 tenant_id；外键可用 (tenant_id,id) 防跨租户引用（分片等场景需等价应用+数据库约束）。时间 TIMESTAMPTZ，连接时区统一 UTC；JSONB 用于版本化 schema/映射/条件，不替代经常查询的列。内部实体 ID 统一用 UUID，外部身份标识按原值保留。审计/调用按租户+时间分页并按规模归档。

| 表 | 主要列 | 关键唯一约束 / 索引 |
|---|---|---|
| eac_tenant | id, code, status, policy_epoch | unique(code) |
| eac_system | tenant_id,id,code,name,owner_org,status | unique(tenant_id,code) |
| eac_system_instance | tenant_id,id,system_id,env,network_zone,status | (tenant_id,system_id,env) |
| eac_endpoint | tenant_id,id,host,port,scheme,path_policy,zone,approved_status | tenant/zone/status |
| eac_connector_template | id,code,version,config_schema,plugin_digest,status | unique(code,version)；平台 template |
| eac_connector | tenant_id,id,system_instance_id,template_id,code,status,version | unique(tenant_id,code) |
| eac_connector_rev | tenant_id,id,connector_id,revision,endpoint_id,auth_profile_id,config_json,hash | unique(tenant_id,connector_id,revision) |
| eac_operation | tenant_id,id,code,system_id,status,version | unique(tenant_id,code) |
| eac_operation_rev | tenant_id,id,operation_id,revision,connector_rev_id,input_schema,output_schema,mapping_json,risk,idempotency_mode,hash | unique(tenant,operation,revision) |
| eac_capability | tenant_id,id,code,kind,status,version | unique(tenant,code) |
| eac_capability_rev | tenant_id,id,capability_id,revision,operation_rev_id,tool_name,description,schema_json,hash | unique(tenant,capability,revision) |
| eac_service | tenant_id,id,slug,active_release_id,status,version | unique(tenant,slug) |
| eac_release | tenant_id,id,service_id,release_version,manifest_hash,profile,status,created_by,approved_by | unique(tenant,service,release_version) |
| eac_release_item | tenant_id,id,release_id,capability_rev_id,public_name | unique(tenant,release,kind/public_name 对应约束) |
| eac_subject | tenant_id,id,instance_ref,owner_ref,type,status,epoch | unique(tenant_id,instance_ref)，服务主体也分配稳定标识 |
| eac_identity_binding | tenant_id,id,subject_id,system_instance_id,mode,business_principal_ref,connection_id,scope_json,status,version | unique(tenant,subject,system_instance,mode,映射标识) |
| eac_grant | tenant_id,id,subject/group,resource_id,action,condition_json,effect,valid_from,expires_at,status,version | (tenant,subject,resource,action,status) |
| eac_invocation | tenant_id,id,subject_id,delegator_ref,release_item_id,operation_code,status,request_hash,decision_id,trace_id,business_request_id,receipt,result_ref,error_code,version | unique tenant+business request ID；tenant+status+created_at；tenant+subject+created_at |
| eac_idempotency | tenant_id,subject_id,capability_id,key_hash,request_hash,invocation_id,expires_at | unique(tenant,subject,capability,key_hash) |
| eac_approval | tenant_id,id,invocation_id,digest,status,assignee_role,approved_by,expires_at,version | unique(tenant,invocation_id)（单级 MVP/P2） |
| eac_job | tenant_id,id,invocation_id,state,attempt,next_run_at,lease_owner,lease_until,fencing_token,version | unique(tenant,invocation_id)；state,next_run_at |
| eac_audit_event | tenant_id,id,actor_ref,resource_ref,event_type,decision,reason_code,trace_id,payload_redacted,created_at | (tenant,created_at,id)，(tenant,trace_id) |
| eac_outbox | tenant_id,event_id,aggregate_type,aggregate_id,aggregate_version,payload_json,status,attempt,next_retry_at | unique(event_id)；(status,next_retry_at) |
| eac_inbox | consumer_id,event_id,processed_at | unique(consumer_id,event_id) |
| eac_worker | tenant_id,id,zone,instance_ref,capabilities,status,last_seen,epoch | tenant+zone+status |

#### 内置身份表补充

以下业务表均包含 tenant_id、id、状态、创建时间和版本。外键同时包含租户，所有外部标识精确匹配。Subject 保存实例主体，认证来源的多条映射放在联邦表。API Key 主体无需伪造外部账号。

| 表 | 特有字段 | 约束 |
|---|---|---|
| eac_agent | code, owner_ref, platform_ref, epoch | 租户内 code 唯一，停用影响所有实例 |
| eac_app | code, audience, resource_uri, auth_profile, epoch | 同租户资源 URI 唯一，修改认证要求需重审 |
| eac_instance | agent_id, subject_id, install_ref, epoch | 同租户 subject_id 唯一，安装标识不可转让 |
| eac_app_binding | app_id, subject_id, scope_ceiling, expires_at | 租户、应用、主体唯一，能力 grant 需另发 |
| eac_issuer | issuer, jwks_ref, allowed_algs, provider_ref | 每租户 issuer 唯一，禁用后拒绝关联令牌 |
| eac_federated_identity | issuer_id, external_sub, client_ref, subject_id | 同租户前三列非空且组合唯一，禁止同名自动绑定 |
| eac_credential | instance_id, kind, public_id, verifier, key_version, jkt, epoch, expires_at | public_id 唯一，公钥模式只存公钥材料与指纹 |
| eac_enrollment | instance_id, app_id, invite_digest, challenge_hash, expires_at, consumed_at | 邀请摘要唯一，消费采用条件更新 |
| eac_delegation | user_ref, subject_id, app_id, constraints, expires_at, epoch | 检索按租户、主体、应用及有效期 |
| eac_provision_task | enrollment_id, provider_ref, external_ref, attempt, next_retry_at | 同注册和提供方仅一项开通任务 |

release_item 按种类及名称或规范化 URI 做唯一约束。调用账本另存 app_id、instance_id、credential_id、绑定和策略版本、审批摘要与授权期限。以下 DDL 仅展示核心并发约束。

#### 门户、凭证与配置同步

统一使用租户内复合外键和乐观版本号。以下表均含 tenant_id 和 id，唯一约束默认包含租户。

| 表 | 核心字段 | 唯一约束或检查 |
|---|---|---|
| eac_platform | code, issuer_id, org_ref, owner_ref, status | code 唯一，Agent 引用平台 ID |
| eac_org_share | agent_id, org_ref, visibility, epoch | agent_id + org_ref，禁止跨租户 |
| eac_auth_profile | provider, environment, allowed_scopes, endpoint_ref, client_secret_ref | 提供方和环境固定，版本不可原地扩大 |
| eac_connection | profile_id, system_instance_id, principal_ref, scope_hash, secret_ref, status, version, refresh_fence, lease_until | 按绑定 ID 精确选择，环境需一致 |
| eac_credential_use | invocation_id, connection_id, permit_hash, fence, outcome, expires_at | permit_hash 唯一，记录实际使用而非原值 |
| eac_subscription | app_id, subject_id, service_id, grant_digest, workflow_ref, expires_at, status, version | 来源与外部流程号唯一，grant.source_id 指向订阅 |
| eac_gateway_sync | gateway_id, service_id, revision_id, desired_hash, observed_hash, state | 网关 + 服务 + 修订唯一 |
| eac_import_finding | import_id, operation_ref, field_path, rule, severity, disposition | 仅存脱敏位置与规则，不存命中的敏感值 |

业务账号映射通过 connection_id 选择受管连接。旧 secret_ref 迁移为受管连接后关闭运行面直读。eac_invocation 增加 platform_id、connection_id 和授权版本。eac_approval 只处理业务调用，订阅和版本审核分别用各自的状态与事件流。

### 8.2 DDL 关键示例（节选，不是完整迁移）

```sql
CREATE TABLE eac_invocation (
  tenant_id UUID NOT NULL,
  id UUID NOT NULL,
  subject_id UUID NOT NULL,
  release_item_id UUID NOT NULL,
  status VARCHAR(32) NOT NULL,
  request_hash BYTEA NOT NULL CHECK (octet_length(request_hash) = 32),
  business_request_id VARCHAR(100) COLLATE "C" NOT NULL,
  trace_id VARCHAR(64) NOT NULL,
  business_receipt VARCHAR(256),
  error_code VARCHAR(64),
  version BIGINT NOT NULL DEFAULT 0,
  created_at TIMESTAMPTZ NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL,
  PRIMARY KEY (tenant_id,id),
  CONSTRAINT uk_inv_business UNIQUE (tenant_id,business_request_id),
  UNIQUE (tenant_id,subject_id,id)
);
CREATE INDEX idx_inv_state_time ON eac_invocation (tenant_id,status,created_at,id);
CREATE INDEX idx_inv_subject_time ON eac_invocation (tenant_id,subject_id,created_at,id);

CREATE TABLE eac_idempotency (
  tenant_id UUID NOT NULL,
  subject_id UUID NOT NULL,
  capability_id UUID NOT NULL,
  key_hash BYTEA NOT NULL CHECK (octet_length(key_hash) = 32),
  request_hash BYTEA NOT NULL CHECK (octet_length(request_hash) = 32),
  invocation_id UUID NOT NULL,
  expires_at TIMESTAMPTZ NOT NULL,
  PRIMARY KEY (tenant_id,subject_id,capability_id,key_hash),
  CONSTRAINT fk_idem_inv FOREIGN KEY (tenant_id,subject_id,invocation_id)
     REFERENCES eac_invocation (tenant_id,subject_id,id)
);
CREATE INDEX idx_idem_expiry ON eac_idempotency (expires_at);
```

并发：先查唯一键；新事务插 invocation 与幂等记录，冲突回滚本次新 invocation，再读取胜出记录并比对 hash。任务或待审批记录在同一事务写入，提交后才通知执行器；对 key hash 与 request hash 使用确定性规范化 JSON 和 SHA-256（低熵敏感输入 hash 仍非匿名，控制访问/必要时 keyed digest）。数据库不保留明文 Token/密码/私钥；长且敏感输入如审批/异步确需持久化，使用加密 envelope+最小字段+TTL。日志和 WORM 审计不含这些原文。

#### PostgreSQL 事务实现

- Go 使用 pgx/v5 与受限连接池。默认 READ COMMITTED，涉及版本的更新使用条件和 RETURNING。按租户在事务中设置局部上下文，禁止连接复用泄漏。租户过滤与复合外键为必需项，行级安全可作补充。在线账号不拥有表、不持有迁移或跨租户特权。
- 写入先创建候选 invocation，再插入幂等记录。唯一键冲突时整笔回滚，在新事务按租户、主体、能力和键读取胜出记录并核对请求摘要。只有对应幂等约束冲突走重复请求分支，其他约束错误单独处理。发生序列化冲突或死锁时仅重试尚未产生外部副作用的本地事务。
- Worker 只对 READY 且到期、租户和区域匹配的任务使用 FOR UPDATE SKIP LOCKED。按 next_run_at、id 排序，小批领取并递增 fencing_token，提交后才发网络请求。该语义不用于授权或余额查询。租约超时的写任务先对账。
- 授权、审批、幂等、撤销和执行前校验均走当前可写主库。只读副本用于可容忍延迟的报表。根据总连接数限制各副本池大小，监控连接等待、锁冲突、WAL 归档延迟和长事务。

### 8.3 事务与缓存

| 用例 | 原子范围 | 副作用 |
|---|---|---|
| 发布 | release/items、active pointer CAS、audit、outbox | 提交后通知 RP |
| 授权撤销 | grant/subject/binding 状态、epoch、audit、outbox | RP 清缓存并在实际调用再核验 |
| 调用预约 | invocation、idempotency、job/approval、audit | 事务提交后分发 |
| 审批决策 | approval CAS、invocation 转 QUEUED、audit、outbox | 后续执行重校验 |
| 执行回执 | job fencing 校验、invocation 状态、audit、outbox | 查询 result/ref 通知 |
| 外部业务 | 不在本地事务内 | 通过幂等和对账处理不确定性 |

所有列表游标/分页，最大 pageSize 建议 100。按租户和稳定时间/id排序，避免全表拉取。Redis 用配额、短缓存、必要的 DPoP jti 防重放；故障时安全关键请求拒绝（不能缺重放检测而放行），非安全目录读按权威源回源。目录键与游标按第 7.3 节隔离。不得每次请求重建 HTTP client/连接池或解析全量 schema。

## 9. 管理与运行 API

### 9.1 接入与会话

服务基址来自已批准的部署配置。管理端和机器端使用不同的受众及网关路由。注册端点只接受一次性邀请或挑战证明，不允许访问管理端能力。控制面以租户和对象级权限约束所有写请求。身份写入需记录操作者、旧版本、新版本、原因和 traceId。

### 9.2 路径与调用示例

路径示例，OpenAPI 在工程中维护并生成类型；tenant 从可信身份解析，若管理 URL 含 tenantId 也须校验权限。统一响应 code/message/traceId/data；分页 items、nextCursor；错误独立格式。管理修改使用 If-Match/expectedVersion，避免覆盖。查询与执行接口分别路由鉴别。

| Method | Endpoint | 用途 / P |
|---|---|---|
| GET/POST | /admin/v1/systems | 系统列表/创建 P1 |
| GET/PATCH | /admin/v1/systems/{id} | 系统详情、停用 P1 |
| GET/POST | /admin/v1/systems/{id}/instances | 环境实例 P1 |
| GET/POST | /admin/v1/connectors | 连接器列表/草稿 P1 |
| POST | /admin/v1/connectors/{id}/probe | 限定探测 P1 |
| POST | /admin/v1/connectors/{id}/revisions | 创建修订 P1 |
| POST | /admin/v1/imports/openapi | 安全导入候选 P2 |
| GET/POST | /admin/v1/operations | 操作 P1 |
| POST | /admin/v1/operations/{id}/revisions | 操作修订 P1 |
| GET/POST | /admin/v1/capabilities | 能力登记 P1 |
| POST | /admin/v1/capabilities/{id}/validate | schema/示例校验 P1 |
| GET/POST | /admin/v1/services | MCP/REST 服务 P1 |
| POST | /admin/v1/services/{id}/release-candidates | 候选版本 P1 |
| POST | /admin/v1/release-candidates/{id}/submit | 提交审核 P1 |
| POST | /admin/v1/release-candidates/{id}/decisions | 审核 P1 |
| POST | /admin/v1/services/{id}/activate | 原子激活/回滚 P1 |
| POST | /admin/v1/services/{id}/disable | 紧急停用 P1 |
| GET/POST | /admin/v1/subjects | 查询或登记受控服务主体，Agent 实例主体由 IAM 分配 P1 |
| GET/POST | /admin/v1/iam/agents | 查询、登记责任人及逻辑 Agent |
| POST | /admin/v1/iam/agents/{id}/instances | 创建实例并分配主体，重复安装标识返回冲突 |
| GET/POST | /admin/v1/iam/apps | 资源应用、受众及认证要求 |
| POST | /admin/v1/iam/apps/{id}/bindings | 应用绑定及权限上限 |
| POST | /admin/v1/iam/instances/{id}/invitations | 限时注册邀请，只返回一次 |
| POST | /enroll/v1/challenges | 凭邀请领取挑战，限速并防止枚举 |
| POST | /enroll/v1/completions | 校验签名和原子消费，返回开通任务号 |
| GET | /admin/v1/iam/provision-tasks/{id} | 查询开通结果及可修复原因 |
| POST | /admin/v1/iam/instances/{id}/api-keys | 受控签发独立密钥 |
| POST | /admin/v1/iam/credentials/{id}/rotate | 轮换密钥或发起新公钥验证 |
| POST | /admin/v1/iam/credentials/{id}/revoke | 吊销凭证，清理缓存并审计 |
| POST | /admin/v1/iam/instances/{id}/suspend | 紧急停用，需要原因与二次确认 |
| POST | /admin/v1/iam/agents/{id}/suspend | 冻结全部实例，记录影响范围 |
| POST | /admin/v1/iam/apps/{id}/disable | 禁止该应用下的访问 |
| GET/POST | /admin/v1/iam/delegations | 登记或查询有凭据支持的委托 |
| POST | /admin/v1/iam/delegations/{id}/revoke | 撤销委托并失效关联任务 |
| POST | /admin/v1/subjects/{id}/bindings | 业务身份映射 P1 |
| GET/POST | /admin/v1/grants | 细粒度授权 P1 |
| POST | /admin/v1/grants/{id}/revoke | 撤权 P1 |
| GET | /admin/v1/approvals | 审批工作台 P2 |
| POST | /admin/v1/approvals/{id}/decisions | 审批 P2 |
| GET | /admin/v1/invocations | 运营查询 P1 |
| POST | /admin/v1/invocations/{id}/reconcile | 对账 P2 |
| GET | /admin/v1/audit-events | 审计检索 P1 |
| GET | /runtime/v1/services/{slug}/capabilities | 授权过滤目录 P1 |
| POST | /runtime/v1/services/{slug}/capabilities/{code}/invoke | 受控调用 P1 |
| GET | /runtime/v1/invocations/{id} | 本人/授权范围结果 P1 |
| POST | /runtime/v1/invocations/{id}/cancel | 未开始取消 P2 |
| profile | /mcp/{serviceSlug} | 依据 MCP profile 的 HTTP 协议入口 P1 |

### 9.3 新增接口

| 方法与路径 | 约束 | 结果 |
|---|---|---|
| POST /admin/v1/iam/platforms | 租户管理权限，核验受信来源 | platformId |
| PUT /admin/v1/iam/agents/{id}/shares/{orgId} | 同租户、显式可见性、版本 | orgEpoch |
| GET /portal/v1/services | 自然人会话，按可申请范围搜索 | 脱敏元数据和游标 |
| POST /portal/v1/subscriptions | subjectId、appId、serviceId、能力范围、理由、到期、请求键 | 202，subscriptionId |
| POST /admin/v1/subscriptions/{id}/decisions | 角色分离、版本、范围摘要 | 记录决定及激活状态 |
| POST /admin/v1/subscriptions/{id}/revoke | 校验来源与原因 | 撤回对应 grant |
| POST /portal/v1/sandbox/invocations | 仅测试环境与授权样例 | 独立测试调用号 |
| POST /admin/v1/auth-profiles | 受控端点、授权类型与密钥引用 | 认证配置版本 |
| POST /portal/v1/connections | 会话与目标业务账号匹配 | connectionId 和受控授权跳转 |
| GET /oauth/callback/{provider} | 校验一次性 state，禁止记录查询串 | 服务端换码后重定向到无敏感参数页面 |
| POST /portal/v1/connections/{id}/revoke | 所有者或受权管理员，二次确认 | 本地立即停用，另报远端吊销状态 |
| GET /admin/v1/services/{id}/sync | 仅管理权限 | 期望与观测修订、失败原因 |

内部 Acquire 仅供执行器，禁止面向用户提供取密钥 API。连接需重新授权时返回 403 CONNECTION_REAUTH_REQUIRED，授权依赖故障返回 503，游标失效返回 409。上述错误仅限尚未出站，已发出的写入结果不明按 UNKNOWN 处理。

### 9.4 业务调用和错误

REST 业务请求（授权头由客户端安全注入）：

```http
POST /runtime/v1/services/itsm/capabilities/itsm.ticket.create/invoke
Authorization: Bearer <access_token>
Idempotency-Key: req-abc123
Content-Type: application/json

{"input":{"title":"VPN连接异常","description":"请求处理","priority":"NORMAL"}}
```

MCP 能力 Tool 与 REST capability code 最终映射同 InvocationApplicationService，禁止 REST 与 MCP 两套授权和幂等。REST 示例是兼容 Bearer profile；DPoP profile 使用对应授权方式与 proof，不能仅替换 header 名称即宣称 DPoP。

| HTTP | code | 意义/行为 |
|---|---|---|
| 400 | INVALID_ARGUMENT | schema/映射不合法，不调用后端 |
| 401 | AUTH_REQUIRED / INVALID_CREDENTIAL | 鉴别失败，标准挑战按 profile |
| 403 | ACCESS_DENIED / BINDING_REQUIRED | 授权拒绝，不泄漏目标密钥或范围 |
| 404 | NOT_FOUND | 不存在/不应暴露的资源 |
| 409 | VERSION_CONFLICT / IDEMPOTENCY_CONFLICT | 版本或相同 key 不同输入 |
| 429 | QUOTA_EXCEEDED | 限流，Retry-After 在适用时给出 |
| 202 | PENDING_APPROVAL / QUEUED / UNKNOWN | 已接收、尚非成功，查询 invocation |
| 503 | POLICY_UNAVAILABLE / CONNECTOR_UNAVAILABLE | 安全失败关闭、无盲重试 |
| 502/504 | DOWNSTREAM_FAILURE / TIMEOUT | 仅确定未执行或只读时可认定失败；写入不确定转 UNKNOWN |

错误信息对外简洁，内部记录 reason code；不回传堆栈、原业务 token 或未授权敏感原文。业务失败也保留 invocation 状态，历史查询不绕过 tenant、subject 和数据范围。

### 9.5 身份事件契约

同一身份聚合按 version 递增。消费者在本地事务登记 eventId、更新失效标记，再确认消息。收到较旧版本时跳过状态写入，版本不连续时直接回读主库。发现缺口后、完成回读前不得接受依赖旧状态的敏感请求。以下示例中的 ID 为展示用短码。

```json
{
  "schemaVersion": 1,
  "eventId": "evt-0042",
  "type": "iam.instance.suspended",
  "tenantId": "t-001",
  "aggregateId": "inst-017",
  "version": 42,
  "reasonCode": "ADMIN_SUSPEND",
  "traceId": "trace-001"
}
```

各实例运行缓存按 tenantId 和 aggregateId 失效。任务调度器将关联的未执行任务标为待复核，执行时若仍不具备授权则转 DENIED。禁止在事件中携带原始凭证、邀请、私钥或业务正文。

## 10. 管理前端设计

Vue3 TS，页面与用例分层，API 生成类型，路由只做体验级过滤（后端仍强制校验）。国际化 zh-CN/en-US，操作码、协议字段不翻译。状态和空态解释明确，审批/发布对话展示差异、影响及版本。

| 模块/路由 | 页面组件 | 关键交互 |
|---|---|---|
| /dashboard | HealthSummary / PendingList / Trends | 近期调用、成功/未知/失败、待审批、运行健康 |
| /systems | SystemList / InstanceEditor / NetworkZone | 资产、环境、负责人、禁用确认 |
| /connectors | TemplateCatalog / ConnectorEditor / ProbeReport | 按模板配置，secret 仅引用、连接测试/失败定位 |
| /operations | OperationList / SchemaEditor / MappingEditor / TestPanel | 风险、幂等、样例、Mock/授权测试、修订 |
| /capabilities | CapabilityEditor / Preview | Tool/Resource/Prompt、目录预览和授权可见性 |
| /services | ServiceDetail / ReleaseDiff / ReleaseTimeline | 审核、激活、版本历史、回滚、停用 |
| /subjects | AgentRegistry / SubjectDetail / BindingEditor | 注册来源、实例、凭证状态、业务映射 |
| /grants | GrantEditor / PolicyPreview | 当前/计划授权差异、有效期、数据范围、模拟（不授予权限） |
| /approvals | ApprovalInbox / ApprovalDetail | 精确内容摘要、风险、审批决定及原因 |
| /invocations | InvocationList / InvocationTimeline / ReconcilePanel | 状态时序、策略/发布/回执/Trace、对账 |
| /audit | AuditSearch / ExportJob | 角色限制、脱敏、日期与主体筛选、导出审计 |
| /settings | IdentityProvider / SecretProvider / Config | 管理受控配置、健康、版本 |

表格必须服务器分页与筛选，禁止全量加载；显示 UNKNOWN 与 PENDING_APPROVAL，不用成功/失败二元图吞掉不确定状态；凭证一次展示由 IAM 实现或受控兼容流程，前端不保存 secret 至 localStorage；敏感授权/回滚需确认、服务端再次检查。审批人员不得查看非必要业务内容。

### 10.1 终端与消息约束

- 身份中心按 Agent → 实例 → 凭证与应用展示。开通中、失败、已停用、已过期明确区分。凭证页仅展示摘要和有效期，注册邀请和 API Key 首次签发窗口不可回看。停用前预览关联服务、待审批和排队任务数。
- 移动 Web 提供 /m/inbox、/m/approvals/{id}、/m/invocations/{id}、/m/alerts、/m/agents/{id}。深链只含不透明对象 ID，打开后重新鉴权取数。离线时禁用批准和紧急停用，恢复后先查状态。切换租户和退出时清除内存与离线缓存。
- 审批 POST 发送 decision、digest、reason，并带 If-Match。服务端从会话取审批人，验证二次认证、角色与职责分离。相同决定重复到达最多一次状态转移。版本冲突返回 409 并刷新，不自动接受新内容。
- TypeScript 共享包只含 DTO、校验、文案和接口客户端。Node 文件、私钥逻辑留在服务端适配包。Android/iOS 选配使用 Ionic Vue、Capacitor、安全存储和系统通知。严禁用推送直接触发批准。
- PC 开发者中心按服务提供地址、认证配置、授权范围、API 示例和兼容矩阵。Go、Python、Java 与 TypeScript 共测大整数、时间、空值、错误、超时、幂等和规范化 JSON 摘要。

### 10.2 从门户到运行审计

门户 /portal/services 显示可申请、审批中、已授权、即将到期和已停用。/portal/connections 区分授权失效与业务拒绝。管理员 /gateway-sync 展示期望和实际摘要，/import-review 并列上游原文、展示版本及变更字段。接入包仅包含地址、认证模式、scope 与占位符。导出和沙箱运行分别审计。

审计链按 traceId 与 invocationId 关联 platformId、agentId、instanceId、appId、delegatorRef、subscriptionId、grantId、decisionId、审批号、connectionId、业务账号脱敏引用、发布修订与业务回执。未进入调用流程的订阅和身份事件保留独立关联号。新增告警包括连续刷新失败、授权连接即将失效、配置漂移、拒绝率异常及撤权传播延迟。只接收已认证的外部签发事件，无法获取时显示未接入，不伪造令牌签发记录。

## 11. 安全、审计、部署与性能

### 11.1 信任边界与威胁测试

| 威胁 | 控制 | 必测 |
|---|---|---|
| 身份伪造/重放 | 签名/aud/issuer/PoP/过期/撤权 | 错 key、jti 重放、恶意转发头、换 Agent Token |
| 越权/越租户 | 架构租户条件、复合约束、PEP、业务 ACL | 目录、调用、历史、审批、导出均越权拒绝 |
| SSRF/网络横移 | endpoint/zone allowlist、DNS 重校验、阻重定向 | 云元数据、禁止内网、跳转、DNS 变化 |
| Prompt/Schema 注入 | 数据与指令分离、受控 schema、审核 | 工具描述要求提权、返回内容要求执行额外任务 |
| 密钥泄漏 | provider、轮换、红线日志脱敏 | UI/API/日志/trace/导出/队列/错误 |
| 重复写入 | 幂等键+业务 request ID、事务、对账 | 并发同键/不同参数、崩溃、超时 |
| 发布竞态 | immutable revision、CAS、实时停用与撤权 | 请求跨版本、事件乱序、缓存滞后 |
| 审批绕过 | digest、角色分离、过期及重校验 | 修改输入、旧版本、撤权、自审、重放 |
| Worker 冒充 | mTLS、任务签名、zone、deadline、fencing | 跨区领单、旧签名、断连、伪回执 |
| 审计篡改/过度留存 | append-only 权限、异地归档/可选 WORM、保留策略 | 删除隔离、审计导出权限、敏感脱敏 |

### 11.2 审计/可观测

审计事件 type：SUBJECT_BIND, CREDENTIAL_REF_CHANGED, GRANT_CHANGE/REVOKE, CONNECTOR_PROBE, RELEASE_APPROVE/ACTIVATE, AUTH_DENIED, INVOCATION_ACCEPTED, BUSINESS_DISPATCHED, INVOCATION_STATE, APPROVAL_DECIDED, RECONCILE, EXPORT 等。关联 tenant/actor/delegator/subject/operation/release/decision/trace/event time，输出 result 摘要、业务回执、错误码。只保留白名单字段，不默认保存原始参数/响应；高敏内容独立加密与保留。审计员有必要元数据而非自动拥有全部业务内容；导出也审计。保留建议审计默认 180 天、普通结果 7 天；按企业合规、敏感程度配置，备份有一致生命周期。

Prometheus 指标建议：
- eac_invocations_total{profile,operation_class,outcome}，eac_invocation_duration_seconds；
- eac_policy_decisions_total{effect,reason_class}，eac_policy_duration_seconds；
- eac_connector_duration_seconds{connector_type,outcome}，eac_connector_pool_inflight；
- eac_jobs_pending、eac_job_oldest_age_seconds、eac_unknown_invocations；
- eac_outbox_lag_seconds、eac_release_propagation_seconds、eac_identity_verification_failures_total、eac_worker_heartbeat_age。

标签低基数，不能 subjectId、invocationId、任意 tool 名作为大规模 metric label；Trace 使用 traceId，遵循 OTel，脱敏并按比例采样（安全审计独立）。报警：UNKNOWN 增多、任务积压、认证失败异常、后端超时、撤权传播滞后、审计写失败、DB/缓存/worker 断连。

### 11.3 部署结构（建议）

```text
HTTPS LB/Reverse Proxy
  /admin -> control-api (2 pods, production)
  /mcp   -> runtime (3 pods)
  /runtime -> runtime
        |-- embedded IAM -> Casdoor (TLS)
        |-- PostgreSQL primary + standby + WAL archive (private)
        |-- redis (ACL/TLS when distributed/private network)
        |-- local connector-worker (pool)
        |-- zone workers (authenticated outbound channel, P3)
        |-- secret provider (TLS)
        '-- OTel collector -> Prometheus/Grafana/audit storage
```

开发 Compose 仅内网/localhost，默认不提供可用于生产的密码，不默认公开管理面。生产 TLS、最小网络策略、DB 单独账号（迁移/运行/审计分权）、Pod 非 root、只读文件系统、密钥注入；敏感环境禁调试远程执行；健康检查分 liveness（进程）/readiness（必要依赖）且不泄漏配置。启动 migration 独立 job；升级先备份、兼容迁移、灰度协议测试、回滚应用版本，破坏性 SQL 后移；回滚不能自动回退已成功业务动作。

### 11.4 性能策略与目标

- 基准：3 RP 副本，建议单副本 4 vCPU/8 GiB，PostgreSQL/Redis 独立资源，Mock 后端固定延迟 20ms 与 2 KB 结果；预热 5min、稳态 30min、300 RPS（只读），记录 P50/P95/P99、实际吞吐、失效率、GC、连接池、CPU/RAM。平台附加 p95 ≤100ms 需通过 trace 阶段分布直接测量，而非简单相减端到端分位数。真实后端另测。
- 根据实际容量运行 1→3→N 副本压测；并行测 1000 个 Agent/1000 个已发布能力下目录分页与权限过滤，验证 DB 查询计划，不用全量排序。
- 超时预算、bulkhead、bounded queue、后端 circuit breaker，租户/Agent/工具/连接器多级限流；不得无界队列或无限重试。
- 连接池与 schema validator 按版本缓存，出站按后端定并发；业务长任务与 MCP/REST handler 隔离。
- 性能/HA 指标是设计目标；必须产出可重放压测脚本真实结果。

## 12. 测试矩阵与交付门禁

| ID | 测试 | 可验证结果 | 阶段 |
|---|---|---|---|
| TC-01 | 两 Agent/同平台不同凭证 | A 可调用 A 授权，B 拒绝；审计主体对应 | P0/P1 |
| TC-02 | MCP 真实 Host 联调 | 协议版本、操作目录、执行；未声明能力不可用 | P0/P1 |
| TC-03 | 错 issuer/aud、过期、DPoP 重放 | 拒绝且无业务出站（依 profile） | P0/P2 |
| TC-04 | 隐藏/未发布/禁用能力直调 | 后端拒绝，不能依赖前端隐藏 | P1 |
| TC-05 | 跨租户 system/release/grant/invocation | 访问拒绝且无泄漏 | P1 |
| TC-06 | 业务范围、参数注入 | projectId/requester 不可覆盖，响应字段过滤 | P1 |
| TC-07 | 恶意 endpoint/redirect/ref | 无非批准出站、静态导入受限 | P1/P2 |
| TC-08 | 相同幂等键 50 并发 | 相同 invocation、业务只一次；参数变更 409 | P1 |
| TC-09 | 发布、并发更新、回滚 | 快照一致、CAS、禁用与撤销不恢复 | P1 |
| TC-10 | 审批后撤权/编辑/过期 | 无业务操作；拒绝/重新审批 | P2 |
| TC-11 | 业务写超时、worker crash | UNKNOWN 后对账；最终无盲重试 | P2 |
| TC-12 | 故障恢复、outbox 重复和乱序 | 状态不回退，重复无副作用 | P2 |
| TC-13 | zone/worker/回执伪造 | 无跨区调用/伪结果 | P3 |
| TC-14 | 密钥/日志/导出 | 不出现 secret；越权导出拒绝 | P1/P4 |
| TC-15 | DB/Redis/身份内省 故障 | 安全失败关闭、无危险降级 | P1/P2 |
| TC-16 | 容量与 HA/恢复 | 压测报告、RPO/RTO 演练、撤权传播观测 | P4 |

测试分层：领域单测、JSON Schema/映射/策略契约、Testcontainers 集成 PostgreSQL/Redis、Mock 业务服务、自托管 Casdoor 实例、内置 IAM 与业务测试系统 E2E、官方 MCP conformance、真实 Host 矩阵、渗透/依赖扫描/SBOM、部署和升级验证。CI 阻止关键安全用例失败；交付产物包含代码、迁移、OpenAPI、构建锁、测试日志、镜像 digest、部署/升级/备份运维手册和已知限制。

### 12.1 新增联调与故障注入

| 用例 | 操作 | 断言 |
|---|---|---|
| TC-17 | 并发提交同一个注册挑战 | 仅一个开通任务，其他请求拒绝，不创建重复客户端 |
| TC-18 | 提供方已开通，本地写入失败 | 实例不可调用，对账后准确绑定原客户端 |
| TC-19 | 轮换、紧急吊销、缓存事件丢失 | 正常轮换按窗口生效。紧急吊销后旧凭证和待执行请求被拒绝 |
| TC-20 | 同名不同 issuer、错误受众、管理令牌调用工具 | 无隐式关联和业务出站，拒绝理由可审计 |
| TC-21 | 手机审批双击、离线重连、过期深链、切换租户 | 最多一次状态变化，不显示其他租户内容 |
| TC-22 | REST 与 MCP 使用同一主体、能力、请求键 | 同一调用号。异参冲突。不同委托或应用不得获取旧结果 |
| TC-23 | 从备份恢复后回放旧凭证和未决任务 | 先同步撤权及核对在途写，再开放执行。旧任务不可直接重投 |
| TC-24 | 开启手机安装包或替换 Worker 语言实现 | 分平台验证签名、升级和安全存储，Worker 通过同一任务及回执契约 |

### 12.2 开源设计适配回归

| 技术用例 | 功能 | 故障或操作 | 预期断言 | 源码依据 |
|---|---|---|---|---|
| TC-25 | ORG-01 | 将同一 Agent 共享给两个部门，再取消一个部门 | 另一部门仍可见，取消方失去共享视图，无人自动取得调用权 | S02、S14 |
| TC-26 | BRK-01 | 两个独立 Agent 访问同一工具，切换业务账号并核查日志 | 目标收到正确账号，授权链可追溯，返回体、队列及日志无原始凭证 | S07、S12 |
| TC-27 | BRK-02 | 并发刷新中撤销连接，再返回旧刷新结果 | 迟到结果不能恢复连接。远端撤销未确认时本地继续阻断 | S06、S12 |
| TC-28 | PRT-01 | 搜索尚未授权的服务并尝试直接调用 | 只见允许公开的摘要，不能执行，接入包无秘密 | S03、S08 |
| TC-29 | PRT-02 | 两次回调同一批准，发布新增工具后撤订 | 只生成一份来源授权，新增工具未获权，撤订不影响其他来源 | S03 |
| TC-30 | PRT-03 | 在沙箱引用生产连接及替换目标地址 | 全部拒绝，生产端无请求，保留脱敏证据 | S04、S05 |
| TC-31 | IMP-01 | 导入含模拟凭证扩展、重名操作和复杂数组的文档 | 不输出秘密，不覆盖原能力，未解决的问题阻断发布 | S05 |
| TC-32 | FED-01 | 保持显示名不变，修改上游描述和出站目标 | 触发复审，危险修订隔离，不能自动生效 | S01 |
| TC-33 | GAT-01 | 候选只同步到一半时尝试调用，再紧急停用 | 候选不提供服务，原版在停用前可用，停用后全部入口拒绝 | S01、S04 |
| TC-34 | POL-08 | 模拟无规则、关系过期、条件超时、允许与拒绝冲突 | 无显式授权或必要判断不可用时拒绝，审计可查版本和原因 | S08、S10、S11 |
| TC-35 | RUN-12 | 交换会话和游标，撤权后使用旧分页结果直调 | 拒绝错误身份与旧权限，不泄露其他主体目录 | S08、S09 |
| TC-36 | AUD-06 | 模拟工单已受理但回执中断并重新投递 | 只产生一条业务记录，先显示待对账，最终能查到业务账号及单号 | S13、S15 |

### 私有部署回归

| 技术用例 | 验收场景 | 故障或操作 | 预期断言 | 范围 |
|---|---|---|---|---|
| TC-37 | AT-30 | 空卷启动、重复初始化和重启 | 连接两库、Redis、发现与机器令牌验证成功，凭证不重置 | Compose |
| TC-38 | AT-31 | 令牌改受众、错秘密、未绑定、跨租户 | 分别验证签发方拒绝与资源端拒绝，业务侧零出站 | IAM |
| TC-39 | AT-32 | 切签名密钥、断开公网及身份服务 | 内网独立可用，身份服务故障时无弱认证回退 | IAM |
| TC-40 | AT-33 | 恢复两库并重放撤权 | 旧绑定保持冻结，未决工单不重复创建 | 恢复 |

## 13. 运行与恢复手册要点

### 本地 Compose 验证

从 jhzhfree/eac 仓库根目录执行。Docker Compose v2 需要支持 --wait。宿主机需有 Python 3，Go 测试通过容器运行。

```sh
cd deploy/compose
python3 init.py
sh check.sh
docker compose ps
docker compose down
```

项目名 eac-local。postgres 使用 business 卷，identity-db 使用 identity 卷并仅连接 idp 内网。Casdoor 在身份库健康后启动，宿主机只开放 127.0.0.1:19000。Redis 关闭持久化。verify 是一次性测试容器，使用容器网络访问 Casdoor 并独立核对外部 issuer。生成的 .env 与 .local/init_data.json 须和卷配套保存。禁止以重新生成文件代替数据库密码轮换。生产需拆分数据库管理和运行账号、取消探测应用、关闭公开注册、迁移至 TLS 和秘密管理服务。

### 生产恢复顺序

PostgreSQL 使用受控主备切换、基础备份和连续 WAL 归档。先隔离旧主，再验证复制、写入与撤权水位。EAC 与 Casdoor 分别加密备份，记录共同时间点、签名密钥版本及配置摘要。隔离恢复后比对客户端绑定、禁用清单、授权版本和未决调用。先补放撤销记录、清理缓存、失效旧会话，再执行正反向探测，最后恢复流量。逻辑导出不能单独提供连续时间点恢复。

1. 迁移前导出一致性备份、版本清单及密钥引用，校验恢复环境有解密权限。切换时暂停写入、排空任务，记录各分区最后确认的业务请求号。
2. 先恢复主库、身份映射和密钥访问，再核对提供方、撤权日志与归档。防重放状态丢失时等待旧证明窗口失效或强制换新挑战。完成前阻断相关认证方式。
3. 对 UNKNOWN 和租约失效的写任务按业务请求号查询。人工对账须保存证据与处理人。验证跨租户拒绝及测试工单后逐步恢复流量。
4. 审计建议保留 180 天，业务结果 7 天。幂等与未决记录独立保留，不能因结果到期释放仍可能重试的写入键。按客户分类策略执行归档、法律保留与删除。
5. 记录恢复点和实际停机时长，验证 RPO ≤15 分钟、RTO ≤2 小时。每轮演练保存部署摘要、故障时间、恢复步骤和业务核验结果。

## 14. 规范与版本管理

- [MCP 规范](https://modelcontextprotocol.io/specification) 与 [Go SDK](https://github.com/modelcontextprotocol/go-sdk)。按客户端选择并锁定具体协议版本。
- [OAuth 安全最佳实践](https://www.rfc-editor.org/rfc/rfc9700)、[DPoP](https://www.rfc-editor.org/rfc/rfc9449)、[PKCE](https://www.rfc-editor.org/rfc/rfc7636)、[JSON 规范化](https://www.rfc-editor.org/rfc/rfc8785)。
- [Casdoor OAuth](https://github.com/casdoor/casdoor/blob/v4.37.0/object/token_oauth.go)、[JWT 生成](https://github.com/casdoor/casdoor/blob/v4.37.0/object/token_jwt.go)、[PostgreSQL 持续归档](https://www.postgresql.org/docs/17/continuous-archiving.html) 与 [OpenTelemetry](https://opentelemetry.io/docs/)。记录镜像摘要、依赖清单、配置版本及安全例外。
