# EAC 企业 Agent 业务连接与治理平台

[产品总体技术规划](docs/EAC_01_产品总体技术规划_V2.3.md) · [详细软件设计](docs/EAC_02_详细软件设计_V2.3.md) · [产品规格书](docs/EAC_03_产品规格书_V2.3.md) · [源码核查](docs/EAC_04_开源源码核查与选型验证_V2.3.md)

## 按业务幂等键恢复回执

[网关接入与查单验证](docs/gateway-receipt.md) 支持首次调用丢失 invocationId 后按原键找回状态。

## P5.14 · V1.1 开发版

[P5.14 · MCP 会话、业务分页与写回执对账](docs/P5.14-connectors.md) 增加会话初始化、SSE 断线续传、游标分页和写入结果自动核对。升级前须迁移调用账本。独立多主机与客户实机验收单列。

[Octop 私人专家接入 Jira](docs/octop-jira.md) 提供按员工和项目授权的只读工单查询、近期工单列表和隔离联调步骤。

[Octop 私人专家接入 OA](docs/octop-oa.md) 提供工单查询、审批处理、执行回执和断线对账的配置与验收步骤。

## P5.13 · V1.1 开发版

[P5.13 · MCP 流式响应、跨区联邦与写审批](docs/P5.13-connectors.md) 支持上游 SSE、工具目录分页、区域 Worker 发现与执行、R2 写审批及回执关联。独立多主机与客户实机验收单列。

## P5.12 · V1.1 开发版

[P5.12 · 通用 MCP 联邦与业务沙箱](docs/P5.12-connectors.md) 支持无工单后端的只读工具发布、按主体和项目过滤结果，以及 REST 与 MCP 修订离线试调。独立多主机和客户实机验收单列。

## P5.11 · V1.1 开发版

[P5.11 · 网络分区、静默重入、批量处置与在线复审策略](docs/P5.11-connectors.md) 增加主库网络隔离演练与回切探测、告警节点重入一致性核对、回执整批事务和三角色在线策略发布。独立多主机与客户实机分别验收。

## P5.10 · V1.1 开发版

[P5.10 · 三节点队列、告警高可用、回执处置与复审策略](docs/P5.10-connectors.md) 支持主库故障后的同步提交、三节点静默核对、按版本隔离与重新对账，以及按系统提高复审门槛。独立多主机和客户实机验收单列。

## P5.9 · V1.1 开发版

[P5.9 · 严格同步、告警静默、回执对账与风险审批](docs/P5.9-connectors.md) 增加撤销队列严格同步及失去仲裁后的降级保护、Webhook 与 Slack 多渠道告警、限时静默、回执异常补偿和跨修订分级审批。独立多主机和客户实机验收单列。

## P5.8 · V1.1 开发版

[P5.8 · 数据库选主、通知回执与复审影响分析](docs/P5.8-connectors.md) 增加撤销队列自动选主与受控回切、Alertmanager 告警和恢复通知、Webhook 回执及事务去重、跨修订复审影响预览。独立多主机及客户实机验收单列。

## P5.7 · V1.1 开发版

[P5.7 · 队列切换、监控与跨修订复审](docs/P5.7-connectors.md) 增加 PostgreSQL 主备切换后的自然超时接管、Prometheus 采集与告警、通知失败补偿与人工重投、跨修订订阅批量批准和拒绝。独立多主机与客户实机验收单列。

## P5.6 · V1.1 开发版

[P5.6 · 无共享卷接管与批量复审](docs/P5.6-connectors.md) 支持 PostgreSQL 撤销队列、租约对账监控与告警、Webhook 和飞书通知及同修订批量复审。独立多主机与客户实机验收单列。

## P5.5 · V1.1 开发版

[P5.5 · 跨副本撤销、租约对账及订阅复审](docs/P5.5-connectors.md) 增加共享队列接管、专用角色租约补偿、契约变更站内通知与订阅重新审批。独立多主机及客户实机验收单列。

## P5.4 · V1.1 开发版

[P5.4 · 撤销恢复、轮换协调与契约影响评估](docs/P5.4-connectors.md) 支持执行区加密撤销队列、跨进程恢复、按账号协调轮换和契约差异分析。独立多主机及客户实机验收单列。

## P5.3 · V1.1 开发版

[P5.3 · 凭据托管与远程契约治理](docs/P5.3-connectors.md) 支持 OpenBao KV 版本跟进、动态租约签发与撤销、白名单远程导入和契约变更隔离。独立多主机与客户实机验收单列。

## P5.2 · V1.1 开发版

[P5.2 · 在线账号与 OpenAPI 扩展](docs/P5.2-connectors.md) 支持业务账号在线登记、凭据版本轮换、YAML 上传、随附文件引用和组合模型。独立多主机与客户实机验收单列。

## P5.1 · V1.1 开发版

