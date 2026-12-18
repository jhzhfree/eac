# EAC V0.3 Enterprise 分区执行、联邦与灰度验收记录

本阶段覆盖[功能清单](EAC_05_功能清单_V2.3.md)中的六个 P3 条目，复用[标准版](P2-standard.md)的授权、审批和持久账本。验证环境为单企业、单网关、本地区 desk 和独立拉取进程 branch，两区共享仓库内的独立工单服务。联邦使用单独的 TLS 测试上游。真实企业系统验收另列。

## 部署与回归

在 Linux x86_64 上按[试点手册](P1-pilot.md)准备 Docker Compose v2、Go 1.25.14、Node 24、npm、Python 3、Make 和 curl，另需 OpenSSL 3、JDK 21 和 Chromium。测试会改变策略，轮换测试凭据，停用测试实例，写入工单并重启测试 Worker。只在隔离环境执行。

```sh
make check
make integration
make enterprise
make enterprise-zone-test
CHROMIUM_PATH=/usr/bin/chromium make enterprise-ui-test
make enterprise-outage-test
CHROMIUM_PATH=/usr/bin/chromium EAC_TEST_ZONE=branch make standard-mobile-test
```

- `make enterprise` 先运行 standard 再叠加 [enterprise.yaml](../deploy/compose/enterprise.yaml)。已运行最新版 standard 的环境可单独用 `make enterprise-worker`。重建后等待 http://127.0.0.1:19090/readyz 返回 ready，并在运维工作台查询区域执行器，确认 branch 在线。只有网关就绪时不能据此判定 Worker 在线。
- `make enterprise-zone-test` 在 branch 依次运行企业兼容回归和标准回归。`make enterprise-test` 默认走 desk。`make enterprise-ui-test` 依赖前一步创建的测试实例。`make enterprise-outage-test` 只停止和重启 Compose 中的 worker。若测试进程被强制终止，在 deploy/compose 执行 `docker compose -f compose.yaml -f pilot.yaml -f enterprise.yaml start worker` 恢复。
- 联邦漂移、业务令牌和丢回执测试另需一次性 PostgreSQL 与 Redis。按 [P2 集成测试设置](P2-standard.md)导出 EAC_TEST_DATABASE、EAC_TEST_REDIS 后运行 `make standard-integration`。安装 C 编译器后可用 `CGO_ENABLED=1 go test -race -count=1 ./internal/zone ./internal/pilot ./sdk/go` 复查竞态。无数据库或缓存变量时部分测试会跳过。
- `make enterprise-stop` 停止整套企业部署并保留数据卷。不要删除业务数据或用重建的密钥覆盖现有审批密文。

## 功能与验证证据

| 编号 | 验收结果 | 代码与测试 |
|---|---|---|
| CON-07 | 部署方登记 HTTPS 服务及单工具白名单。独立凭据、固定地址、受限网络、禁止重定向、只读工单输出复核 | [联邦连接](../internal/pilot/federation.go) |
| FED-01 | AT-25 上游同名变更描述后旧版隔离。目标或授权版本变化使旧修订失效。批准、发布、灰度和调用前复查 | [TLS 漂移测试](../internal/pilot/federation_test.go) |
| CON-08 | AT-11 双向 TLS、证书绑定、任务验签、租户与环境校验、过期及旧租约拒绝 | [协议与负例](../internal/zone/hub_test.go) · [Worker](../cmd/worker/main.go) |
| RUN-11 | 停止 branch 后查询返回 503，已批异步写保持排队。恢复后只有一次 worker.claim 及一张工单 | [分区调度](../internal/pilot/zone.go) · [断连回归](../tests/standard/check.mjs) |
| REL-05 | AT-26 未批准修订无法灰度。两实例独立路由，灰度无授权时隐藏，停用同时生效，回退恢复原修订 | [灰度与协议测试](../tests/pilot/check.mjs) |
| SDK-01、OPS-04 | AT-17 两种 SDK 在 REST 和 MCP 上复用同一幂等键，返回原调用号及工单号。修改标题触发 IDEMPOTENCY_CONFLICT。另测错误凭据、超时 | [Go](../sdk/go/client_test.go) · [Python](../sdk/python/test_eac.py) |

本轮还通过 Go vet、全包测试、Casdoor 正反例、50 个并发写请求防重、Vue 类型检查与构建、184 条中英文字段检查、Chromium 390×844 移动页面与审批回归。审计员可在 `GET /admin/v1/events?trace={invocationId}` 核实授权、执行区域及回执。旧租约和篡改由处理器测试覆盖，证书握手与 Worker 重连由真实 Compose 进程验证。

## 分区运行与安全边界

