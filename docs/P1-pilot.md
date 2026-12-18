# V0.1 单企业试点操作手册

交付范围为一套 EAC、一个企业、一个环境、一组经过部署方批准的工单接口。每套部署有独立的身份、业务与工单库。不同客户和不同环境必须分开部署。试点默认只监听本机。企业 ITSM 和 OA 的验收独立记录。

## 启动与恢复

在 Linux x86_64 准备 Docker Compose v2、Go 1.26.12、Node 24、npm、Python 3、Make 和 curl。预留 19000 和 19090。首次构建需要拉取固定版本的 Go、npm 依赖和容器镜像。从仓库根目录执行。

```sh
make check
make pilot
curl -fsS http://127.0.0.1:19090/readyz
make pilot-test
```

- make pilot 编译 Go 和 Vue，在 .pilot 下生成 Linux 二进制，重建 Casdoor、tickets 和 eac 容器。会短暂中断本项目已有连接。应用使用只读挂载。工单服务和数据库仅在 Docker 私网开放。默认允许 172.16.0.0/12 内的 tickets 服务，Docker 地址池不同需相应调整 NETWORK。
- make pilot-test 仅用于隔离测试环境。它会登记随机测试系统，生成或轮换 pilot-a 与 pilot-b 的 API Key，创建工单，撤权并停用本次测试系统。保留数据库证据。请为手工试用创建不同名称的实例。测试成功后，刚停用的系统不接受新调用。
- make pilot-stop 停止本项目并保留具名卷。恢复时使用匹配的 .env、.local 和数据库卷。不要自行删除卷或用新秘密覆盖旧卷。原有 make integration 仍用于基础组件和机器令牌探测。
- 数据库使用幂等建表脚本。控制配置保存在单行版本化 JSONB，调用和审计独立存储，适合单企业低频配置。只启动一个 EAC 进程。重启后未决调用转 UNKNOWN，按调用号查回执。升级前备份三库与配置，回退时先停流量，恢复匹配版本，重放撤权并核对工单。

## 登录与分权

管理台在 http://127.0.0.1:19090/ ，Casdoor 在 http://127.0.0.1:19000/ 。初始化时生成的秘密保存在 deploy/compose/.env。不要把它们粘贴到日志、Issue 或版本库。

| 身份 | 本地试点登录字段 | 可以执行的操作 |
|---|---|---|
| author | PILOT_AUTHOR | 登记系统、提交候选和订阅申请 |
| reviewer | PILOT_REVIEWER | 探测账号、审核修订、批准或拒绝订阅 |
| operator | PILOT_OPERATOR | 邀请、密钥轮换、激活或回滚、撤权与紧急停用 |
| auditor | PILOT_AUDITOR | 查看最近 200 条审计事件 |
| user | PILOT_USER | 申请并撤回自己的只读委托 |

生产身份路径使用 Casdoor 授权码、PKCE S256、state 与 nonce。后端换码并验证签名、签发方和受众，Redis 保存最长一小时的会话。Web 应用名 pilot-web，回调地址为 http://127.0.0.1:19090/auth/callback 。使用管理端核实用户的稳定 sub，并在 .env 的 PILOT_USERS 设置 JSON 映射，例如 `PILOT_USERS='{"example-sub":"author@desk"}'`。重新创建 eac 容器以加载配置。默认空映射拒绝所有登录。role@system 限制对应系统的发布和授权，不能管理企业级身份或审计。审计员仅支持全局角色。实例与业务账号目录供本企业管理角色共享。

## 手工操作

1. 发布申请人登记系统 desk。提交同一个 service 下的两个不同工具，例如 tickets/query 选择 list，tickets/create 选择 create。填写描述，使用模拟测试核对输入。模拟测试无出站。
2. 审核员在工作台执行只读探测。核对修订、映射、风险及当前生效版本。写操作批准时检查可写账号支持幂等。运维管理员激活通过的版本。回滚时选择历史版本重新激活。授权指向具体修订，已撤销的授权不会恢复。
3. 运维管理员新建两个实例。填写平台、应用、逻辑 Agent、责任组织与负责人。可选的 client 和 subject 必须与真实机器令牌匹配，不能复用同一客户端。邀请仅显示一次，10 分钟内领取，挑战有效 120 秒。使用 [TypeScript 示例](../sdk/typescript/pilot.mts) 的 enroll 生成 Ed25519 密钥并签名。返回的 30 天 API Key 仅出现一次，服务端保存摘要。轮换立即替换原摘要。吊销 API Key 不影响独立的 OAuth 登录，冻结实例会阻断两者。
4. 发布申请人在服务订阅页选择实例、修订、业务账号和动作。为 A 授权 teamA 查询及创建，为 B 授权 teamB 查询。审核员逐项批准。teamB 只读。可信项目 support 来自业务账号，requester 取已验证实例或委托人。后端按账号、项目、请求者过滤。
5. 使用服务接入示例访问目录。提交相同幂等键时必须复用原参数。停用实例、服务、工具、系统或撤销授权后复测，并按调用号核对审计。授权冲突时显式禁止优先。多个有效账号存在歧义时拒绝。
6. 个人委托由 user 发起且需要审核。调用端在 X-Delegation 指定已批准绑定的委托主体。服务端按实例、修订、委托人、权限和期限匹配，只允许读取。输入对象中的自报用户字段会被拒绝。正式 OA 验收需要两个真实用户及其业务账号。

