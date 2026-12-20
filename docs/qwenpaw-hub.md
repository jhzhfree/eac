# QwenPaw Hub 接入 EAC

QwenPaw 使用当前员工会话签发 RS256 工作负载令牌。EAC 核对签发方、服务受众、Hub 实例与员工登记，并通过 Hub 在线校验员工状态。Jira、OA 与 GitLab 分别使用 `/mcp/qwenpaw/jira`、`/mcp/qwenpaw/oa` 和 `/mcp/qwenpaw/gitlab`。Jira 支持项目发现、工单详情、近期列表和分页搜索。OA 支持查询工单、提交审批申请和查询回执。GitLab 支持项目发现、项目概览、合并请求和流水线。只读令牌最长有效 60 秒，OA 审批令牌最长有效五分钟，并在每次调用时核验持钥证明。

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

## 启用 Jira 分页搜索

1. 部署面向 Jira Data Center REST API v2 的 Jira 适配器。按项目配置独立的 EAC 业务凭据及具有相应项目读取权限的 Jira PAT。`origin` 支持 Jira 的上下文路径。Jira 使用系统信任的 CA 时可以省略 `caFile`。[适配器配置示例](../examples/jira/adapter.json)

   ```sh
   go build -o jira-adapter ./cmd/jira-adapter
   ./jira-adapter -listen 0.0.0.0:8080 -config /etc/eac/jira.json \
     -tls-cert /run/tls/adapter.crt -tls-key /run/tls/adapter.key
   ```

2. 使用现有 Jira 连接的 `GET /issues` 路由。新部署可参考 [Jira 连接配置](../examples/jira/octop-connectors.json)。已有部署在原地址更新适配器后，可在原 `jira` 系统提交 [分页搜索清单](../examples/jira/qwenpaw-search-manifests.json) 进行审核和激活。
3. 单独为获准员工批准 `search_jira_issues` 的 `both` 订阅，绑定对应项目账号和到期时间。员工在 **企业应用 → Jira** 加载项目后，会在获准项目看到分页搜索。详情、近期列表和搜索分别检查工具权限。

每页最多十张工单，可筛选最近 7、30 或 90 天更新的工单。`start_at` 默认 0，最大 990。结果按更新时间倒序、工单键升序排列。翻页时沿用原时间范围，期间更新工单可能改变实时列表。适配器从项目和时间范围生成固定查询，并核对每张返回工单的项目和工单键。

## 启用 OA 审批执行