1. 每套部署绑定一个企业和环境。系统登记时填写网络区，留空沿用控制台显示的本地区。网关从 WORKER_DIR 读取 routes.json，登记 tenant、environment、zone、profile、certificate。每个远端区绑定一个独立 Worker 证书 SHA-256 指纹，不得与本地区同名。profile 由配置好账号、网络和目标的 `worker profile` 命令生成。分区配置和证书变化会改变修订摘要，须重新审核。
2. 网关持有 ca.crt、tls.crt、tls.key 和独立的 32 字节 Ed25519 seed。Worker 持有各自 TLS 文件和 32 字节 signing.pub，通过 GATEWAY 主动连接内部 8443 端口，无需入站监听。开发脚本[首次签发](../deploy/compose/enterprise.py)的证书有效期 90 天，保存在 Git 忽略的 .pilot/mtls，CA 私钥随临时目录清理。生产环境应使用企业 CA、私密挂载、独立账号及分区防火墙。示例中的共享工单网络只用于联调。
3. `POST /v1/pull` 返回按区域签名的任务，包含 invocationId、revisionHash、deadline、nonce、fencingToken 和受限工单字段。Worker 核对本地配置后 `POST /v1/claim`，网关复验权限、调用状态及租约并写审计。每个 nonce 只能成功领取一次。回执走 `POST /v1/complete`。这些路径只存在于专用 mTLS 监听端口。业务凭据在 Worker 本地注入，任务中没有可替换的目标地址。
4. `GET /admin/v1/workers` 仅供全局运维查看。online 表示最近 4 秒收到已认证拉取，pending 只统计网关内存中的在途租约。每区最多 16 个在途任务，每份任务最长 7 秒。Worker 串行执行并在连接异常后退避重连。异步任务在明确尚未出站时最多尝试 5 次，长时间断连可能终止。已领取但业务结果不确定的写入进入 UNKNOWN，按原调用号查回执，禁止换键重发。
5. 远端分区使用静态业务账号，当前不在区域 Worker 内刷新 OAuth。网关的本地账号、分区账号映射和项目边界需要一致。Worker 到网关断线不允许改走本地区。正式部署前应执行跨真实网络的断连、证书轮换、账号隔离和容量测试。

## 登记外部 MCP

使用部署秘密注入 MCP_SOURCES。以下仅展示一个配置结构，Token 需由秘密管理系统替换。Origin 使用 HTTPS 根地址，端口留空或使用 443，Network 限定解析后可连接的 CIDR。配置改变后重建 eac 服务。

```json
{
  "helpdesk": {
    "Origin": "https://mcp.example.invalid",
    "Network": "192.0.2.0/24",
    "Service": "desk",
    "Tool": "list",
    "Account": "teamA",
    "AuthorizationVersion": "v1",
    "Token": "<inject-at-deployment>"
  }
}
```

- 网关使用独立 Bearer 访问 `/mcp/desk`。上游需支持无会话 JSON 响应的 tools/list 和 tools/call，单页目录、readOnlyHint、匹配本地 list 的输入契约及 EAC 工单结果。只接受当前账号项目与请求主体匹配的最多 10 条工单。暂不代理通用写工具、SSE 或有状态会话。
- 全局作者在能力发布页填写上游别名并核对契约，或向 `POST /admin/v1/federations` 提交 `{"source":"helpdesk"}`。检查来源、工具、描述、授权版本及 pin。以 Manifest.source 和 Manifest.pin 创建 list 草稿，显式选择服务与本地名称。审核、激活、订阅分开完成。上游新增工具不会自动公开。
- 服务端在审查和执行时主动核对，未做定时扫描。发现描述或契约漂移及授权拒绝会隔离该修订。网络异常阻止调用。隔离后复核凭据与目标，以新描述、标签或新 pin 建立候选并重新授权。旧修订不会因为上游恢复而自动重新启用。上游授权范围若无可见变化，部署方须同步调整 AuthorizationVersion。

## 灰度与回退

在控制台能力发布页选择灰度实例，将已批准的相同操作修订分配给该实例。等价命令为 `POST /admin/v1/commands`，提交 Action 为 canary、ID 为修订号、Grant.Instance 为实例号，并带当前 Version 及 Reason。新修订须单独订阅审批。分配稳定修订可撤销单实例灰度，activate 全量切换并清除该工具的灰度路由。

管理面 state.canaries 展示分配。运行面目录通过 `_meta["eac/revision"]`、`_meta["eac/version"]` 和 REST 响应头 X-EAC-Version 核对实际生效版本。单网关每次读取权威状态。紧急停用优先于灰度。回退前核查在途写入与旧授权，回退不会撤销已经成功的业务动作。

本次沿用 PostgreSQL control JSONB、calls 和 events，无新增业务表。降级到旧程序前先停流量、清空灰度、停用并隔离分区与联邦系统、对账及备份。旧程序无法理解新路由和来源，需恢复与旧程序相匹配的控制配置，复核撤权后再接流量。

## 实测兼容矩阵

| 客户端 | 已测协议 | 范围 |
|---|---|---|
| Go 1.25.14、Python 3.12.14 | REST POST、MCP tools/call | Bearer、幂等、异参冲突、超时及鉴权失败 |
| Node 24、TypeScript、官方 MCP SDK 1.32.3 | Streamable HTTP JSON | 目录、查询、写入重放与撤权 |
| Node 原生 HTTP 测试 | 2025-03-26、2025-06-18、2025-11-25 | 分别发送 initialize、tools/list、tools/call |
| OpenJDK 21 | REST | 已授权目录查询 |

协议协商测试不代表所有第三方 Host 都已验证。新 SDK 使用同步单次请求，未内置注册、DPoP 或自动重试。强制持有证明的实例参见[签名示例](../tests/standard/check.mjs)。仅开发时接受 127.0.0.1 明文 HTTP。正常部署使用 HTTPS。写操作在两个协议中都复用业务参数 key，收到 UNKNOWN 先对账。

```go
// import eac "github.com/jhzhfree/eac/sdk/go"
client, err := eac.New(origin, service, token, 5*time.Second)
if err != nil { return err }
result, err := client.Call(ctx, "rest", "list", map[string]any{"page": 0})
```

```python
# PYTHONPATH=sdk/python
from eac import Client
result = Client(origin, service, token, timeout=5).call("mcp", "list", {"page": 0})
```

外部客户目录、ITSM/OA、真实第三方 MCP 和客户集群撤权时延仍需现场验收。共享库多租户、同一区多副本调度和跨网关灰度传播未在本轮验证。
