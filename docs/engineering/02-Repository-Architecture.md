# EAC 代码架构与仓库布局

**EAC-ENG-001 · 工程基线 1.0**　配套 EAC 产品设计 V2.3。适用于新建 EAC 工程和存量模块迁移。路径相对于 jhzhfree/eac。目录树为目标布局，已交付文件见仓库 README。

## 1. 架构决策

核心使用 Go 模块化单体，根目录一个 go.mod。控制、运行、执行共用领域代码，按启动角色装配。每个可发布 SDK 使用独立包和版本。前端用 Vue 3、TypeScript、Vite；移动 Web 共用前端工作区，安装包按需接入 Capacitor。Python 和 Rust 用作独立扩展，Java 保留兼容 SDK 和存量适配器。扩展通过版本化协议通信，不加载不受信代码进核心进程。

单仓优先，只有独立发布、不同访问权限或许可证要求才拆仓。初期只为已经落地的代码创建目录。领域包不得根据厂商品牌写条件分支。已确定的基础设施为 PostgreSQL 17 系列和 Redis。自托管 Casdoor 已由 [ADR-001](01-Identity-Selection.md) 决定。

## 2. 建议仓库树

```text
eac/
├── README.md                    产品边界、支持矩阵、开发入口
├── AGENTS.md                    自动化开发者约束
├── CONTRIBUTING.md              提交、评审、签署与测试
├── SECURITY.md                  非公开安全报告渠道
├── LICENSE                      权利人批准后加入
├── NOTICE                       适用的第三方声明
├── .github/                     CODEOWNERS、PR 模板、工作流
├── go.mod / go.sum              Go 核心版本和依赖校验
├── Makefile                     统一开发与 CI 命令
├── cmd/
│   ├── eac/                     control、runtime、worker、all
│   └── migrate/                 迁移及版本检查
├── internal/
│   ├── bootstrap/               依赖装配、启动、优雅停机
│   ├── platform/                平台、组织、租户与共享
│   ├── iam/                     主体、实例、注册、凭证与联合身份
│   ├── policy/                  授权、委托范围、绑定与决策
│   ├── catalog/                 系统、操作、能力、不可变修订
│   ├── gateway/                 协议入口配置与修订同步
│   ├── portal/                  申请、订阅、试调
│   ├── invocation/              调用、审批、任务、对账与幂等
│   ├── broker/                  业务连接和受限凭证句柄
│   ├── connector/               字段映射、出站策略、受控传输
│   ├── audit/                   审计事件、脱敏、查询与归档
│   ├── transport/               admin、rest、mcp、enroll、worker
│   ├── infra/                   pgx 连接池、Redis、OIDC、KMS、OTel
│   └── kernel/                  少量稳定 ID、时间、错误类别
├── contracts/
│   ├── openapi/                 管理、运行、门户和注册接口
│   ├── jsonschema/              能力和 Worker 消息
│   ├── events/                  事件版本和兼容规则
│   ├── mcp/                     协议版本、协商、工具样例
│   └── test-vectors/            各语言共同使用的正反例
├── db/migrations/               有序 SQL 和校验清单
├── web/
│   ├── apps/console/            PC 管理与门户
│   ├── apps/mobile/             手机 Web 和原生适配
│   └── packages/                api、auth、ui、i18n、共享用例
├── sdk/{go,typescript,python,java}/
├── extensions/{python-worker,rust-worker,camel-adapter}/
├── deploy/{compose,helm,offline}/
├── configs/examples/            无秘密的示例配置
├── tests/{contract,integration,e2e,security,load,recovery}/
├── tools/                       契约生成、依赖检查、交付工具
└── docs/{adr,architecture,api,runbooks,compatibility}/
```

Go 模块路径由实际仓库所有者确定。公开 Go SDK 不得依赖核心 internal 包。不同 go.mod 都必须单独执行验证，根模块的 go test ./... 不遍历嵌套模块。数据库迁移采用一个全局序列，文件名含模块名，例如 000042_invocation_add_request_hash.sql。部署前检查重复号和校验和。

## 3. 模块内部结构与依赖规则

以 invocation 为纵向切片，同一能力的业务、适配器和测试由同一模块维护。

```text
internal/invocation/
├── domain/                       状态、值对象、纯业务规则
│   ├── invocation.go
│   └── invocation_test.go
├── app/                          用例，调用方定义所需接口
│   ├── submit.go
│   ├── reconcile.go
│   └── ports.go
├── api/                          仅跨模块稳定类型和入口
└── adapter/
    ├── postgres/                 SQL 和持久化映射
    └── worker/                   分发及回执适配
```

