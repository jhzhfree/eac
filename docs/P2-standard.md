# EAC V0.2 Standard 操作与验收记录

本轮在单企业、单环境部署中使用仓库内独立工单服务完成联调。下表对应[功能清单](EAC_05_功能清单_V2.3.md)中的 21 个 P2 条目和 3 个跨阶段条目。表内记录实现范围，客户验收和仍未覆盖的场景见末节。

## 启动与复测

沿用[试点手册](P1-pilot.md)中的 Linux、Go、Node、Compose、Casdoor 和本地角色设置。请使用隔离开发环境。启动会重建服务，测试会激活全局测试策略、登记实例、轮换试点凭据、写入工单并保留审计数据。不要在客户环境运行这些测试。

```sh
make standard
curl -fsS http://127.0.0.1:19090/readyz
make standard-test
CHROMIUM_PATH=/usr/bin/chromium make standard-mobile-test
make pilot-test
```

管理台位于 http://127.0.0.1:19090/ 。移动测试需要已安装的 Chromium，按本机位置调整路径。移动测试包含标准接口用例。完毕后 `make pilot-stop` 停服务并保留数据卷。

故障注入使用**另外一套一次性** PostgreSQL 和 Redis。指定可建 schema 的空库及隔离的无密码本机测试缓存，结束后销毁测试实例。普通 `make check` 未配置这两个变量时会跳过相关集成测试。

```sh
export EAC_TEST_DATABASE='postgres://postgres@127.0.0.1:55432/postgres?sslmode=disable'
export EAC_TEST_REDIS='127.0.0.1:56379'
make standard-integration
```

升级前备份三个数据库、部署配置、`.env` 和 `.local`，保留相匹配的 `PILOT_STORAGE`。首次启动自动生成该密钥，用于保护请求、结果及业务令牌。密钥丢失将无法解密历史数据。回滚前停止受理，核查在途及 UNKNOWN 工单，恢复匹配的快照和密钥并复核撤权，避免重复投递。

## 受控写入操作顺序

1. 运维人员邀请实例时设 `Device.RequireProof=true`。客户端保存 Ed25519 私钥，用公钥登记并签名挑战。每次生成新的 DPoP 证明，绑定方法、公开 URL、凭据摘要、签发时间和唯一编号。JWT 需匹配 `cnf.jkt`，API Key 使用登记公钥。示例见[联调脚本](../tests/standard/check.mjs)中的 `headers` 和 `machine`。
2. 作者在 `POST /admin/v1/commands` 提交 `policyDraft`，例如 `{"Environment":"test","MaxRisk":"R2","DeniedTools":[]}` 作为 Policy 字段。审查人执行 `policyApprove`，运维人员执行 `policyActivate`。命令带当前 Version 和变更原因。该策略影响整套部署，启用前核对环境及其他已有授权。
3. 登记系统和服务，提交 `submit` 候选修订，分权批准、激活，再为指定实例、修订、业务账号及期限申请并批准调用授权。若以自然人身份委托，由本人登录发起 `delegate`，审批通过后在调用中带 `X-Delegation`。单独传用户名无法获得权限。
4. 用 `POST /admin/v1/preview` 预览目标，例如 `{"ID":"desk/submit","Grant":{"Instance":"agent-a","Action":"invoke"}}`。预览不会签发权限。向 `POST /v1/call/desk/submit` 发送 `{"title":"更换值班设备","key":"change-001"}`。HTTP 202 表示等待审批。相同幂等键与不同内容冲突。旧 `create` 属于 R1，要求强审批的系统应撤销旧写授权并停用该工具。
5. 审查人在 `GET /admin/v1/jobs` 核对主体、委托人、责任人、修订、账号、项目、摘要、参数、风险及截止时间。列表优先展示待批，最多 200 条。向 `POST /admin/v1/decisions` 提交 ID、Digest、Action 与 Reason。决定使用 `approve` 或 `reject`，运维可在出站前 `cancel`。审批窗口最长 10 分钟。批准后仍需执行时复核。
6. 通过 `GET /v1/status/{id}` 查终态。遇到 UNKNOWN 先查原调用回执，运维可用同一决定接口提交 `reconcile` 并填写原因。查不到回执时保持未知，禁止换键重发。异步查询用 `Prefer: respond-async`，结果引用在完成后有效 10 分钟，下载时再验权限。过期 24 小时后后台清理符合条件的请求密文，保留待对账和出站中的记录。

## 功能与代码对应

