# Octop 私人专家接入 OA

Octop 根据当前聊天的员工和私人专家申请受众为 EAC `/mcp/oa` 的短期令牌。EAC 校验 Octop 签名、工作负载持钥证明和登记状态，按工具授权选定 OA 项目及业务账号。OA 适配器用可信的员工标识校验工单归属。

## 配置 EAC

1. 设置 `EAC_OCTOP_OA_ISSUER=https://octop.example.com/identity`，将 `ORIGIN` 设为 Octop 实际访问的 EAC HTTPS Origin。将同一份专用状态密钥挂载到 EAC 的 `EAC_OCTOP_OA_STATUS_SECRET_FILE` 和 Octop 的 `OCTOP_WORKLOAD_STATUS_SECRET_FILE`。使用至少 32 字节随机值的 base64url 编码。企业 CA 可通过 EAC 的 `SSL_CERT_FILE` 和 Octop 的 `OCTOP_OA_MCP_CA_FILE` 信任。
2. 将 [OA 连接配置](../examples/oa/octop-connectors.json) 合并到 `REST_CONNECTORS`，替换地址、允许的网络和项目。用 `REST_SECRETS` 提供各项目单独的账号凭据。查询可使用只读账号，审批执行需允许指定路由写入的账号和 `ENABLE_WRITES=yes`。
3. 用 `system` 登记 `oa`，区域和环境取当前部署值。将 [两个工具清单](../examples/oa/octop-manifests.json) 逐项作为 `candidate` 的 `Manifest`，由审核人 `approve` 后由运维 `activate`。用 `policyDraft`、`policyApprove`、`policyActivate` 启用允许该企业组织和环境执行 `R2` 的策略。
4. 在 Octop 启用工作负载身份和企业微信目录核验。管理员调用 `PUT /api/admin/oa` 提交 `{"endpoint":"https://eac.example.com/mcp/oa"}`，再用 `PUT /api/admin/oa/bindings/{agent_id}` 提交 `{}` 绑定员工的私人专家。响应提供 `client_id`、`employee_id` 和 `agent_id`。替换绑定时填入 `expected_client_id`。`GET /api/admin/oa` 可查看配置，`DELETE /api/admin/oa/bindings/{agent_id}?client_id=…` 可撤销绑定。

运维向 `POST /admin/v1/commands` 发送 `invite`。`Version` 取 `GET /admin/v1/state` 返回的当前版本。`Owner` 填申请人在 EAC 侧的用户标识，以便执行审批人与申请人分离规则。

```json
{
  "Action": "invite",
  "ID": "oa-alice",
  "Version": 12,
  "Reason": "登记 Alice 的 OA 私人专家",
  "Device": {
    "Agent": "ALICE-EXPERT",
    "App": "oa",
    "Platform": "octop",
    "Organization": "corp",
    "Owner": "alice",
    "Client": "octop-11111111-1111-4111-8111-111111111111",
    "Subject": "octop-11111111-1111-4111-8111-111111111111",
    "octopEmployeeId": 1001,
    "octopService": "oa",
    "RequireProof": true
  }
}
```

作者分别为工单查询和处理申请创建 `subscribe`，填入实例 ID、活动工具版本、业务账号、`Action=both` 和授权到期时间。审核人对返回的订阅 ID 执行 `grant`。每个实例在同一工具和动作上只能解析到一个项目账号。EAC 撤销订阅、Octop 撤销绑定或企业微信停用员工都会拦截后续调用。已排队任务在连接 OA 前再次核验原订阅、工具版本和身份状态。

提交新申请时，EAC 使用同项目的查询授权确认工单归属与当前版本。版本已经变化时返回 `OA_WORK_ORDER_VERSION_CHANGED`，员工重新查询工单后可提交新版本的申请。

## 员工、审核人和运维操作

