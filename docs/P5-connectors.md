# P5 · V1.1 通用业务连接与动态能力管理

后续扩展见 [P5.1 · V1.1 扩展开发及验收](P5.1-connectors.md) 支持动态跨区 Worker、R2 异步审批写、多业务账号和嵌套 OpenAPI 模型。仓库内测试通过，独立多主机和客户实机验收单列。 本文保留 P5 初版边界。

交付状态为开发版，仓库内功能验收通过。沿用 V2.3 功能编号，V1.0 的生产发布门禁及历史压测结果独立保留。

## 范围

| 需求 | 本阶段交付 | 边界 |
| --- | --- | --- |
| CON-01～04、OP-06 | 每系统独立 HTTPS 连接池、凭据引用、CIDR、路由清单、GET 探测、配置摘要 | 每系统一个账号和项目，限网关本地区。部署管理员配置端点 |
| OP-01～03 | 版本化输入输出、参数映射、主体与项目校验、输出投影、REST 与 MCP 同源发现 | 支持受限标量与对象列表。上游仍须执行业务授权 |
| OP-04 | 同键并发去重、请求号、回执验证、UNKNOWN 只读对账 | R1 同步写。须由上游提供同键幂等和按请求号查询能力 |
| OP-05 | 结构校验、模拟映射、独立 HTTPS 测试服务 | 模拟映射不出站，客户测试环境另验 |
| CON-05、IMP-01 | OpenAPI 3.0.x、3.1.x 内联 JSON 选择单个 operationId，生成待审候选 | 不解析 YAML、引用、组合类型、外部地址或文档内认证 |
| 发布与调用 | 保留审核、激活、灰度、授权、限流、审计、熔断。Go SDK 增加 Records、ReceiptID | 旧工单、联邦与跨区 Worker 可沿用原链路。动态契约暂不走 Worker、异步队列及 R2 审批写 |

## 用资产系统接入

1. 部署人员复制 [连接器示例](../examples/assets/connectors.json)，把示意域名、网段、账号、项目、探测路径和业务路径改成获批值。密钥单独经运行环境注入。部署前确认 HTTPS 证书、DNS、网络区与业务授权。示例域名不会提供在线服务。
2. 将完整配置 JSON 作为 `REST_CONNECTORS`，将密钥保管系统输出的 JSON 字典作为 `REST_SECRETS`。字典键对应 `secretRef`，示例为 `assetKey`。值为至少 32 字节的业务凭据。禁止将其写入仓库、OpenAPI 或控制台。`bearer` 使用 Authorization，`apiKey` 使用 X-API-Key。不同系统使用不同账号和凭据引用，账号不得与旧 ACCOUNTS 重名。
3. 本地 Compose 的 `deploy/compose/pilot.yaml` 已接收这两个变量。生产网关通过 `RUNTIME_ENV` 注入。更新配置后重建网关容器，确保所有副本配置一致。纯动态模式可省略 BACKEND、NETWORK 和 ACCOUNTS。试点 Compose 仍默认启动兼容工单服务。
4. 在「业务系统」登记 `assets`，使用网关所在环境和网络区。审核员从工作台执行只读探测。只读接入应删除写路由。启用写入需同时设置 `ENABLE_WRITES=yes`、`idempotent=true` 及每条写路由的非空对账路径前缀。该声明代表部署人员已验证上游幂等，健康检查本身无法证明此能力。
5. 申请人在「标准工具」填写系统 `assets`、服务 `inventory`，上传 [OpenAPI 示例](../examples/assets/openapi.json)，选 `lookup` 或 `enable`，每次生成一项。也可在「能力发布」选择已批准路由并填写契约。原始 JSON 文档上限 30,000 字节。导入接口 `POST /admin/v1/imports` 接收 System、Service、OperationID、Version 和 Document，Document 可为对象或原始 JSON 字符串。系统注册连接器后自动选择通用解析。成功返回 HTTP 201，状态为 pending。
6. 展开审核详情核对新旧修订、方法、路径、映射和输出白名单。使用虚构参数做模拟测试。要调整已导入字段，选择「复制为新修订」，修改后重新送审。审核员与申请人必须分离。审核通过后由操作员激活，再为实例申请并审批对应修订的 `inventory` 账号授权。
7. 经授权的 Agent 查询 `GET /v1/catalog/inventory` 或 MCP `tools/list`。REST 调用使用 `POST /v1/call/inventory/lookup`，正文为 `{"code":"A"}`。写调用 `POST /v1/call/inventory/enable` 使用 `{"code":"A","enabled":true,"key":"order_001"}`。MCP 端点 `/mcp/inventory` 的 tools/call 使用相同参数。REST 可通过 Idempotency-Key 提供 key，头与正文同时提供时必须一致。

## 手工契约示例

以下对象对应发布命令 Manifest 的 `contract`。控制台根据方法生成兼容风险编码，GET 对应 list/R0，其余允许的方法 POST、PUT、PATCH、DELETE 对应 create/R1。后端复核方法与风险。每个操作在同一系统下绑定准确的方法及路径模板。新增路由要更新部署清单。