[P5.1 · V1.1 扩展开发及验收](docs/P5.1-connectors.md) 支持动态跨区 Worker、R2 异步审批写、多业务账号和嵌套 OpenAPI 模型。仓库内测试通过，独立多主机和客户实机验收单列。

## P5 · V1.1 开发版

[P5 · V1.1 通用业务连接与动态能力管理](docs/P5-connectors.md) 增加按系统绑定的 REST 连接器、动态契约、参数映射和 OpenAPI 操作导入。资产查询与写入通过本地联调，独立多主机及客户实机验收单列。

## P4.6 · 长尾延迟、选主重路由与双库内容核验

[P4.6 验收报告](docs/P4.6-release.md) · [计时及演练摘录](docs/P4.6-timings.txt)

单机 balanced 轮次 630,000 次读取零错误，稳态端到端 P99 为 116.04 ms，最大 470.34 ms。三节点多数授权和固定写入口重连、双库快照内容校验通过。独立多主机与客户实机验收单列，维持 RC。

## P4.5 · 极端长尾、自动切换与双库一致性

[P4.5 验收报告](docs/P4.5-release.md) · [计时及演练摘录](docs/P4.5-timings.txt)

两轮单机各 630,000 次读取零错误。独立调度端到端 P99 为 217.66 ms。可选改派轮次无超过 1 秒的请求，P99 升至 342.02 ms，保留为对照。主库崩溃后自动提升及恢复中断拒绝开闸演练通过。独立多主机与客户实机验收单列，维持 RC。

## P4.4 · 多主机工具、故障切换与双库恢复

[P4.4 验收报告与多主机操作步骤](docs/P4.4-release.md) · [分段计时及演练证据](docs/P4.4-timings.txt)

两轮单机 300 RPS 持续测试各 630,000 次读取零错误。可选 steady 配置下稳态平台 P95 为 32.27 ms，端到端 P99 为 269.04 ms。PostgreSQL、Redis 计划切换和四实例双库恢复演练已通过。独立多主机和客户实机验收单列，维持 RC。

## P4.3 · 分布式压测与发布验收

[P4.3 验收报告](docs/P4.3-release.md) · [分段计时](docs/P4.3-timings.txt)

单机七容器按 CPU 分组，启用滚动窗口和每副本并发控制后，300 RPS 完整测试 630,000 次读取零错误，稳态平台 P95 为 34.76 ms，端到端 P99 为 362.96 ms。独立主机与客户环境验收仍待完成，维持 RC。

## P4.2 · 持续容量与生产验收

[两轮 35 分钟压测结果与复测步骤](docs/P4.2-capacity.md) · [分段计时](docs/P4.2-timings.txt) · [隔离测试入口](tests/production/sustained.sh)

两轮平台稳态 p95 均低于 100 ms，仍有未发出请求和 HTTP 429。当前维持 RC。准备候选镜像后，使用 `make sustained-test` 运行独立压测。

## P4.1 · V1.0 发布整改

[安全复扫、容量实测与剩余发布条件](docs/P4.1-release.md) · [候选镜像构建](deploy/production/infra) · [隔离联调](tests/production/candidates.sh)

运行 `make candidate-images` 构建和扫描用于内部评估的候选镜像，成功后用 `make candidate-test` 验证。压测使用独立测试库和缓存。生产仍须核查实际部署镜像、许可和约定集群资源。

## P4 · V1.0 RC 生产交付

[部署、升级与恢复手册](docs/P4-production.md) · [验收记录与上线阻塞项](docs/P4-evidence.md) · [生产模板](deploy/production)

使用 `make package` 构建当前 Git 提交，运行 `make production-check` 复核应用制品。配套服务另行扫描。P4 初始镜像安全检查和正式容量验收未通过，暂不放行正式版。

## P3 · V0.3 Enterprise

[部署、实测兼容矩阵与验收记录](docs/P3-enterprise.md) · [Go SDK](sdk/go) · [Python SDK](sdk/python) · [分区 Worker](cmd/worker)

本地 Compose 试点的工单连接器和企业 Worker 共用 EAC_TICKET_NETWORK，默认允许 172.16.0.0/12。若 Docker 分配了其他网段，先用 docker network inspect 核对当前项目的 ticketnet 子网，将该变量设为实际受信的 IPv4 CIDR，再重新创建 eac 和 worker。不要使用全网段放行。地址变化后重新核对探测与发布审批。

在隔离环境执行 `make enterprise` 启动管理台和独立 mTLS Worker。运维工作台确认 branch 在线后运行 `make enterprise-zone-test`。分区测试会创建工单并修改测试策略。联邦采用部署方登记的只读上游，默认关闭。使用 `make enterprise-stop` 停止整套环境并保留数据卷。

## P2 · V0.2 Standard

[操作手册与功能验收记录](docs/P2-standard.md) · [标准能力测试](tests/standard)

