# QwenPaw Hub 接入 EAC

QwenPaw 使用当前员工会话签发 RS256 工作负载令牌。EAC 核对签发方、服务受众、Hub 实例与员工登记，并通过 Hub 在线校验员工状态。Jira、OA 与 GitLab 分别使用 `/mcp/qwenpaw/jira`、`/mcp/qwenpaw/oa` 和 `/mcp/qwenpaw/gitlab`。Jira 支持项目发现、详情和近期工单。OA 支持查询工单、提交审批申请和查询回执。GitLab 支持项目发现、项目概览、合并请求和流水线。只读令牌最长有效 60 秒，OA 审批令牌最长有效五分钟，并在每次调用时核验持钥证明。

## 部署与登记

1. 设置 `EAC_QWENPAW_ISSUER=https://hub.example.org/identity` 和 `EAC_QWENPAW_STATUS_SECRET_FILE`。将同一份状态密钥挂载到 Hub 配置项 `workload_status_secret_file`。EAC 的 `ORIGIN` 使用 Hub 调用的 HTTPS 源。Hub 向 EAC 提供 `/identity/.well-known/jwks.json` 和受专用状态密钥保护的 `/identity/v1/workloads/{client_id}/policy`。
2. 配置 Jira 和 OA 的 REST 适配器与项目账号。可使用已有的 [Jira 查询清单](../examples/jira/octop-manifests.json) 与 [OA 清单中的查询工具](../examples/oa/octop-manifests.json)。已发布的查询工具可以直接订阅。OA 适配器根据 [OA 合同](octop-oa.md#oa-适配器合同) 校验员工与工单归属。
3. 在 Hub 企业应用页复制当前员工的 `client_id`，从员工资料取得 `user_id`。运维用 `invite` 在 EAC 登记员工。`Device.Agent` 对应 Hub 配置中的 `instance`，`Device.qwenpawEmployeeId` 使用无连字符的 Hub 用户 ID。平台填写 `qwenpaw`。同一登记可订阅 Jira、OA 和 GitLab 的工具。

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

## 启用 OA 审批执行

1. 参照 [OA 适配器合同](octop-oa.md#oa-适配器合同) 配置业务账号、回执查询和审批写入路由。发布并激活 OA 申请工具 `submit_oa_processing`，为指定组织和环境启用 R2 策略。
2. 新登记员工时设置 `Device.RequireProof=true`。已有登记由运维发送 `Action=enableQwenPawProof`，`ID` 传原登记编号，`Version` 取当前版本。随后为员工批准处理工具订阅，处理账号与查询账号须对应同一项目。
3. 在 QwenPaw Hub 中启用 `eac_oa_processing_enabled`。审批人通过 EAC 管理台的 **审批与任务** 核对申请后批准。EAC 排队执行前再次复核员工、项目授权和原工具版本。停用员工或撤销授权会拦截尚未执行的申请。

EAC 按员工登记、项目、工单和工单版本识别重复申请。同一版本上改动动作或备注会产生冲突。Hub 保存原申请参数，查询状态时用原参数找回 EAC 申请。OA 写入结果未知时，EAC 用原申请编号查回执，核对编号、项目和员工后确认结果。审核和写入须在原授权有效期内完成，当前最长五分钟。

## 启用 GitLab 查询

1. 为每个项目准备具备 `read_api` 权限的 GitLab 项目访问令牌和独立的 EAC 业务凭据。在适配器配置中使用 GitLab 数字项目 ID。配置和凭据文件由部署系统提供。

   ```json
   {
     "origin": "https://gitlab.example.org",
     "caFile": "/run/tls/gitlab-ca.pem",
     "projects": {
       "101": {
         "eacSecretFile": "/run/secrets/plat-gitlab-key",
         "gitlabTokenFile": "/run/secrets/gitlab-project-101-token"
       }
     }
   }
   ```

2. 构建并在 EAC 可达的专用网络内启动适配器。证书应覆盖 EAC 配置的适配器域名。GitLab 使用公有 CA 时可以省略 `caFile`。

   ```sh
   go build -o gitlab-adapter ./cmd/gitlab-adapter
   ./gitlab-adapter -listen 0.0.0.0:8080 -config /etc/eac/gitlab.json \
     -tls-cert /run/tls/adapter.crt -tls-key /run/tls/adapter.key
   ```

3. 将 [GitLab 连接配置](../examples/gitlab/qwenpaw-connectors.json) 合并到 `REST_CONNECTORS`，替换域名、端口、网络范围和项目账号。将适配器的 `eacSecretFile` 对应内容注入 EAC 的 `REST_SECRETS`，字典键使用连接配置中的 `secretRef`。GitLab 项目令牌保存在适配器。
4. 用 `system` 登记 `gitlab`，将 [工具清单](../examples/gitlab/qwenpaw-manifests.json) 中所需工具提交 `candidate`、`approve` 和 `activate`。为每名员工的登记批准对应项目账号的 `both` 订阅，设置有效期。项目发现只返回该员工可发现且可调用的工具所对应的项目。
5. 在 QwenPaw Hub 配置 `"gitlab_read_endpoint": "https://eac.example.org/mcp/qwenpaw/gitlab"` 并重启。员工在 **企业应用 → GitLab** 加载项目并查询，也可以通过自己的智能体发起查询。

EAC 按工具订阅选择项目账号，适配器再次核对业务凭据与项目 ID 的对应关系。访问 GitLab 时使用项目令牌，员工 ID 由 EAC 在审计中记录。合并请求和流水线每页最多十条，支持在项目内按状态及适用的分支条件过滤。

QwenPaw 任务群提交代码、启动流水线和部署测试环境使用原 `gitlab_endpoint` 的审批执行能力。两条连接应指向同一套 GitLab 项目标识。移除 `gitlab_read_endpoint` 并重启 Hub 后，查询恢复走已配置的 `gitlab_endpoint`。

## 隔离联调

准备一次性 PostgreSQL、Redis 和已安装测试依赖的 QwenPaw 检出。设置 `EAC_TEST_DATABASE`、`EAC_TEST_REDIS` 和 `EAC_TEST_QWENPAW_CHECKOUT`。可用 `EAC_TEST_QWENPAW_PYTHON` 指定 Python，默认使用检出的 `.venv/bin/python`。

```sh
go test -count=1 -v ./internal/pilot -run '^TestQwenPawLive$'
```

验收启用真实 Hub、EAC、GitLab 适配器和 TLS，并使用模拟目录、Jira、OA 与 GitLab API。用例覆盖私人智能体查询、GitLab 项目发现、过滤及分页、跨项目拒绝、订阅撤销、员工停用、令牌受众、持钥证明重放拒绝、OA 审批及回执对账。