```json
{
  "method": "PATCH",
  "path": "/assets/{code}",
  "inputs": {
    "asset": {"type":"string","in":"path","target":"code","required":true},
    "active": {"type":"boolean","in":"body","target":"settings.enabled","required":true},
    "limit": {"type":"integer","in":"query","target":"count","default":"5"},
    "locale": {"type":"string","in":"header","target":"X-Biz-Locale","constant":"zh"}
  },
  "root": "data",
  "outputs": {
    "name": {"type":"string","path":"display.label"}
  }
}
```

该示例演示另一种上游结构，需匹配实际业务接口。输入 `{"asset":"A","active":false,"key":"change_21"}` 生成 `PATCH /assets/A?count=5`，正文为 `{"settings":{"enabled":false}}`，附带 X-Biz-Locale。布尔值和安全整数在 JSON 中保留原类型，在路径、查询和头部转为文本。缺省值和常量配置为非空字符串，按声明类型转换。常量不进入调用方 Schema。未知参数、null、类型错误、覆盖常量、目标冲突均拒绝。

- 仅支持 string、integer、boolean。每个方向最多 32 个字段，字符串最多 512 个字符。受控点路径最多六段。路径变量与业务头值只接受字母、数字、下划线和短横线。头名限 X-Biz- 前缀。GET 不允许 body。禁止将凭据放入映射。
- 上游必须依据 X-EAC-Subject、X-EAC-Project 与账号落实业务 ACL。网关注入已验证的实例或委托主体、配置项目及 X-EAC-Request-Id。写入再注入等于 invocationId 的 Idempotency-Key。业务侧仅信任已认证的网关。
- 默认响应每条记录必须包含 `subject`、`project`。写回执还需匹配 `requestId`，并含正的安全整数 `receiptId`。如字段不同，在部署配置的 `scope` 中完整指定四个不同选择器，例如 `{"subject":"acl.owner","project":"acl.team","requestId":"meta.ref","receiptId":"meta.id"}`。选择器相对于 root 下的每条记录。明细和对账使用同一响应契约。字段不一致时拒绝整批输出。
- `many=true` 表示读取对象数组，最多 100 行。响应要求 HTTP 200 或 201 及 application/json。原始响应上限 1 MiB，投影记录合计约 20 KiB。业务结果仅含声明列以及平台信封字段。写结果不确定时返回 UNKNOWN，使用 `GET /v1/status/{invocationId}` 触发 `GET /receipts/{invocationId}` 对账。重复写调用仅返回原调用状态及已有回执。禁止用新键自动重试。
- OpenAPI 选择的操作支持 path、query、受限 header、平面 application/json 请求对象、单个 200 或 201 JSON 对象或对象数组。输出业务列运行时均要求存在。文档不得携带服务器、默认值、示例、凭据、扩展或引用。导入后检查保留字段、敏感分类和实际响应，必要时手工编辑投影。包含分页信封或深层嵌套的接口使用手工契约。
- 连接器指纹包括配置和授权版本，不含密钥值。目的地、业务授权、路由或映射变更后原修订不再匹配，需要重新审核授权。权限变化时更新 version。只轮换同权限密钥可保持现有修订。回退前恢复匹配的连接器配置并核对旧授权。数据库沿用控制面 JSON 和原调用账本，无新表。回退旧二进制前停用动态能力并备份控制面，避免旧版重写时丢失新字段。

## 验收与复测

- 本机通过 gofmt、go vet、Go 全量测试、独立 PostgreSQL 17 与 Redis 7.4 下的全量 race、make integration 的 Casdoor 联调和 Compose 配置校验。测试依赖由本机临时容器提供，业务 HTTPS 服务使用测试证书及对应信任链。
- TestRESTLifecycle 读取仓库 OpenAPI，经过导入接口、审核、激活、订阅、授权、REST、MCP、跨项目拒绝、8 个并发同键请求和 503 后的回执恢复。TestRESTBinding 检查凭据引用、写保护、未批准路由和配置漂移。
- Vue 生产构建通过。Chromium 在 390 × 844 窗口下使用模拟管理接口核对路由编辑、请求内容和操作选择。后端端到端测试单独运行。复测请使用隔离数据库与缓存，设置 EAC_TEST_DATABASE、EAC_TEST_REDIS 和 CHROMIUM_PATH。

```sh
go vet ./...
go test -count=1 ./...
CGO_ENABLED=1 go test -race -count=1 ./...
make integration
npm --prefix web/apps/console ci
npm --prefix web/apps/console run build
npm --prefix tests/standard ci
node tests/standard/contract.mjs
```

### 独立多主机验收（待执行）

分离发压、网关、业务系统与数据库，复测动态契约读写的持续吞吐、P99、极端尾延迟、跨故障域切换和双库恢复。P4.6 的单机数据不能用于证明新链路容量。

### 客户实机验收（待执行）

在客户网络中核实域名、证书、凭据轮换、真实业务 ACL、幂等保存期限、业务回执与断连恢复，复核 OpenAPI 字段分类、移动端操作及灰度回退。未执行客户写入或正式生产发布。
