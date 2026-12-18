# EAC 产品编码规范

**EAC-ENG-002 · 1.0**　“必须”对应合并条件，“建议”可由评审说明替代实现。“禁止”项如需例外应先变更设计并完成安全评审。本规范与 [架构布局](02-Repository-Architecture.md) 配套。

适用于 jhzhfree/eac。产品设计 V2.3 对应 [功能清单](../EAC_05_功能清单_V2.3.md) 与 [交付目标](../EAC_06_交付目标_V2.3.md)。编码规范版本独立管理。

## 1. 通用规则

- UTF-8、LF、保留文件末尾换行。Go 遵循 gofmt，其他文件按模板 .editorconfig。禁止将格式化全仓与行为变更混在一个提交。
- 代码标识符、协议值、日志事件码用英文。用户提示从 zh-CN、en-US 语言包读取。注释解释不变量、设计原因和失败语义，避免逐行翻译。TODO 必须能关联问题编号。
- 领域实体、数据库行、HTTP DTO 和供应商 SDK 对象分别建模。禁止直接返回 ORM 对象或完整上游响应。对外契约有唯一源，生成文件标识生成命令并禁止手改。
- 固定编译器、包管理器、插件和生成器版本，提交适用的依赖锁和校验文件。工具链具体补丁版本在建仓 ADR 中锁定，依赖升级与业务功能分开评审。
- 代码、样例、测试截图、日志及 Git 历史禁止出现可用密钥、令牌和真实客户隐私。使用测试时生成的短期凭证和脱敏数据。

## 2. 命名与边界

| 对象 | 规范 | 示例 |
|---|---|---|
| Go 包和文件 | 小写短名，文件按职责分词 | invocation、submit_test.go |
| Go 导出类型、字段 | PascalCase，常用缩略词一致 | ExecutionPermit、TenantID、HTTPClient |
| Vue 组件和组合函数 | PascalCase 文件、use 前缀 | ApprovalDetail.vue、useApproval |
| JSON 属性与路径 | lowerCamelCase，路径小写复数，复合段用短横线 | invocationId、/admin/v1/auth-profiles |
| SQL | 小写 snake_case，业务表加 eac_ | eac_invocation、tenant_id |
| 稳定能力编码 | 业务域、资源和动作，发布后保持稳定 | itsm.ticket.create |
| 错误与状态 | UPPER_SNAKE_CASE | IDEMPOTENCY_CONFLICT、UNKNOWN |
| 事件 | 稳定领域事件名，schemaVersion 独立 | iam.instance.suspended |

数据库内部 ID 用 UUID，对外 ID 一律作为不透明字符串。时间统一 UTC，接口用 RFC 3339，存储用 TIMESTAMPTZ。金额用十进制字符串和币种，数据库 NUMERIC，禁止二进制浮点参与结算。可能超出 JavaScript 安全整数范围的值使用十进制字符串。布尔、缺省、null、空集合的更新含义在契约中明确。

## 3. Go 服务端

1. I/O 方法首参 context.Context。沿调用链传递取消和截止时间，派生上下文要释放。禁止把请求上下文存入长期对象，禁止用 Background 绕过请求超时。异步任务从持久账本重建受限执行上下文。
2. 使用显式依赖注入。接口按调用方实际需求拆分。导出符号写 Go 文档注释。跨层用错误类型和 errors.Is/As 分支，内部包装用 %w；外层仅暴露稳定错误码，不能泄漏底层响应。
3. 预期错误返回 error。panic 仅处理不可恢复的编程错误，入口恢复时返回统一内部错误并记录脱敏追踪。写请求已离开本进程后，异常处理先判定业务结果是否确定。
4. 并发必须有上限、取消机制和退出等待。禁止每条记录无限创建 goroutine。HTTP Client 按可信端点配置复用，显式连接、响应头、读取和总时限。限制响应体，关闭 Body。流式调用独立管理空闲超时与背压。
5. 使用表驱动测试覆盖允许与拒绝。时间、随机、外部服务通过受控接口替换，生产密钥使用标准安全随机源。测试不得通过关闭 TLS 验证通过。

示例为包内片段，省略类型和 import。缺失身份或策略故障时不创建可执行任务。实际执行仍须再次核验。