| 编号 | 本轮交付及边界 | 主要实现或验证 |
|---|---|---|
| CON-05、IMP-01 | `POST /admin/v1/imports` 接收 Version、System、Service、OperationID 和 Document。只接收最多 30000 字节的 OpenAPI 3 JSON 文档，选择 GET 或 POST /tickets 映射到 list 或 submit。拒绝引用、敏感示例、默认凭据、扩展、重名操作及不支持的结构。进入候选修订评审 | catalog.go、review.go、catalog_test.go |
| CON-06 | Go Connector 接口执行受控模板，绑定已审修订和后端配置摘要。未打包选配 Camel | connector.go、catalog.go |
| CAP-02 | MCP resources/list、resources/read、prompts/list 和 prompts/get 提供只读契约与固定提示模板。访问时重查发现及调用权限 | catalog.go、check.mjs |
| IAM-06 | 强制实例拒绝 Bearer 降级，Redis 防重放 | auth.go、check.mjs |
| IAM-08 | Casdoor OIDC 按 issuer 与 sub 显式映射，会话隔离，校验 nonce | auth.go、broker_test.go |
| POL-05、POL-06、POL-08 | 只读预览、版本审批、拒绝优先。组织、关系、环境、账号、风险上限和禁用工具共同约束。内置 Go 规则及可替换 PolicyEvaluator，评估错误拒绝，未部署 OPA | policy.go、policy_test.go |
| RUN-06、IAM-07 | R2 请求摘要绑定、禁止自审、重复决定防重、直接与委托授权分别复核 | jobs.go、check.mjs |
| RUN-07、RUN-08 | PostgreSQL 队列、租约与递增执行编号、出站前有限重试、取消、按回执恢复 | jobs.go、recovery_test.go |
| RUN-10 | 加密结果及过期引用，撤权后禁止下载 | jobs.go、check.mjs |
| AUD-04、AUD-06 | 审计按主体、资源、状态、调用号和日期过滤。可关联平台、实例、委托人、账号、修订及工单号。按页导出并留痕 | operations.go、jobs.go |
| OBS-01、OBS-03 | 工作台与告警计数覆盖待批、积压、未知结果、认证失败、连接器失败、审计及撤销延迟。由管理台查询，无外部通知渠道 | operations.go、管理台 |
| OPS-05 | 中英文界面，协议码保持稳定，构建检查 169 条文案 | web/apps/console |
| BRK-02 | 业务 OAuth 回调、令牌加密、刷新与撤销并发保护，远端撤销待确认时本地阻断 | broker.go、broker_test.go |
| PRT-03 | `POST /admin/v1/sandbox` 使用 `{"Profile":"sandbox","Operation":"list","Input":{}}`，固定测试身份和样例，无生产网络调用 | catalog_test.go |
| MOB-01、MOB-02、MOB-03 | 移动 Web 查看待办、进度及告警，断网限制审批，停用需二次确认并返回审计记录号。单企业部署无在线切租户 | tests/standard/mobile.mjs、管理台 |

Go 文件位于 [internal/pilot](../internal/pilot)，端到端用例位于 [tests/standard](../tests/standard)。

## 企业接入与运维

- 企业目录由 Casdoor 对接。部署时同步配置 ISSUER、IDP_INTERNAL、ORIGIN、客户端回调和证书。通过 USER_ROLES 指定 `{"https://id.example#stable-sub":"reviewer@desk"}`。Compose 对应 PILOT_USERS。仅本机 test 配置保留短主体名兼容。不要按邮箱或同名账号合并身份。随仓库提供的本机角色凭据仅供开发联调。
- 可选 BUSINESS_OAUTH 以 JSON 注入单个业务账号的 Account、ClientID、Secret、Authorize、Token、Revoke 和 Scopes。三个端点均使用 HTTPS。回调地址为公开 ORIGIN 下的 `/admin/v1/connections/callback`。全局运维人员通过 `GET /admin/v1/connections` 查询，使用其下的 `POST /authorize` 和 `POST /revoke` 授权或撤销。登录身份和业务连接分开管理。不要把密钥提交到 Git。
- 通过 `GET /admin/v1/alerts` 观察异常。审计员使用 `GET /admin/v1/events?page=0&limit=30&export=1` 导出当前页 JSON，单页最多 500 条。可选 actor、resource、status、trace、from 和 until，时间使用 RFC3339，含起点不含终点。导出期间持续有新事件时分页可能移动。

## 验收结论

- 本地通过 Go vet、全包测试、PostgreSQL 17.6 与 Redis 7.4.5 集成、Vue 构建、标准接口和 Chromium 390×844 移动回归。P1 回归含 Casdoor JWT、官方 MCP SDK 及 50 次并发写入只产生一张工单。
- AT-09、AT-14 验证了摘要不符、重复决定、批准后撤权或撤回委托以及停用后拒绝旧凭据。AT-10、AT-29 通过工单提交后中断 HTTP 响应、重建应用对象、拒绝旧执行编号及回查原工单验证恢复。未做整机掉电演练。
- AT-20 使用 TLS 测试服务覆盖 PKCE、回调重放与撤销期间迟到刷新。AT-23、AT-24、AT-27 覆盖沙箱越界、受限导入及策略失败拒绝。AT-15 已覆盖断网、恢复联网审批、重复决定及紧急停用。另用 12 秒委托覆盖离线期间过期，重连后页面提示刷新，服务端返回 409，任务进入 EXPIRED。跨租户切换仍待实现及验证。
- 外部验收单列。客户目录、真实业务 OAuth、ITSM/OA、客户集群撤权传播 ≤5 秒（NFR-05）均未实测。当前按企业分开部署，未提供同一会话跨企业切换、共享库多租户或多副本高可用保证。客户验收前应保留这些开放项。
