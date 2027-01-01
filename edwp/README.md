# V0.1 仓库检查连接器

由 Octop/deploy/edwp-v01/start.py 启动。仅在 127.0.0.1:18703 提供 POST /v1/repository.read 和 POST /mcp。每次读取前后核验 IAM 与当前租约，仅接受已登记的运行上下文。只读取预登记本地仓库的 Git HEAD 文件树，不读取源文件内容。按 Run ID 在 SQLite 中登记并复用结果；预留后异常中断的运行返回 409，先核查用量再人工处理。该 API 为独立试点，沿用现有 Go EAC 服务的项目仍按原配置部署。

默认不发起模型调用。若要启用，在 broker.json 对应资源设置 profile 为 public-summary、classification 为 PUBLIC。仅在确认可公开统计值后启用。根级 gateway 配置包含 url（唯一 Go 网关根地址，HTTPS 或回环 HTTP）、model、unseal_file 和 sealed_file。将项目密钥经标准输入传给 python seal.py 解密密钥路径 密文路径，分别保护两个新文件。只向连接器挂载，禁止提交到 Git。模型只接收文件计数等统计值。流必须返回用量和请求 ID，缺失时禁止生成成功凭据。

使用专用空 PostgreSQL 库和已安装依赖的相邻 Octop、ai-governance-gateway，设置 TEST_DATABASE_URL 后运行 bash edwp/test-model.sh。测试用 Go overlay 使用网关的实际请求处理器、PostgreSQL 预算和模拟供应商，检查敏感资源被拒绝、请求带运行与预算标签、仅一次转发及结算。生产认证、真实供应商费用和密钥托管不在此测试范围内。

## EDWP MCP 只读工具

配合 Octop 的 V6 控制面与 worker 部署。仅供本机试点，禁止将此端口直接暴露到公网。POST /mcp 使用无会话 JSON 响应，支持 2025-06-18 版的 initialize、notifications/initialized、tools/list 和 tools/call 子集。带浏览器 Origin 的请求拒绝访问。初始化和发现只提供静态元数据，实际调用通过 IAM、控制面实时租约和员工调用方式验证。

工具 repository.read 仅接收 arguments.resource，必须等于运行上下文中的资源。EDWP 客户端通过 params._meta["edwp/context"] 传递上下文，Authorization 携带本轮短期令牌。服务端用可信控制面返回值逐项比对，不允许传入路径、命令、URL 或额外工具参数。返回 structuredContent.report 和 structuredContent.evidence，并保留文本结果。与 API 共用回执台账和撤销校验。该实现不提供远程 MCP 服务发现、通用客户端身份协商或写入工具。