| 来源 | 允许依赖 | 禁止依赖 |
|---|---|---|
| kernel | Go 标准库 | 业务模块、数据库、SDK、全局可变状态 |
| domain | 标准库纯计算类型、kernel | 网络、数据库、框架、另一个模块的实现 |
| api | kernel、标准库和模块自有边界类型 | app、adapter、厂商 SDK、数据表结构 |
| app | 本模块 domain/api、本地端口、经批准的其他模块 api | 具体数据库实现、HTTP Handler、供应商 DTO |
| adapter | 本模块 app/domain/api、infra、外部库 | 绕开用例调用别的模块仓储 |
| transport | api、协议库、必要的入站适配 | SQL、直接出站、权限规则或状态变更逻辑 |
| infra | 通用客户端与配置 | 业务表 SQL、决策、调用状态机 |
| bootstrap | 所有装配所需的实现 | 业务规则。其他模块不得反向依赖 bootstrap |

小模块不强制空分层。领域接口由使用方定义，跨模块仅导出必要方法。具体适配在 bootstrap 注入。禁止循环、全局服务定位器和不分责任的 common、utils 堆积。每次新增跨模块依赖须说明数据所有者和失败语义。CI 从 go list -json ./... 读取直接 Imports，按包路径逐边检查；同样检查测试包与带构建标签的生产组合。例外须有 ADR、责任人和失效时间。

## 4. 数据所有权与调用路径

| 数据或动作 | 唯一写入者 | 外部使用方式 |
|---|---|---|
| Agent、实例、认证、吊销版本 | iam | Authenticate、Revalidate、Suspend |
| grant、数据范围和风险 | policy | Decide、Revoke。门户仅提交授权命令 |
| 发布快照和活动指针 | catalog | gateway 报告观测值，catalog 负责条件激活 |
| 审批、调用、幂等和任务租约 | invocation | REST 与 MCP 调用同一 Submit |
| 出站账号、租约、轮换 | broker | 只交付受限句柄，调用端不能读秘密 |
| 审计与归档 | audit | 同事务追加或本地 outbox 后可靠归档 |

```mermaid
flowchart LR
  A[REST 或 MCP] --> B[身份核验]
  B --> C[调用用例]
  C --> D[快照与策略]
  D --> E[调用账本与审批]
  E --> F[执行前复核]
  F --> G[受限凭证句柄]
  G --> H[受控执行器]
  H --> I[业务回执或待对账]
```

主库同一事务内由用例协调各模块端口，底层事务绑定由适配器提供。业务包不接触裸连接。远程调用在事务外进行。运行角色不得创建管理员或修改授权，Worker 不能直接访问控制数据库，跨区 Worker 只能通过服务接口领取任务并提交回执。权限变更与授权版本、审计及 outbox 同事务提交。

## 5. 身份提供方替换

通用 OIDC 发现、签名验证、密钥缓存放在 infra/oidc。iam/adapter 下分别放置提供方声明映射与可选开通实现。凭据供应、登录和资源端校验是独立能力，不能假设支持 OIDC 就支持自动开通或持有证明。以下是 Go 接口片段，涉及的类型由模块定义。

```go
type TokenVerifier interface {
    Verify(ctx context.Context, evidence Evidence, target Resource) (VerifiedClaims, error)
}

type Provisioner interface {
    EnsureClient(ctx context.Context, request Enrollment) (ExternalRef, error)
    DisableClient(ctx context.Context, ref ExternalRef) error
}
```

Verify 仅返回已经验证的外部声明。iam 根据租户、签发方、客户端和实例证据构造内部 Principal。policy 只接收内部主体。没有 Provisioner 时允许受控人工登记，不得虚构同步成功。Casdoor 特有的令牌格式收敛在 infra 适配器和契约测试中，业务调用接口保持稳定。

## 6. 示例变更与验收

新增“按项目查工单”时，先定义 contracts 中的输入、受控输出及错误样例，再配置 catalog 的 R0 操作。由 policy 注入可信项目范围，connector 只使用已批准的端点和账号。REST 与 MCP 均走 Submit。测试须覆盖合法查询、另一租户、伪造项目、直接调用隐藏工具、撤权后使用旧游标。最后更新门户说明、语言包和审计事件字典。

首批迁移只选一条查询和一条可防重工单写入。旧 Java 路径作为验证基准。只读流量可脱敏回放，写入按租户切换唯一所有者。禁止同一请求在两套系统双发。迁移、回滚均需核对授权版本、幂等键与未决业务结果。
