# EAC｜开源源码核查与选型验证

**文档编号** EAC-OSS-002　 **文档版次** V2.3　 **产品目标** V1.0

[产品总体技术规划](EAC_01_产品总体技术规划_V2.3.md) · [详细软件设计](EAC_02_详细软件设计_V2.3.md) · [产品规格书](EAC_03_产品规格书_V2.3.md)

> **V2.3 决议**　[独立产品仓库](https://github.com/jhzhfree/eac) 采用 [工程布局](engineering/02-Repository-Architecture.md)、[编码规范](engineering/03-Coding-Standard.md) 和 [发布门禁](engineering/04-Contribution-Release.md)。[ADR-001](engineering/01-Identity-Selection.md) 确认自托管 Casdoor。当前代码包含 Compose 基础组件和 Go 集成测试，业务模块按下文计划交付。

## 1. 阅读范围

本轮依据上传的《企业级 Agent 业务连接与身份治理平台_开源产品调研与技术选型_V1.0.md》第 4、5、7、8、9 章和 EAC V2.0 文档。核对 13 个外部仓库选定源码、单测或集成测试，以及两个工作区仓库。链接固定到实际读取的提交。源码观察只说明相应文件的行为或测试意图，不能代替打包、运行、压测或生产安全审查。原 13 个外部参考项目未做构建与联调。Arcade 与 ToolHive 暂留后续专项，未作为本轮决策依据。

许可证来自对应提交仓库根文件，不涵盖所有子目录、镜像、商标、云服务或商业模块。Nango 为 ELv2，单列为可读源码参考。Go SDK 处于许可过渡期。OpenBao 为 MPL-2.0。产品采用前逐文件核对 NOTICE、再分发和修改义务，生成真实依赖清单。以下只记录设计观察，没有引入上游实现。

## 2. 源码证据

### S01　IBM ContextForge

提交 `7e8c1a31afd32dc372573d57e5477f9742c8361d`　[Apache-2.0](https://github.com/IBM/mcp-context-forge/blob/7e8c1a31afd32dc372573d57e5477f9742c8361d/LICENSE)

- [server_service.py · 435-512](https://github.com/IBM/mcp-context-forge/blob/7e8c1a31afd32dc372573d57e5477f9742c8361d/mcpgateway/services/server_service.py#L435-L512)
- [tool_service.py · 5958-6014](https://github.com/IBM/mcp-context-forge/blob/7e8c1a31afd32dc372573d57e5477f9742c8361d/mcpgateway/services/tool_service.py#L5958-L6014)
- [tool_service.py · 6506-6520](https://github.com/IBM/mcp-context-forge/blob/7e8c1a31afd32dc372573d57e5477f9742c8361d/mcpgateway/services/tool_service.py#L6506-L6520)
- [test_tool_service_validation_policy.py · 185-241](https://github.com/IBM/mcp-context-forge/blob/7e8c1a31afd32dc372573d57e5477f9742c8361d/tests/unit/mcpgateway/services/test_tool_service_validation_policy.py#L185-L241)

**代码观察**　服务关联实体前有可见性检查。调用路径含预处理钩子，并为受信路径定义跳过预处理的参数。单测覆盖描述变更、上游原文与策略拒绝后的停用。

**EAC 决策**　将多个能力组合为虚拟服务。保留上游原文和展示名的独立摘要。把授权、审批和幂等放在唯一可出站的 EAC 执行入口，插件只作辅助。未推断上游存在绕过漏洞。

### S02　WSO2 Identity Server

提交 `de6d2e0a7aaf45921c5efd96d9f671353716aa83`　[Apache-2.0](https://github.com/wso2/product-is/blob/de6d2e0a7aaf45921c5efd96d9f671353716aa83/LICENSE)

- [AgentSharingSuccessTest.java · 136-213](https://github.com/wso2/product-is/blob/de6d2e0a7aaf45921c5efd96d9f671353716aa83/modules/integration/tests-integration/tests-backend/src/test/java/org/wso2/identity/integration/test/rest/api/server/agent/sharing/management/v1/AgentSharingSuccessTest.java#L136-L213)
- [AgentSharingFailureTest.java · 97-172](https://github.com/wso2/product-is/blob/de6d2e0a7aaf45921c5efd96d9f671353716aa83/modules/integration/tests-integration/tests-backend/src/test/java/org/wso2/identity/integration/test/rest/api/server/agent/sharing/management/v1/AgentSharingFailureTest.java#L97-L172)

**代码观察**　集成测试覆盖向指定组织共享和取消共享，以及空清单、无效策略和不支持的变更路径。

**EAC 决策**　组织共享限定在同一租户。允许看见 Agent 元数据不产生调用授权。跨组织规则单验。测试描述不证明所有发行版可用。

### S03　WSO2 API Manager

提交 `372d7dace8f2c618b5db0d2a04c54c3946753d64`　[Apache-2.0](https://github.com/wso2/product-apim/blob/372d7dace8f2c618b5db0d2a04c54c3946753d64/LICENSE)

- [APIProductLifecycleTest.java · 151-161](https://github.com/wso2/product-apim/blob/372d7dace8f2c618b5db0d2a04c54c3946753d64/all-in-one-apim/modules/integration/tests-integration/tests-backend/src/test/java/org/wso2/am/integration/tests/apiproduct/lifecycle/APIProductLifecycleTest.java#L151-L161)
- [OnHoldSubscriptionWorkflowIdTestCase.java · 85-96](https://github.com/wso2/product-apim/blob/372d7dace8f2c618b5db0d2a04c54c3946753d64/all-in-one-apim/modules/integration/tests-integration/tests-backend/src/test/java/org/wso2/am/integration/tests/restapi/testcases/OnHoldSubscriptionWorkflowIdTestCase.java#L85-L96)

**代码观察**　两个测试分别检查 API 产品发布的工作流状态和挂起订阅的工作流引用。

**EAC 决策**　拆开版本审核、服务订阅和逐请求审批。三者分别有编号、有效期与责任人。

### S04　Higress MCP Server

提交 `6bfed3cca17398308f2ffda19337a876aa5520af`　[Apache-2.0](https://github.com/higress-group/higress/blob/6bfed3cca17398308f2ffda19337a876aa5520af/LICENSE)

- [auth_test.go · 130-207](https://github.com/higress-group/higress/blob/6bfed3cca17398308f2ffda19337a876aa5520af/plugins/golang-filter/mcp-server/auth_test.go#L130-L207)
- [auth_test.go · 307-345](https://github.com/higress-group/higress/blob/6bfed3cca17398308f2ffda19337a876aa5520af/plugins/golang-filter/mcp-server/auth_test.go#L307-L345)

**代码观察**　Go 测试分别覆盖请求头拒绝未认证写入、认证后处理请求体、数据库服务缺少凭证时拒绝。

**EAC 决策**　把缺凭证、缺身份、请求体分段和流式调用放入每种网关的相同测试集。不得据此推定业务审批已经实现。

### S05　Higress OpenAPI 转换器

提交 `4c2d995483f36f256c83f6ed758a7e8e93b27a0b`　[Apache-2.0](https://github.com/higress-group/openapi-to-mcpserver/blob/4c2d995483f36f256c83f6ed758a7e8e93b27a0b/LICENSE)

- [converter.go · 95-122](https://github.com/higress-group/openapi-to-mcpserver/blob/4c2d995483f36f256c83f6ed758a7e8e93b27a0b/pkg/converter/converter.go#L95-L122)
- [converter.go · 256-316](https://github.com/higress-group/openapi-to-mcpserver/blob/4c2d995483f36f256c83f6ed758a7e8e93b27a0b/pkg/converter/converter.go#L256-L316)
- [converter_test.go · 173-227](https://github.com/higress-group/openapi-to-mcpserver/blob/4c2d995483f36f256c83f6ed758a7e8e93b27a0b/pkg/converter/converter_test.go#L173-L227)

**代码观察**　转换器按名称排序工具，处理操作与参数，并能读取 x-defaultCredential 和 defaultCredential 扩展。

**EAC 决策**　仅生成候选，导入阶段清除凭证和敏感示例。名称冲突、外部引用、未批准地址或不支持的结构不得静默发布。

### S06　Nango

提交 `c6ee75a9999e8e84388028ef3bff4a7b13924855`　[Elastic License 2.0](https://github.com/NangoHQ/nango/blob/c6ee75a9999e8e84388028ef3bff4a7b13924855/LICENSE)

- [refresh.ts · 71-78](https://github.com/NangoHQ/nango/blob/c6ee75a9999e8e84388028ef3bff4a7b13924855/packages/shared/lib/services/connections/credentials/refresh.ts#L71-L78)
- [refresh.ts · 447-477](https://github.com/NangoHQ/nango/blob/c6ee75a9999e8e84388028ef3bff4a7b13924855/packages/shared/lib/services/connections/credentials/refresh.ts#L447-L477)

**代码观察**　凭证刷新合并进程内并发，使用有期限的锁并在取锁后重读。源码注释说明多 Redis 和故障限制。

**EAC 决策**　参考并发处理思路，独立实现带版本条件的持久化更新。禁止直接复制或默认捆绑 ELv2 代码。

### S07　Composio TypeScript SDK

提交 `0a6888f5e376e3adc1f501f1ce5a19fc1a8f5221`　[MIT](https://github.com/ComposioHQ/composio/blob/0a6888f5e376e3adc1f501f1ce5a19fc1a8f5221/LICENSE)

- [ConnectedAccounts.ts · 238-256](https://github.com/ComposioHQ/composio/blob/0a6888f5e376e3adc1f501f1ce5a19fc1a8f5221/ts/packages/core/src/models/ConnectedAccounts.ts#L238-L256)
- [ConnectedAccounts.ts · 599-613](https://github.com/ComposioHQ/composio/blob/0a6888f5e376e3adc1f501f1ce5a19fc1a8f5221/ts/packages/core/src/models/ConnectedAccounts.ts#L599-L613)
- [ConnectedAccounts.ts · 783-813](https://github.com/ComposioHQ/composio/blob/0a6888f5e376e3adc1f501f1ce5a19fc1a8f5221/ts/packages/core/src/models/ConnectedAccounts.ts#L783-L813)

**代码观察**　SDK 提供发起账号连接、刷新、启用和停用等独立操作。仅核对客户端层。

**EAC 决策**　分离认证配置、业务账号连接和准入授权。不得从 SDK 推断服务端凭证存储与许可。

### S08　agentgateway

提交 `a2b0f71aad9b47d0ebe1a9572dfc5ca91155b509`　[Apache-2.0](https://github.com/agentgateway/agentgateway/blob/a2b0f71aad9b47d0ebe1a9572dfc5ca91155b509/LICENSE)

- [listcache.rs · 21-32](https://github.com/agentgateway/agentgateway/blob/a2b0f71aad9b47d0ebe1a9572dfc5ca91155b509/crates/agentgateway/src/mcp/listcache.rs#L21-L32)
- [listcache.rs · 65-86](https://github.com/agentgateway/agentgateway/blob/a2b0f71aad9b47d0ebe1a9572dfc5ca91155b509/crates/agentgateway/src/mcp/listcache.rs#L65-L86)
- [rbac.rs · 53-63](https://github.com/agentgateway/agentgateway/blob/a2b0f71aad9b47d0ebe1a9572dfc5ca91155b509/crates/agentgateway/src/mcp/rbac.rs#L53-L63)

**代码观察**　目录页键包含方法、游标和分区。缓存位于过滤之前。被检查的授权集合在没有规则时返回 true，此处仅为局部函数语义。

**EAC 决策**　缓存命中仍需过滤。EAC 没有显式 grant 时拒绝，网关允许不能替代应用授权。

### S09　MCP Go SDK

提交 `078a35db0d4dfca7b6746fa1c5602319003738bf`　[Apache-2.0 / MIT 过渡，文档另述](https://github.com/modelcontextprotocol/go-sdk/blob/078a35db0d4dfca7b6746fa1c5602319003738bf/LICENSE)

- [auth.go · 114-162](https://github.com/modelcontextprotocol/go-sdk/blob/078a35db0d4dfca7b6746fa1c5602319003738bf/auth/auth.go#L114-L162)
- [streamable.go · 632-639](https://github.com/modelcontextprotocol/go-sdk/blob/078a35db0d4dfca7b6746fa1c5602319003738bf/mcp/streamable.go#L632-L639)
- [streamable_test.go · 1858-1880](https://github.com/modelcontextprotocol/go-sdk/blob/078a35db0d4dfca7b6746fa1c5602319003738bf/mcp/streamable_test.go#L1858-L1880)

**代码观察**　Bearer 中间件使用外部验证器。会话已有非空 userID 时比对请求身份，单测构造了跨用户会话访问场景。

**EAC 决策**　有状态配置强制设置隔离标识并另校验应用与服务，禁用共享空标识。DPoP 另走持有证明校验。

### S10　OpenFGA

提交 `aba82634ceb31e8bde33b9a07c4f176b37290e7d`　[Apache-2.0](https://github.com/openfga/openfga/blob/aba82634ceb31e8bde33b9a07c4f176b37290e7d/LICENSE)

- [check.go · 182-223](https://github.com/openfga/openfga/blob/aba82634ceb31e8bde33b9a07c4f176b37290e7d/pkg/server/commands/check.go#L182-L223)
- [check.go · 292-312](https://github.com/openfga/openfga/blob/aba82634ceb31e8bde33b9a07c4f176b37290e7d/pkg/server/commands/check.go#L292-L312)

**代码观察**　Check 查询组装关系、上下文元组和一致性参数，执行前检查输入。

**EAC 决策**　复杂关系可选调用，显式记录模型版本。关系元组只能来自已验证的服务端上下文。

### S11　OPA

提交 `3acfb66c664fc85f7f38f0835d83170265c8f8fe`　[Apache-2.0](https://github.com/open-policy-agent/opa/blob/3acfb66c664fc85f7f38f0835d83170265c8f8fe/LICENSE)

- [opa.go · 302-346](https://github.com/open-policy-agent/opa/blob/3acfb66c664fc85f7f38f0835d83170265c8f8fe/v1/sdk/opa.go#L302-L346)
- [opa.go · 363-377](https://github.com/open-policy-agent/opa/blob/3acfb66c664fc85f7f38f0835d83170265c8f8fe/v1/sdk/opa.go#L363-L377)

**代码观察**　SDK 决策参数含决策 ID 和严格内置函数错误开关。

**EAC 决策**　保留决定编号，未定义、错误、超时均不授予权限，策略包只允许批准过的摘要。

### S12　OpenBao

提交 `b50e8b418b897581105bb42db67176a40f42234d`　[MPL-2.0](https://github.com/openbao/openbao/blob/b50e8b418b897581105bb42db67176a40f42234d/LICENSE)

- [expiration.go · 954-965](https://github.com/openbao/openbao/blob/b50e8b418b897581105bb42db67176a40f42234d/internal/vault/expiration.go#L954-L965)
- [expiration.go · 1261-1276](https://github.com/openbao/openbao/blob/b50e8b418b897581105bb42db67176a40f42234d/internal/vault/expiration.go#L1261-L1276)
- [expiration.go · 1485-1500](https://github.com/openbao/openbao/blob/b50e8b418b897581105bb42db67176a40f42234d/internal/vault/expiration.go#L1485-L1500)

**代码观察**　租约管理器有注册、续期、吊销入口。

**EAC 决策**　凭证代理区分可租赁秘密和静态秘密，后者不能因为引用有期限而宣称后端已撤销。

### S13　Apache Camel

提交 `8106c77c1ca7e3a8d345f8963701d7b8e314332e`　[Apache-2.0](https://github.com/apache/camel/blob/8106c77c1ca7e3a8d345f8963701d7b8e314332e/LICENSE.txt)

- [JpaIdempotentConsumerTest.java · 80-121](https://github.com/apache/camel/blob/8106c77c1ca7e3a8d345f8963701d7b8e314332e/components/camel-jpa/src/test/java/org/apache/camel/processor/jpa/JpaIdempotentConsumerTest.java#L80-L121)
- [JpaIdempotentConsumerTest.java · 121-164](https://github.com/apache/camel/blob/8106c77c1ca7e3a8d345f8963701d7b8e314332e/components/camel-jpa/src/test/java/org/apache/camel/processor/jpa/JpaIdempotentConsumerTest.java#L121-L164)

**代码观察**　JPA 示例测试检查重复消息过滤以及失败交换的记录行为。

**EAC 决策**　可选隔离适配器只做协议转换。消息去重与下游写入防重分别处理，业务回执不明确时先对账。

### S14　现有 Agent IAM

提交 `db79cc48387866f9119f8013a383d4335467a6ee`　工作区仓库，复用前另核权属

- [Api.java · 34-60](https://github.com/jhzhfree/agent-iam/blob/db79cc48387866f9119f8013a383d4335467a6ee/control-plane/src/main/java/io/agentiam/Api.java#L34-L60)

**代码观察**　已有 Agent 和应用绑定、撤销、API Key 与注册邀请路径。

**EAC 决策**　迁移到 Go 内置 IAM，旧应用绑定映射为权限上限，未经复核不扩大到所有新实例。

### S15　现有 Enterprise MCP

提交 `feb2d80141347f2b9f493691b392f35915f5ac13`　工作区仓库，复用前另核权属

- [ApprovedWrites.java · 24-52](https://github.com/jhzhfree/enterprise-mcp/blob/feb2d80141347f2b9f493691b392f35915f5ac13/backend/src/main/java/io/enterprisemcp/runtime/ApprovedWrites.java#L24-L52)

**代码观察**　已有代码区分等待审核、执行中和未知，并仅传入获批参数。未知结果在该路径使用 502。

**EAC 决策**　保留状态语义。新版 REST 对已登记且不确定的写入返回 202 和查询号，旧客户端按 profile 适配，禁止将旧 502 自动重试。

### 2.1 本版基础组件验证边界

**本轮局部验证**　已在独立 PostgreSQL 17.6 实例执行详细设计第 8.2 节的两表及索引示例。正常记录可写入，重复幂等键、跨租户和跨主体引用、长度不足的摘要均被约束拒绝。未执行完整应用迁移、生产压测、HA 切换或完整 EAC 应用联调。

本版新增 Casdoor v4.37.0 专项核对，原 S01–S15 编号保持稳定。独立测试使用发布镜像，未编译上游源码。根许可证不覆盖所有子目录和镜像内容，分发前须核查 ee 等目录、依赖及相应授权。

| 验证项 | 检查方法 | 通过条件 |
|---|---|---|
| Casdoor 授权边界 | 分别送入 ID Token、错误受众、未知客户端及正确机器令牌 | 只有已绑定且获授权的机器能调用目标资源 |
| 令牌与撤权 | 测试未知 kid、签名轮换、内省超时和实例停用 | 必须在线确认时拒绝，分别报告 EAC 撤权及 Casdoor 状态同步延迟 |
| PostgreSQL 故障演练 | 领取任务后切主，模拟回执丢失，隔离恢复并重放 WAL | 旧主和旧租约不能写回，业务未决记录得到核对，记录实际 RPO/RTO |
| Redis 故障 | 清空测试缓存并模拟防重放不可用 | 不丢业务账本，依赖防重放的请求被拒绝 |

## 3. P0 实验方案与决议模板

**实验状态**　以下均为待执行用例。先锁定可发布的 tag、镜像摘要和配置，核对与源码样本的差异。不得直接部署未审查的开发分支。

1. 准备隔离环境 A 和 B。A 使用原生 Go，B 使用 ContextForge 适配器。复用同一组脱敏工单样例、身份源、策略、后端延迟和数据库规格，分开账本。禁用对生产写流量的镜像回放。
2. 创建两租户、两个不同权限的实例和两位授权员工。准备查询、普通创建、敏感申请、已停用工具各一项。为每次请求记录是否真正到达后端。
3. 在每个入口覆盖目录、直调、旧会话、委托、错误受众、撤权、上游漂移、断连、插件缺失和网关备用路径。任一未授权业务请求到达下游即淘汰该配置。
4. 对已通过的配置进行 50 并发同键测试、写后断连和恢复。再运行 1,000 主体、1,000 能力的只读基准，3 个运行副本各 4 vCPU / 8 GiB，20ms / 2KB 模拟响应，预热 5 分钟，稳态 30 分钟，合计 300 RPS。单独计量额外网关、数据库和身份组件的资源成本。以同次追踪跨度计算平台附加 p95，目标 ≤100ms。
5. 核对可重复部署、离线升级、配置回退、许可证和维护工时。若 ContextForge 缺少必要信任边界，保留 Go 原生；若现有客户有明确需求，再按相同条件测 Higress 或 agentgateway。不得通过取消审计或降低授权要求换取性能。

| 决议记录字段 | 必填证据 |
|---|---|
| 版本 | 提交、tag、镜像摘要、配置摘要、客户端和协议版本 |
| 功能 | AT 编号、预期、实际、后端计数、调用号、脱敏证据 |
| 指标 | p50/p95/p99、错误率、CPU、内存、连接数、撤权最大延迟、单位成功调用成本 |
| 故障 | 被拒绝路径、恢复方式、配置漂移时长、过期租约处理 |
| 结论 | 采用、补测或淘汰，列出维护人、风险、回退方法及复核日期 |

## 4. 增补要求追溯

| 需求 | 设计主题 | 源码 | 技术回归 | 业务验收 |
|---|---|---|---|---|
| ORG-01 | 平台与责任组织 | S02、S14 | TC-25 | AT-18 |
| BRK-01 | 出站凭证代理 | S07、S12 | TC-26 | AT-19 |
| BRK-02 | 连接刷新与撤销 | S06、S12 | TC-27 | AT-20 |
| PRT-01 | 服务门户 | S03、S08 | TC-28 | AT-21 |
| PRT-02 | 服务订阅 | S03 | TC-29 | AT-22 |
| PRT-03 | 测试沙箱 | S04、S05 | TC-30 | AT-23 |
| IMP-01 | 安全导入 | S05 | TC-31 | AT-24 |
| FED-01 | 上游漂移 | S01 | TC-32 | AT-25 |
| GAT-01 | 发布同步 | S01、S04 | TC-33 | AT-26 |
| POL-08 | 复合策略 | S08、S10、S11 | TC-34 | AT-27 |
| RUN-12 | 会话与分页隔离 | S08、S09 | TC-35 | AT-28 |
| AUD-06 | 业务身份追溯 | S13、S15 | TC-36 | AT-29 |

## 5. Casdoor 专项复核

- [初始化](https://github.com/casdoor/casdoor/blob/v4.37.0/object/init.go) 与 [导入](https://github.com/casdoor/casdoor/blob/v4.37.0/object/init_data.go) 支持首次管理员配置与只创建新数据。不要依赖重启覆盖既有记录。
- [机器授权](https://github.com/casdoor/casdoor/blob/v4.37.0/object/token_oauth.go) 和 [JWT](https://github.com/casdoor/casdoor/blob/v4.37.0/object/token_jwt.go) 对应测试中的客户端身份和资源参数。使用不同 resource 可取得不同受众的有效签名，必须进行资源端校验。
- [上游版本](https://github.com/casdoor/casdoor/tree/v4.37.0) 与 Compose 的镜像摘要分别留档。源码标签与镜像的供应链一致性仍需构建证明。

在 Linux 容器环境执行 deploy/compose/check.sh，四服务健康，业务库 SELECT 与缓存 PONG 成功。测试覆盖发现、JWKS、RS256 签名、主体与有效期、受众负例和错误秘密，Casdoor 重启后复测通过。没有对完整 EAC 应用、生产证书、Web 登录、移动端 PKCE、持有证明、断网、HA 或容量作通过结论。