```go
func (s *Service) Submit(ctx context.Context, p Principal, in Command) (Receipt, error) {
    if !p.Valid() {
        return Receipt{}, ErrUnauthenticated
    }
    decision, err := s.policy.Decide(ctx, p, in.Target)
    if err != nil {
        return Receipt{}, fmt.Errorf("evaluate policy: %w", err)
    }
    if !decision.Allowed {
        return Receipt{}, ErrForbidden
    }
    return s.ledger.Reserve(ctx, p, in, decision)
}
```

Reserve 需要保存有效约束、发布版本、审批义务、审计与幂等信息。拒绝路径由包围用例的审计逻辑捕获。敏感操作审计无法持久化时必须拒绝。

## 4. TypeScript、Vue 和移动端

- 启用 strict、noUncheckedIndexedAccess。外部数据从 unknown 开始解析。禁止用 any、双重类型断言或无说明的 ts-ignore 跳过校验。SDK 请求和响应与 OpenAPI 同步生成。
- 页面只负责渲染、输入与交互。业务组合函数调用类型化 API，统一处理取消、错误、切租户和过期响应。切换租户后取消旧请求并清除原缓存。缓存键必须包含当前租户及权限上下文。
- 客户端角色判断只控制交互；服务端重新核权。禁用重复点击不能替代服务端幂等。版本冲突后刷新并由用户重新确认，禁止自动提交新的审批内容。
- 浏览器优先后端会话 Cookie，启用 Secure、HttpOnly、适用 SameSite 与 CSRF 防护。禁止在 localStorage 保存长期凭证。原生端走系统浏览器、授权码和 PKCE，使用操作系统安全存储。
- 公共包禁止导入 node:fs、Node 专用密钥 API 或原生插件。深链与通知只含不透明标识，重新鉴权后获取内容。禁止在断网时批准或排队敏感决定。
- 表单具备可访问名称、键盘焦点、空状态和失败重试说明。审批页面在手机宽度必须保留目标、授权主体、摘要、风险和到期时间。

## 5. Python、Rust 与兼容 Java

| 技术 | 强制要求 | 检查工具 |
|---|---|---|
| Python Worker | 类型注解、边界模型验证、限制并发、显式超时。禁止 eval/exec 和客户上传脚本直接执行 | Ruff、mypy、pytest |
| Rust Worker | Result 分层错误，限制队列和分配。请求路径禁止无理由 unwrap/expect，unsafe 需安全说明、隔离与专审 | rustfmt、Clippy、cargo test |
| Java SDK | 明确目标 JDK，使用发行工具链编译。兼容模块不可引入高版本 API，关闭资源，禁止记录请求头 | Maven 或仓库包装器、目标 JDK 测试 |
| 所有扩展 | 只能接收限定任务和凭证句柄。版本、区域、租约、期限不匹配必须拒绝 | 同一批跨语言契约向量及集成测试 |

## 6. HTTP、MCP 与事件

按管理、门户、运行、注册使用不同入口及受众。写操作通过 Idempotency-Key，MCP 通过已声明的业务 requestId 归一。JSON-RPC id 只用于协议关联。管理变更用 If-Match 或 expectedVersion。所有输入限制大小、深度、字段、枚举和内容类型，禁止未知安全字段覆盖已验证身份。

```http
POST /runtime/v1/services/itsm/capabilities/itsm.ticket.create/invoke
Content-Type: application/json
Idempotency-Key: sample-ticket-001

{"input":{"title":"VPN 连接异常","priority":"NORMAL"}}
```

示例省略客户端按认证配置注入的证明。待审批响应使用 HTTP 202。

```json
{
  "code": "PENDING_APPROVAL",
  "message": "等待独立审批",
  "traceId": "trace-example",
  "data": {"invocationId": "inv-example", "status": "PENDING_APPROVAL"}
}
```

| HTTP | 含义 | SDK 处理 |
|---|---|---|
| 400 | 输入契约不合法 | 修正参数 |
| 401 / 403 | 鉴别失败或授权拒绝 | 重新认证或申请授权，禁止自动降级 |
| 404 | 资源不存在或不可见 | 不透露其他租户对象 |
| 409 | 版本、游标或幂等键冲突 | 重新读取，不自动换键重复执行 |
| 429 | 超出配额 | 按 Retry-After 和总预算有限退避 |
| 503 | 调用前必要依赖不可用 | 仅在确认未执行且满足重试策略时重试 |
| 202 | 已受理、待审批、排队或 UNKNOWN | 按 invocationId 查状态，禁止直接当作成功 |

