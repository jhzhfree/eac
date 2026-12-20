# QwenPaw Hub 员工查询接入 EAC

QwenPaw 使用当前员工会话签发最长 60 秒的 RS256 工作负载令牌。EAC 核对签发方、服务受众、Hub 实例与员工登记，并通过 Hub 在线校验员工状态。QwenPaw 使用各自的 `/mcp/qwenpaw/jira` 和 `/mcp/qwenpaw/oa` 入口。Jira 支持项目发现、详情和近期工单。OA 支持读取已授权工单的标题、状态和版本。

## 部署与登记

1. 设置 `EAC_QWENPAW_ISSUER=https://hub.example.org/identity` 和 `EAC_QWENPAW_STATUS_SECRET_FILE`。将同一份状态密钥挂载到 Hub 配置项 `workload_status_secret_file`。EAC 的 `ORIGIN` 使用 Hub 调用的 HTTPS 源。Hub 向 EAC 提供 `/identity/.well-known/jwks.json` 和受专用状态密钥保护的 `/identity/v1/workloads/{client_id}/policy`。
2. 配置 Jira 和 OA 的 REST 适配器与项目账号。可使用已有的 [Jira 查询清单](../examples/jira/octop-manifests.json) 与 [OA 清单中的查询工具](../examples/oa/octop-manifests.json)。已发布的查询工具可以直接订阅。OA 适配器根据 [OA 合同](octop-oa.md#oa-适配器合同) 校验员工与工单归属。
3. 在 Hub 企业应用页复制当前员工的 `client_id`，从员工资料取得 `user_id`。运维用 `invite` 在 EAC 登记员工。`Device.Agent` 对应 Hub 配置中的 `instance`，`Device.qwenpawEmployeeId` 使用无连字符的 Hub 用户 ID。平台填写 `qwenpaw`。同一登记可订阅 Jira 和 OA 的查询工具。

通过 `POST /admin/v1/commands` 写入登记。`Version` 使用 `GET /admin/v1/state` 返回的版本。

```json
{
  "Action": "invite",
  "ID": "qwenpaw-alice",
  "Version": 7,
  "Reason": "登记员工查询工作负载",
  "Device": {
    "Agent": "hub-production",
    "App": "hub",
    "Platform": "qwenpaw",
    "Organization": "corp",
    "Owner": "alice",
    "Client": "qwenpaw-10000000-0000-4000-8000-000000000001",
    "Subject": "qwenpaw-10000000-0000-4000-8000-000000000001",
    "qwenpawEmployeeId": "10000000000040008000000000000001"
  }
}
```

作者为登记实例和活动工具版本提交 `subscribe`，填入获准项目的 `Account`、`Action=both` 和到期时间。审核人执行 `grant`。同一实例在每个工具与动作上使用一个项目业务账号。适配器请求中的 `X-EAC-Subject` 为 `qwenpaw-employee-<Hub 用户 ID>`。撤销订阅、封禁登记或停用员工后，EAC 拒绝新的业务读取。

## 隔离联调

准备一次性 PostgreSQL、Redis 和已安装测试依赖的 QwenPaw 检出。设置 `EAC_TEST_DATABASE`、`EAC_TEST_REDIS` 和 `EAC_TEST_QWENPAW_CHECKOUT`。可用 `EAC_TEST_QWENPAW_PYTHON` 指定 Python，默认使用检出的 `.venv/bin/python`。

```sh
go test -count=1 -v ./internal/pilot -run '^TestQwenPawLive$'
```

验收启用真实 Hub、EAC 和 TLS，并使用模拟目录、Jira 与 OA。用例覆盖两个员工的获准项目与工单、私人智能体读取、跨项目和工单越权、服务受众与 Hub 实例校验、撤权，以及 OA 写操作拒绝。