在独立开发环境运行 `make standard` 启动增强版 Compose 服务，运行 `make standard-test` 验证受控写入、委托撤回、MCP 资源、策略、审计和结果下载。测试会修改部署级策略并写入本地工单。移动端和断连恢复的复测方法见手册。外部企业系统验收单列。

## P1 · V0.1 单企业试点

[试点操作手册](docs/P1-pilot.md) · [55 项功能范围与验收证据](docs/P1-acceptance.md)

Go 控制面与运行面、Vue 管理台、Casdoor、Redis、独立工单服务及三个 PostgreSQL 实例。环境要求见操作手册。在仓库根目录执行以下命令。

```sh
make check
make pilot
make pilot-test
```

管理台使用 http://127.0.0.1:19090/ 。仅在隔离开发环境运行试点测试，它会轮换两个测试实例的密钥并创建真实的本地工单。企业 ITSM 和 OA 验收另列。使用 make pilot-stop 停止试点并保留数据卷。

## 开发与验收基线

[产品编码规范](docs/engineering/03-Coding-Standard.md) · [功能清单](docs/EAC_05_功能清单_V2.3.md) · [交付目标](docs/EAC_06_交付目标_V2.3.md) · [产品规格书](docs/EAC_03_产品规格书_V2.3.md)

## 仅验证基础组件

从仓库根目录执行。需要 Linux、Docker Compose v2（支持 --wait）、Python 3.9+ 和可用的 19000 端口。首次运行需要拉取镜像。测试使用固定摘要的 Go 1.25.14 容器。

```sh
cd deploy/compose
python3 init.py
docker compose up -d --wait --wait-timeout 180
sh check.sh
```

也可在根目录执行 `make integration` 完成上述步骤。检查脚本可重复运行。成功时显示 eac、PONG 和两个 Go 包通过。测试先运行 go vet，再检查发现文档、JWKS、RS256 签名和声明。错误秘密由签发端拒绝，错误受众由 Go 模块拒绝。测试不发起任何真实业务调用。

仅在本机访问 http://127.0.0.1:19000 ，这是 Casdoor 管理入口。初始账号为 built-in/admin，密码见 deploy/compose/.env 中的 ADMIN_PASSWORD。不要在工单或日志粘贴文件内容。项目仅面向隔离的个人开发环境。

## 运维与限制

以下操作均在 deploy/compose 下执行。

```sh
docker compose ps
docker compose restart casdoor
sh check.sh
docker compose down
```

- 停止后保留具名卷。business 保存 EAC 开发库，identity 保存 Casdoor 数据和密钥，go-cache 可重建。Redis 不持久化。不要使用带 -v 的停止命令清理有用数据。
- init.py 只在首次启动生成随机凭证，重复执行沿用原配置。请将 .env 和 .local 与卷配套加密保管。文件遗失时先恢复对应版本，不能用新文件接管旧卷。环境变量同名值会覆盖 Compose 的 .env，避免在 shell 预置这些值。
- 排障先运行 docker compose config -q 和 docker compose ps。端口冲突需释放本机 19000。发现文档的 issuer 与测试常量必须一致。数据库认证失败时核对卷与初始化配置。禁止公开完整配置输出。
- 本地 HTTP、数据库初始化账号、环境变量秘密及探测客户端仅限开发。生产部署须改用 TLS、最小权限账号、受管密钥和独立签名证书，关闭自注册与测试应用，完成隔离、备份及恢复验收。Docker 管理员可读取本地凭证。

### 控制台跨平台导航

前端构建时可设置 VITE_SUITE_LINKS，例如 `{"gateway":"https://gateway.example.com/","iam":"https://id.example.com/"}`。可选键为 gateway、iam、octop、eac、akb。只填写可信 HTTPS 入口，不携带凭证、查询参数或片段。配置公开可见，未配置时按钮隐藏。各站点独立鉴权。

## 向 Agent IAM 提供业务审批汇总

默认关闭。只有 IAM 管理员获准查看整个部署的统计时才启用。该接口不按租户或审批人过滤。

- 设置 `EAC_IAM_INBOX_TOKEN_FILE=/run/secrets/iam-inbox`。使用独立的随机凭证（建议 32 字节随机数编码为 64 位十六进制字符串），以只读文件挂载到两端。IAM 侧设置 `IAM_EAC_INBOX_TOKEN_FILE` 指向对应绝对路径。禁止复用管理员或监控令牌。
- 通过可信内网 TLS 入口仅允许 IAM 控制面访问 `GET /internal/iam/inbox`，设置 `IAM_EAC_INBOX_URL=https://eac.internal/internal/iam/inbox`。保留单个 Authorization Bearer 请求头，禁用凭证日志与响应缓存，不附加查询参数或租户头。
- 成功返回 pending（有封存数据且未过期的待审调用数）和 urgent（其中五分钟内到期的数量）。未启用返回 404，凭证不匹配返回 401，文件或数据库异常返回 503。刷新时重新读取文件，轮换后验证旧值被拒绝且 IAM 页面计数恢复。