MCP 按协商版本返回协议错误或工具结果，禁止生造协议方法。新增必填字段、删除枚举或改变字段意义按破坏性变更处理。事件含 eventId、schemaVersion、tenantId、aggregateId、version、traceId。消费者用 inbox 去重，版本缺口回源复核。

## 7. PostgreSQL、Redis 和可靠执行

- SQL 使用参数化和列清单。排序字段、表名等不能绑定的部分使用固定白名单。所有租户数据读写携带 tenant_id，外键和唯一约束包含租户范围。连接池会话上下文只在事务内设置。
- 授权、撤权、审批、幂等和执行前验证读权威主库。Redis 故障不丢账本。防重放不可用时阻断对应调用。目录命中缓存也要验证当前状态。
- 同一租户、主体、能力和幂等键只允许一个 invocation。请求摘要覆盖应用、委托、目标和规范化输入。同键异参拒绝，重复查询也要重新核权。只有幂等约束的唯一冲突能按原记录处理。
- 主库事务内写调用、审计、幂等、审批或任务及 outbox，提交后再做网络 I/O。领取任务用短事务、FOR UPDATE SKIP LOCKED 和递增 fencing_token。按租户、区域、状态、版本与租约条件写回。
- 写入发送后超时或连接丢失，先进入 UNKNOWN，按稳定业务请求号对账。没有可靠业务防重与回执接口时禁用自动写入。禁止仅凭队列投递成功确认业务成功。
- 数据库迁移采用扩展、回填、切换、收缩。已发布脚本不可重写。大表操作明确锁和执行预算，验证旧版应用兼容性。不可逆操作必须有恢复与对账计划。

## 8. 可观测性和安全底线

结构化日志记录稳定事件码、traceId、脱敏对象引用、结果和耗时。日志禁止完整请求体、Authorization、Cookie、验证码、私钥、连接字符串及令牌。指标标签禁止原始身份、请求号和不受控文本。审计按角色和数据范围查询，导出行为单独审计。

出站目的地由审核过的端点决定，限制协议、端口、地址范围、跳转和 DNS 解析。校验 TLS，拒绝跨目标转发凭证。身份、业务授权和审批相互独立。不得将模型提示、工具描述、前端参数或普通透传头作为授权依据。

## 9. 当前仓库的执行清单

### 身份接入示例

以 IAM-01、IAM-02 和 AT-31 为例，按以下顺序评审机器请求。任何一步失败都不能触发后端业务请求。

| 责任位置 | 必须检查 | 拒绝样例 |
|---|---|---|
| OIDC 适配器 | 从受信配置发现密钥，限制算法，验签后解析声明 | 错误签发方、错误密钥、伪造签名 |
| internal/infra/oidc/casdoor | 从可信绑定取得客户端、主体和受众，核对令牌类型与时间 | 用户令牌冒充机器、额外受众、过期 |
| internal/iam | 核对租户、实例、密钥绑定和当前停用状态 | 同名实例、跨租户、已撤销 |
| internal/policy 与 invocation | 核对授权、委托、数据范围和审批，出站前再次核权 | 无授权、审批后换参或撤权 |

当前仓库的 Binding.Matches 只检查声明。真实签名验证样例位于 tests/integration，生产适配器仍需实现密钥缓存、轮换和失败控制。业务代码禁止把 Matches 返回 true 直接解释为允许调用。

### 提交前检查

在仓库根目录使用与 go.mod 一致的工具链。第一条命令应无输出。集成测试需要 Docker Compose、Python 3 和 Make，首次运行会创建本地凭证与数据卷。

```sh
gofmt -l internal tests
go vet ./...
go test -count=1 ./...
make integration
```

- [ ] 说明对应需求编号、受影响的契约与兼容策略。纯文档变更核对相对链接、编号及分期即可。
- [ ] 增加成功、权限拒绝与依赖异常用例。多租户路径加入跨租户反例，写入路径加入重试和并发用例。
- [ ] 变更数据库时提供迁移、回退或恢复步骤。变更签发方或声明映射时复测真实令牌及错误受众。
- [ ] 只提交脱敏结果。检查暂存区，排除 .env、.local、原始令牌、证书私钥与真实客户数据。
- [ ] 在评审中列出已执行、失败和未执行的检查。发布前另按 [交付规范](04-Contribution-Release.md) 完成适用门禁。
