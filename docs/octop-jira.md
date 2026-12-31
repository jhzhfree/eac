# Octop 私人专家接入 Jira

Octop 使用本轮聊天的员工和私人专家换取受众为 `https://eac.example.com/mcp/jira` 的短期工作负载令牌。EAC 核验 Octop 签名、员工与专家登记，以及 `/identity/v1/workloads/{client_id}/policy` 返回的当前版本。Jira 上游只收到 EAC 选择的业务账号、员工标识和项目范围。

## 部署配置

1. 在 Octop 启用工作负载身份和企业微信目录核验。将专用状态密钥分别挂载在 Octop 的 `OCTOP_WORKLOAD_STATUS_SECRET_FILE` 和 EAC 的 `EAC_OCTOP_JIRA_STATUS_SECRET_FILE` 指向的文件中。使用 32 字节以上随机值的 base64url 编码。
2. 设置 EAC 的 `EAC_OCTOP_JIRA_ISSUER=https://octop.example.com/identity`，并将 `ORIGIN` 设为客户端实际访问的外部 HTTPS Origin。使两个服务信任对方证书。使用企业 CA 时配置 EAC 的 `SSL_CERT_FILE` 与 Octop 的 `OCTOP_JIRA_MCP_CA_FILE`。
3. 将 [Jira 只读连接配置](../examples/jira/octop-connectors.json) 加入 `REST_CONNECTORS`，替换适配器域名、网络和项目。通过 `REST_SECRETS` 注入每个项目的凭据。用 `system` 登记 Jira 系统，区域和环境取当前 EAC 配置。将 [工具清单](../examples/jira/octop-manifests.json) 逐项作为 `candidate` 的 `Manifest`，由审核人 `approve` 后交运维 `activate`。
4. 在 Octop **管理后台 → 用户 → Jira 配置**填入 EAC `/mcp/jira` 地址并绑定员工私人专家。记录该行客户端 ID、专家 ID，并从 Octop 用户管理获取员工内部数字 ID。

## EAC 登记和项目授权

运维向 `POST /admin/v1/commands` 发送 `invite` 命令。`Version` 使用 `GET /admin/v1/state` 中的 `state.Version`，示例值须替换。

```json
{
  "Action": "invite",
  "ID": "jira-alice",
  "Version": 7,
  "Reason": "登记 Alice 的 Jira 私人专家",
  "Device": {
    "Agent": "ALICE-EXPERT",
    "App": "jira",
    "Platform": "octop",
    "Organization": "corp",
    "Owner": "alice",
    "Client": "octop-11111111-1111-4111-8111-111111111111",
    "Subject": "octop-11111111-1111-4111-8111-111111111111",
    "octopEmployeeId": 1001
  }
}
```

作者为实例 `jira-alice` 按活动工具版本提交 `subscribe`，指定具备目标项目的 `Account`、`Action=both` 和 UTC Unix 秒截止时间。审核人对返回的订阅 ID 执行 `grant`。同一实例、工具和动作使用一个项目执行账号。查询权限可通过 EAC 的 `revoke` 撤销，也可在 Octop 吊销工作负载或通过目录停用员工。Octop 管理台可测试工具发现、工单和项目列表。

## Jira 适配器合同

EAC 对适配器调用 `GET /issues?projectKey=PLAT&issue=PLAT-42`。项目列表省略 `issue`。适配器校验受限业务凭据，复核 `X-EAC-Subject`、`X-EAC-Project`、请求中的项目和 Jira 侧权限。`X-EAC-Subject` 的格式为 `octop-employee-<内部数字 ID>`。按 Jira 工单来源返回 `items`，每条记录带 `subject`、`project`、`issue_key`、`summary`、`status` 和 `issue_type`。不存在的工单返回空 `items`。EAC 核对归属并投影允许的字段，近期列表最多返回十条。`X-EAC-Request-Id` 可用于业务侧日志关联。

## 隔离验收

准备一次性 PostgreSQL、Redis 和安装了测试依赖的 Octop 检出，设置 `EAC_TEST_DATABASE`、`EAC_TEST_REDIS` 和 `EAC_TEST_OCTOP_CHECKOUT`。

```sh
go test -count=1 -v ./internal/pilot -run '^TestOctopJiraLive$'
```

验收使用模拟 Jira 和模型响应。运行真实 EAC TLS、Octop 注册与换证、私人专家工具发现和对话。核对两名员工各自的项目、跨项目与跨专家拒绝、EAC 撤销订阅，以及 Octop 吊销登记和目录停用后对已签发令牌的拒绝。
