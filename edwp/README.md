# V0.1 仓库检查连接器

由 Octop/deploy/edwp-v01/start.py 启动。仅在 127.0.0.1:18703 提供 POST /v1/repository.read 和 POST /mcp。每次读取前后核验 IAM 与当前租约，仅接受已登记的运行上下文。只读取预登记本地仓库的 Git HEAD 文件树，不读取源文件内容。按 Run ID 在 SQLite 中登记并复用结果；预留后异常中断的运行返回 409，先核查用量再人工处理。该 API 为独立试点，沿用现有 Go EAC 服务的项目仍按原配置部署。

默认不发起模型调用。若要启用，在 broker.json 对应资源设置 profile 为 public-summary、classification 为 PUBLIC。仅在确认可公开统计值后启用。根级 gateway 配置包含 url（唯一 Go 网关根地址，HTTPS 或回环 HTTP）、model、unseal_file 和 sealed_file。将项目密钥经标准输入传给 python seal.py 解密密钥路径 密文路径，分别保护两个新文件。只向连接器挂载，禁止提交到 Git。模型只接收文件计数等统计值。流必须返回用量和请求 ID，缺失时禁止生成成功凭据。

使用专用空 PostgreSQL 库和已安装依赖的相邻 Octop、ai-governance-gateway，设置 TEST_DATABASE_URL 后运行 bash edwp/test-model.sh。测试用 Go overlay 使用网关的实际请求处理器、PostgreSQL 预算和模拟供应商，检查敏感资源被拒绝、请求带运行与预算标签、仅一次转发及结算。生产认证、真实供应商费用和密钥托管不在此测试范围内。

## EDWP MCP 只读工具

配合 Octop 的 V6 控制面与 worker 部署。仅供本机试点，禁止将此端口直接暴露到公网。POST /mcp 使用无会话 JSON 响应，支持 2025-06-18 版的 initialize、notifications/initialized、tools/list 和 tools/call 子集。带浏览器 Origin 的请求拒绝访问。初始化和发现只提供静态元数据，实际调用通过 IAM、控制面实时租约和员工调用方式验证。

工具 repository.read 仅接收 arguments.resource，必须等于运行上下文中的资源。EDWP 客户端通过 params._meta["edwp/context"] 传递上下文，Authorization 携带本轮短期令牌。服务端用可信控制面返回值逐项比对，不允许传入路径、命令、URL 或额外工具参数。返回 structuredContent.report 和 structuredContent.evidence，并保留文本结果。与 API 共用回执台账和撤销校验。该实现不提供远程 MCP 服务发现、通用客户端身份协商或写入工具。

## V8 固定 HTTPS 查询

在 broker.json 增加 http_routes_file，值为仅管理员可写的本地 JSON 文件绝对路径。以下示例中的租户、主体与登记编号需替换为实际 UUID。服务端从该文件读取目标地址，禁止任务传入 URL。origin 仅支持 HTTPS 主机和可选端口，不允许查询串、路径或用户信息。部署时通过出口策略限制允许访问的业务主机。

```json
{
  "tenant-uuid": {
    "principal-uuid": {
      "TICKETS": {
        "route": {"registry":"00000000-0000-4000-8000-000000000001","operation":"listTickets","path":"/tickets"},
        "origin":"https://tickets.example.org",
        "unseal_file":"/run/secrets/tickets.key",
        "sealed_file":"/etc/edwp/tickets.enc"
      }
    }
  }
}
```

用 edwp/seal.py 从标准输入封装只读 Bearer 令牌，两个参数分别为新密钥文件和新密文文件路径。分开保管并限制读取权限。默认使用系统 CA，私有 CA 可另配 ca_file。禁用代理环境变量和重定向，只接收状态 200、未压缩的 application/json，最大 256 KiB。响应为数组或包含 items 数组的对象，仅将操作名和当页记录数量写入回执。每个 Run 复用已有台账，异常后结果未知需人工核对。撤销无法收回已发出的请求。

### V9 查询与分组统计

在 route 内增加与控制面和 IAM 完全相同的 `"query":{"status":["open","closed"]}`。EAC 复核参数集合及枚举值后交由 HTTP 客户端编码。路径和目标地址仍固定，不允许任务直接追加查询串。

可在 route 同级添加 `"group_by":{"field":"priority","values":["high","low"]}`。仅统计返回数组内每条记录的顶层字段，按列出的非敏感字符串计数，非字符串、缺失或未登记值统一计入“其他”。最多 16 个允许值，使用 1 至 32 个英文字母、数字、点、短横线或下划线。默认只返回记录数。报告会显示字段名、登记标签和数量，不适用于可能由小样本计数推断个人身份的分类。此功能不提供匿名性保证。

### V11 外部摘要归档

默认关闭。broker.json 的 archives_file 指向仅管理员可写的本地 JSON，start.py 的新试点配置使用 archive-broker.json。按 tenant UUID → principal UUID → 资源名配置以下对象。使用独立的下游归档凭证，通过 seal.py 封装，并保护解密密钥。可另配 ca_file。限制出口仅可访问指定 HTTPS 主机。

```json
{"route":{"registry":"registry-uuid","origin":"https://archive.example.org","submit":"/archive","lookup":"/archive/status"},
 "unseal_file":"/run/secrets/archive.key","sealed_file":"/etc/edwp/archive.enc"}
```

本机 /v1/archive 调用 IAM 复验后，使用申请 UUID 作为 Idempotency-Key。发送前先持久化 SQLite 占位，不论结果如何均不重复 POST。下游必须按此键去重，并支持相同键 GET 查证。POST 的 JSON 仅含 run 和 digest。成功响应须为 200 或 201 的 application/json（最多 4096 字节），返回 request、run、digest、state 和 receipt，前三项必须匹配原始请求，state 必须为 ARCHIVED，receipt 为 UUID。未匹配、重定向、超时或断连都不确认。需要持久化并备份 ledger，不得将该试点当作跨节点恰好一次保证。

### V14 发送前检查

配套部署 IAM 和 Octop V14。probearchive 使用独立动作令牌，仅向已配置的 lookup 路径发送 HTTPS HEAD，沿用密封的服务凭证和 TLS 信任配置。禁用重定向，不发送任务正文、摘要或幂等键，不占用发送记录。仅 2xx 视为可达。目标须支持 HEAD，其他响应（含 405）会阻止 Core 发送。检查结果有效期由 Core 控制为 5 分钟。