1. 参照 [OA 适配器合同](octop-oa.md#oa-适配器合同) 配置业务账号、回执查询和审批写入路由。发布并激活 OA 申请工具 `submit_oa_processing`，为指定组织和环境启用 R2 策略。
2. 新登记员工时设置 `Device.RequireProof=true`。已有登记由运维发送 `Action=enableQwenPawProof`，`ID` 传原登记编号，`Version` 取当前版本。随后为员工批准处理工具订阅，处理账号与查询账号须对应同一项目。
3. 在 QwenPaw Hub 中启用 `eac_oa_processing_enabled`。审批人通过 EAC 管理台的 **审批与任务** 核对申请后批准。EAC 排队执行前再次复核员工、项目授权和原工具版本。停用员工或撤销授权会拦截尚未执行的申请。

EAC 按员工登记、项目、工单和工单版本识别重复申请。同一版本上改动动作或备注会产生冲突。Hub 保存原申请参数，查询状态时用原参数找回 EAC 申请。OA 写入结果未知时，EAC 用原申请编号查回执，核对编号、项目和员工后确认结果。审核和写入须在原授权有效期内完成，当前最长五分钟。

升级 EAC 和 Hub 后，可以为 OA 开启员工撤回、时间线和请求对账。三项工具使用原处理工具的授权及持钥证明，并核对原申请参数。撤回在审批台账中与派发竞争同一条记录。时间线返回公开事件类型和时间。运维人员可在 **审批与任务** 筛选员工请求对账的记录，并通过原回执核对处理结果。

申请过期、撤回或收到可信的 `NOT_APPLIED` 回执后，员工可通过原申请关联一份新申请。EAC 验证前序记录确属该员工、工单和动作，并为同一前序记录保留一个后继审批。新申请仍使用当前工单版本和独立审批。[确认未执行的适配器合同](octop-oa.md#oa-适配器合同)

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

移除 `gitlab_read_endpoint` 并重启 Hub 后，查询恢复走已配置的 `gitlab_endpoint`。

## 启用 GitLab 代码提交审批

1. 使用专用测试项目并保护基准分支及 `qwenpaw-test/*`。将测试分支的写权限限定给登记的执行账号。用 [流水线样例](../examples/gitlab/qwenpaw-test.gitlab-ci.yml) 配置测试运行器，并登记已审核的 CI 文件 SHA-256。
2. 在 GitLab 适配器对应项目下添加 `testChange`。配置独立的 EAC 业务密钥和有权限创建测试分支及提交单文件变更的项目 API 令牌。通用项目查询令牌负责读取基准分支、源码与提交回执。

   ```json
   {
     "eacSecretFile": "/run/secrets/plat-gitlab-change-key",
     "tokenFile": "/run/secrets/gitlab-project-101-change-token",
     "baseBranch": "main",
     "ciSha256": "<已审核的 .gitlab-ci.yml 的 SHA-256>",
     "files": ["src/pricing.py"]
   }
   ```

3. 将 [代码变更连接配置](../examples/gitlab/qwenpaw-change-connectors.json) 加入 `REST_CONNECTORS`，提供相应的 `REST_SECRETS`，登记 `gitlab-change` 系统。发布 [源码读取和提交工具](../examples/gitlab/qwenpaw-change-manifests.json)，启用员工工作负载持钥证明，再为员工批准对应项目的两项订阅。提交工具使用现有 R2 审核策略。
4. 在 QwenPaw 启用任务群 GitLab 测试交付，配置 `gitlab_change_endpoint` 为 `https://eac.example.org/mcp/qwenpaw/gitlab-change`。研发岗发起 **提交测试分支变更**，审核人在 EAC **审批与任务** 核对仓库、文件、原版本与替换内容后批准。

源码读取仅在任务准备期间开放，并限制在登记文件的十行窗口内。执行前，EAC 在线验证员工、岗位、项目和工具授权。适配器复核基准提交、文件最后提交及 CI 摘要，然后从已批准的版本创建 `qwenpaw-test/<任务执行编号>` 并提交单文件变更。基准或文件版本变化会阻止提交，任务群会显示版本冲突。

提交回包丢失时，适配器按隔离分支、原审批编号、变更摘要及父提交核对 GitLab 记录。任务群获得完整提交 SHA 后才能选择该变更启动测试流水线。EAC 为同一任务保留原审批记录，回执查询使用独立的读取请求。

## 启用 GitLab 测试流水线审批

1. 使用 GitLab 16.9 或更新版本的专用测试项目，保护 `qwenpaw-test/*` 分支，并将写权限限定给登记的执行账号。用 [流水线样例](../examples/gitlab/qwenpaw-test.gitlab-ci.yml) 配置两个作业和测试环境。样例要求 API 触发、隔离分支和审批 SHA，使用 `QWENPAW_EAC_PIPELINE_NAME` 作为流水线名称以便查回回执。冻结经审核的 CI 文件、使用专用测试运行器和测试部署凭据。修改 CI 文件后重新审核并登记原始文件的 SHA-256。
2. 在适配器配置的对应项目下添加 `testPipeline`。为测试能力配置独立的 EAC 凭据及有权限触发项目流水线和设置流水线变量的 GitLab API 令牌。查询令牌应能读取仓库、作业、制品和部署记录。

   ```json
   {
     "eacSecretFile": "/run/secrets/plat-gitlab-test-key",
     "tokenFile": "/run/secrets/gitlab-project-101-pipeline-token",
     "ciSha256": "<已审核的 .gitlab-ci.yml 的 SHA-256>",
     "unitJob": "unit_tests",
     "deployJob": "deploy_test",
     "environment": "test"
   }
   ```

3. 将 [测试连接配置](../examples/gitlab/qwenpaw-test-connectors.json) 加入 EAC，注入对应的 `REST_SECRETS`，登记 `gitlab-test` 系统。发布 [测试流水线清单](../examples/gitlab/qwenpaw-test-manifests.json)，为相应组织启用可审批 R2 的策略。为员工登记开启 `enableQwenPawProof`，授权两个测试工具使用相同项目账号。
4. Hub 配置 `gitlab_test_endpoint` 为 `https://eac.example.org/mcp/qwenpaw/gitlab-test`。新测试任务在 EAC **审批与任务** 中等待审核。审批与执行须在工作负载授权有效期内完成，当前最长五分钟。

员工令牌绑定任务编号和 GitLab 项目。EAC 在执行前向 Hub 确认发起人的项目和岗位授权，并复核自身的工具订阅。审批通过后，适配器检查保护分支的当前 SHA 与登记的 CI 摘要，再触发测试流水线。单测和部署作业均完成且 GitLab 有同一 SHA、作业和测试环境的成功部署记录时，任务群才显示完成。

EAC 为同一任务保存一个审批记录。触发回包丢失时按原调用编号对应的流水线名称、项目、分支和 SHA 核对回执，执行请求保持单次派发。任务群可以看到等待对账、失败原因及制品下载入口。生产发布使用 QwenPaw 的发布审批。

## 切换与回执查询

先升级 EAC，再启用 Hub 的 `gateway_cutover`。EAC 的工作负载校验携带当前服务地址，Hub 根据员工、任务及当前路由区分写入授权与回执查询授权。回退时使用同一台账，EAC 在 OA 申请入队与外部派发前复核执行路由，GitLab 派发复核原任务、项目、岗位及执行路由。

旧网关已返回流水线编号的任务可以使用 EAC 继续读取 GitLab。Hub 将该编号绑定在只读持钥凭证内，EAC 核对员工的工具订阅及项目授权，再按指定流水线、隔离分支和提交 SHA 查询原作业。只读凭证禁止提交代码、启动流水线与读取用于编写变更的源码。旧网关回执未核实时，继续查询原台账。[Hub 切换与回退步骤](https://github.com/jhzhfree/QwenPaw/blob/feature/qwenpaw-eac-integration/HUB_EAC_zh.md#切换与回退)

## 隔离联调

准备一次性 PostgreSQL、Redis 和已安装测试依赖的 QwenPaw 检出。设置 `EAC_TEST_DATABASE`、`EAC_TEST_REDIS` 和 `EAC_TEST_QWENPAW_CHECKOUT`。可用 `EAC_TEST_QWENPAW_PYTHON` 指定 Python，默认使用检出的 `.venv/bin/python`。

```sh
go test -count=1 -v ./internal/pilot -run '^TestQwenPawLive$'
```

验收启用真实 Hub、EAC、Jira 与 GitLab 适配器和 TLS，并使用模拟目录、Jira、OA 与 GitLab API。用例覆盖私人智能体查询、Jira 时间筛选和分页上限、GitLab 项目发现、跨项目拒绝、异常搜索结果、订阅撤销、员工停用、令牌受众、持钥证明重放拒绝、OA 审批及回执对账。审批模式覆盖 EAC 代码提交、文件版本变化、同一提交的测试审批、提交和测试回包丢失后对账、测试失败与任务群岗位撤销。

两种模式都核对 Jira 书签和 GitLab 收藏可从 Hub 本地引用导入。审批模式同时检查撤回与派发互斥、对账请求去重、时间线只返回公开字段，以及 OA 确认未执行后的新审批。

审批模式还读取一笔无 EAC 审批的原网关流水线回执，并验证同一只读凭证发起流水线时被拒绝。