## 接口速查

管理请求使用会话或试点管理凭证。机器接口使用 Bearer API Key 或 Casdoor 机器访问令牌。禁止向 MCP 或 REST 发送员工 ID Token。机器令牌要求 application 类型、access-token、RS256、配置的 issuer、单一受众、匹配的 azp 和 sub、有效时间及已登记实例。默认受众为 https://eac.example/runtime 。本地样本无 scope，按显式本地授权控制，设置 REQUIRED_SCOPE 后缺失该范围则拒绝。

| 接口 | 契约 |
|---|---|
| GET /admin/v1/state?instance=ID | 版本、角色、目录、门户权限、配置、统计和修订对照 |
| POST /admin/v1/commands | Action、ID、Version、Reason 与对应实体。版本冲突返回 409，刷新后重新核对。subscribe 可传 Organization 代替 Grant.Instance，固定当前组织成员并分别审批 |
| POST /admin/v1/validate | ID 与 Input，校验当前候选并返回模拟结果 |
| POST /admin/v1/probe | Account，受限 GET /health。仅全局审核员使用 |
| GET /admin/v1/events | 仅审计员使用 |
| POST /enroll | start 传 ID、Invitation、PublicKey，finish 传 ID、Proof。公钥和签名均为十六进制 |
| GET /v1/catalog/{service} | 支持 system、tag、risk 过滤 |
| POST /v1/call/{service}/{tool} | 查询传 page 0–5，每页最多 10 项，窗口为最近 51 条。创建传 title 和 key 或 Idempotency-Key 请求头 |
| GET /v1/status/{invocationId} | 再次核权。写入状态 UNKNOWN 时按原请求号查询后端，不重新写入 |
| POST /mcp/{service} | 无状态 Streamable HTTP JSON 子集，initialize、ping、tools/list、tools/call。无 SSE、持久会话和跨请求游标 |

REST 调用示例使用已获批准的实例，令牌从当前进程安全注入。正式服务应走 HTTPS。

```sh
curl -fsS -H "Authorization: Bearer $EAC_TOKEN" http://127.0.0.1:19090/v1/catalog/tickets
curl -fsS -H "Authorization: Bearer $EAC_TOKEN" -H 'Content-Type: application/json' \
  -d '{"title":"Network support","key":"pilot-001"}' http://127.0.0.1:19090/v1/call/tickets/create
java sdk/java/Catalog.java tickets
```

完整可执行示例见 [试点联调](../tests/pilot/check.mjs)。HTTP 401 表示认证失败，403 表示访问拒绝，409 表示版本或幂等冲突，429 表示配额限制，202 必须继续查询。调用失败或响应丢失时保留原键。每次请求使用 X-Trace-Id，调用账本以 invocationId 关联事件。

## 交付限制

本仓库的 Compose 是本地试点模板。环境切换时必须使用独立数据库、凭证和网络。对外开放前替换 HTTP 地址，关闭本地角色登录与测试客户端，使用独立最小权限数据库账号、受管秘密和企业证书。示例 [Nginx TLS 配置](../deploy/compose/eac.nginx.conf.example) 只包含入口终止 TLS。内网身份服务、工单服务、Redis 和数据库仍需独立安全配置。禁止把当前 Compose 直接发布到公网。

本版只支持经过部署审批的固定工单操作，不提供任意 URL 执行。对接真实系统前确认 POST 幂等、请求号查询、认证、数据约束、回执格式和网络区。不能可靠防重时必须关闭 ENABLE_WRITES，并以只读方式验收。R2 操作不在本版白名单中。