| 操作者 | 入口 | 结果 |
| --- | --- | --- |
| 员工 | 在 Octop 私人专家聊天中询问可用 OA 项目，再查询 `PLAT-42` | 专家看到授权项目、工单状态和版本 |
| 员工 | 请专家按工单当前版本提交完成或退回申请并说明理由 | 返回 `PENDING_APPROVAL` 和申请编号 `invocation_id` |
| 审核人 | 在 EAC 管理台的 **审批与任务** 复核工单、版本、动作和说明 | 批准后排队执行。申请人和授权发起人无法批准自己的申请 |
| 员工 | 在原私人专家中按申请编号查询 | 返回执行状态，`SUCCESS` 时包含 `receipt_id` |
| 运维 | 在 EAC 审批与任务中对 `UNKNOWN` 执行对账 | EAC 根据申请编号读取 OA 回执，核对后更新为 `SUCCESS` |

同一工作负载、项目、工单和版本使用同一申请编号。并发或网络重试提交相同内容时返回原申请，改动动作或备注会返回 `OA_APPLICATION_CONFLICT`。OA 适配器还需按工单版本做原子条件更新，避免不同工作负载对同一版本重复处理。处理申请须在原授权与工作负载令牌有效期内完成审核并进入执行，当前 OA 令牌最长有效五分钟。员工可用新的有效令牌查询原申请及回执。

当 OA 已提交变更但回包丢失时，EAC 将申请标记为 `UNKNOWN`。员工查询状态或运维发起对账都会读取 OA 回执。EAC 核对申请编号、员工和项目，再记录回执编号。缺失或不匹配的回执会使状态保持 `UNKNOWN`，业务变更仍由原申请的执行记录约束。

## OA 适配器合同

适配器验证受限项目账号，并将来自可信 EAC 的 `X-EAC-Subject`、`X-EAC-Project` 绑定到 OA 员工和项目。员工标识为 `octop-employee-<Octop 内部数字 ID>`。查询和处理均需验证工单访问与处理权限。

| 请求 | 合同 |
| --- | --- |
| `GET /health` | 在验证业务账号凭据后返回 HTTP 200 |
| `GET /work-orders/{orderId}?projectKey=PLAT` | 返回 `subject`、`project`、`orderId`、`summary`、`status`、`version` |
| `POST /work-orders/{orderId}/decisions?projectKey=PLAT` | JSON 包含 `expectedVersion`、`decision`（`COMPLETE` 或 `RETURN`）和 `comment`（1 至 500 字）。同一数据库事务中写入工单状态、下一版本和回执 |
| `GET /receipts/{invocationId}` | 返回对应的已提交回执。回执包含 `requestId`、正整数 `receiptId`、`subject`、`project`、`orderId`、`status`、`version` |

写入请求中的 `Idempotency-Key` 与 `X-EAC-Request-Id` 都等于 `invocation_id`。适配器应持久化原请求和回执，原内容重试返回同一回执，内容冲突或工单版本变化时拒绝变更。权限拒绝返回 HTTP 403。直接写入的成功响应和回执查询响应均使用同一回执结构。

QwenPaw 的 OA 对账还接受经适配器事务台账确认的未执行结论。只有能证明该请求未提交且其写入键已经终结时，`GET /receipts/{invocationId}` 才返回 HTTP 200 和 JSON 字段 `requestId`、`subject`、`project`、`orderId`、`outcome: "NOT_APPLIED"`，省略 `receiptId`。适配器应持久化此结论，后续同一请求键的写入必须被拒绝。查无记录、超时及身份或工单不匹配会保留结果未知状态。

## 隔离验收

准备一次性 PostgreSQL、Redis 和已装测试依赖的 Octop 检出，设置 `EAC_TEST_DATABASE`、`EAC_TEST_REDIS`、`EAC_TEST_OCTOP_CHECKOUT`，在 EAC 根目录执行。

```sh
go test -count=1 -v ./internal/pilot -run '^TestOctop(OA|Jira)Live$'
```

OA 测试用真实 Octop 签发端、EAC TLS 和审批队列，配合模拟 OA、企业微信目录夹具和模型响应。用例覆盖员工和项目越权拒绝、持钥证明重放拒绝、并发重复提交、独立审批、目录停用拦截、回执不匹配、员工自动对账和运维对账。外部 OA 上线需用目标适配器复测员工映射、原子版本校验和回执合同。
