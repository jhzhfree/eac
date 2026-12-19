# EAC V1.0 RC 生产交付与恢复手册

适用于单企业、单环境、三网关副本部署。对应 [AUD-05、OPS-02、OPS-03、OPS-06](EAC_05_功能清单_V2.3.md)。[验收记录](P4-evidence.md)列出实际结果及开放风险。正式上线仍需要客户环境验收、运维与安全复核。

## 一、构建与离线交付

构建机使用 Linux amd64、Go 1.26.12、Node 24、npm 11、Python 3.11+、GNU Make、Git、Docker BuildKit 与 Compose v2、OpenSSL 3、GnuPG 2。签发和验证分别使用受控的 Ed25519 私钥和带外分发的可信公钥。运行机只需 Docker、Compose、TLS 证书、受控环境配置和已验证镜像。运维节点另装 PostgreSQL 17 客户端、Python、GnuPG 和 OpenSSL。

1. 从干净检出构建。`make package` 取当前 HEAD 的 Git 归档，独立安装锁定的前端依赖，校验 Go 模块，生成静态 Linux 网关和 Worker。scratch 运行镜像仅携带二进制、静态页面和 CA 根证书。离线构建前需预热 Go、npm、镜像与扫描库。生产环境不要运行试点的引导脚本。
2. 安装 `govulncheck@v1.11.0` 和 Trivy 0.69.3。运行 `make production-check`，核查 dist/production 下的两个 CycloneDX SBOM、第三方声明、源代码秘密扫描、Go 可达漏洞、三份 npm 审计和运行镜像报告。VULN_DB 可指定经校验的 Go OSV 快照 file URL。扫描时记录数据库来源、摘要和更新时间，过期或不完整须补扫。
3. 配套组件另行验收。将 PostgreSQL、Redis、Casdoor、边缘代理及其他实际引入的镜像预载到 Docker。创建每行一个 `仓库@sha256:摘要` 的清单，运行 `IMAGE_LIST=/secure/images.txt make infrastructure-check`。有风险时退出非零，逐镜像报告在 infrastructure 子目录。托管服务需提供供应商补丁与审查证据。以上两种检查互相独立。
4. 通过适用门禁并取得独立评审后，在隔离的签发环境运行 `RELEASE_SIGNING_KEY=/secure/release.key make sign`。该命令复跑应用检查并签名 SHA256SUMS，基础组件报告和批准记录由交付方单独签发。进行演练只能用测试密钥。代码提交和 RC 构建不代表生产放行。
5. 带外确认公钥。使用 `RELEASE_VERIFY_KEY=/trusted/release.pub make verify` 校验签名和所有列出的文件。对未安装源码的节点，先在制品目录执行下列命令。验签失败立即停止，不运行包内脚本。制品目录须只读，签名私钥不得随包交付。

```sh
set -eu
openssl pkeyutl -verify -rawin -pubin -inkey /trusted/release.pub -in SHA256SUMS -sigfile SHA256SUMS.sig
sha256sum -c SHA256SUMS
docker load -i runtime.tar
test "$(docker image inspect eac-runtime:1.0.0-rc --format '{{.Id}}')" = "$(cat image.id)"
export EAC_IMAGE=eac-runtime:1.0.0-rc
```

## 二、部署前提与初始化

- 为 EAC 与 Casdoor 分别建立 PostgreSQL 17 高可用数据库。主备必须使用相同的扩展、排序规则和兼容版本。主库写入口须可隔离旧主，启用同步复制、定期物理基础备份、独立加密 WAL 归档与恢复点监控。实际备份间隔、归档延迟与切换后数据水位须满足客户 RPO。
- Redis 使用独立受控的 TLS 写端点与高可用切换。禁止共享测试缓存。会话、OAuth 流程和 DPoP 防重放依赖缓存，避免内存淘汰。切换时若无法确认防重放数据完整，先摘流量并等待至少 120 秒，作废会话及重新登记必要凭据。
- 内网部署 Casdoor，配置稳定的 HTTPS issuer、`pilot-web` 兼容客户端、`{ORIGIN}/auth/callback` 回调、机器 audience、scope 和稳定主体映射。关闭公开注册，移除所有示例身份。JWT 强在线认证重新取签名集。生产网关不接受本机试点角色密钥。部署者必须验证本地登录、目录接入、换钥及断公网操作。
- 用 [runtime.example](../deploy/production/runtime.example) 生成受控配置，不得直接运行占位示例。RUNTIME_ENV 使用仅继承 eac_runtime 的独立登录账号，禁止超级用户、表所有权、创建对象及越权角色。MIGRATION_ENV 使用同样参数但换为持有 DDL 权限的数据库所有者。数据库强制 sslmode=verify-full 与 target_session_attrs=read-write。缓存必须有密码。STORAGE_KEY 使用至少 32 字节高熵随机材料。USER_ROLES 按 issuer#sub 显式分权，ACCOUNTS 按业务账号配置 Token、Project、Write。默认禁写，确认防重后才能启用。
- TLS_DIR 仅挂载 server.crt、server.key 和 roots.pem。使用企业证书链和最小读取权限，容器 UID 65534 必须能读取。网关端口 8080 使用 TLS 1.3。生产模板使用本机回环端口 19441 至 19443，外层可信负载均衡器须校验证书名称、保留公开 Origin 和路径、只路由到就绪副本。多宿主部署需用调度器分散故障域，单机 Compose 演练不提供宿主机级容灾。
- 生产模板默认使用网关本地区。P3 的远端 Worker 保持短时内存租约，单 Worker 主动拉取，未实现跨网关共享租约。需将远端区绑定到单独的专用网关并验证路由。禁止仅把相同 Worker 注册表复制到三个随机分流的副本。

将与 revision 一致且经独立校验的源码放在运维节点 /opt/eac。SQL 与运维脚本随源码提供。保护本地镜像标签，启动前再次核对镜像 ID。在交付目录准备下列路径。EAC_OWNER 是运维节点 pg_service.conf 中的服务名，数据库密码通过受保护的凭据文件提供。

```sh
export TLS_DIR=/secure/tls RUNTIME_ENV=/secure/runtime.env MIGRATION_ENV=/secure/migration.env
export EAC_OWNER=eac_owner
docker compose config -q
docker compose run --rm --no-deps migrate
PGSERVICE="$EAC_OWNER" psql -X -v ON_ERROR_STOP=1 -f /opt/eac/deploy/production/roles.sql
```

迁移只做增量建表和索引，初次创建的 eac_guard 默认关闭。DBA 给运行登录账号授予 eac_runtime，给独立归档登录账号授予 eac_archive，审查继承权限。完成数据与身份核查后执行 activate.sql 并启动服务。

```sh
PGSERVICE="$EAC_OWNER" psql -X -v ON_ERROR_STOP=1 -f /opt/eac/deploy/production/activate.sql
docker compose up -d gateway
docker compose ps
```

`GET /livez` 用于进程存活探测，`GET /readyz` 校验恢复闸门、主库、Redis 和身份服务。身份故障时登录和强在线调用返回 503。建议由独立监控告警，就绪失败时不能依赖控制台登录。恢复后的管理台可查看近期中断。运行数据库角色对 events 仅有读取和指定列插入权限。独立归档账号只读事件，不得修改业务配置。

## 三、灰度升级、回退与密钥轮换

1. 记录原镜像 ID、数据库迁移版本、配置摘要、密钥版本和全部未决工单。备份并验证可恢复。迁移前评估控制表锁与生成列回填成本。P3 首次升级需停旧网关，旧程序在启动时可能误回收其他实例的在途调用。
2. 兼容版本升级时保留旧池，使用不同 Compose 项目名和 PORT_RANGE 启动新池，例如 `docker compose -p eac-green up -d gateway`。先执行增量迁移。按测试主体、少量请求、全量逐步切流，每步校验就绪、身份拒绝、调用号、未知结果、审计与延迟。不同版本之间不得共享不兼容的任务格式。
3. 异常时先停止新池接流，等待请求与租约排空，恢复兼容旧池。数据库撤权记录和业务回执继续保留。禁止回滚已成交的业务动作。同步调用超时 45 秒才转 UNKNOWN，已出站的异步写入同样只能先查原回执。
4. TLS 换证先分发新旧双信任根，再按池替换证书并验证新连接，最后移除旧根。身份密钥在内网发布新公钥并更换签名，撤下泄露公钥，清除受影响的会话和业务授权。已签发会话单独处置，不能只替换 JWT 密钥。
5. 存储密钥轮换前摘流量，关闭闸门并停止所有执行进程。保留加密备份。MIGRATION_ENV 中 STORAGE_KEY 指向新材料，PREVIOUS_STORAGE_KEY 指向旧材料，其他业务配置保持不变。运行 `docker compose run --rm --no-deps rekey`。每批 100 行，校验旧密文与关联 ID 后重封请求、结果和 OAuth 令牌。失败保持停机，可用同一组密钥重跑。核对 storage.rotated 审计事件，运行账号仅保留新密钥。旧密钥按备份保留计划隔离托管。

## 四、备份、恢复、归档

[运维工具](../deploy/production/vault.py) 通过 psql、pg_dump、pg_restore 访问数据库。EAC_DB 和 IDENTITY_DB 使用不同的 libpq 连接串，例如 `service=eac_owner` 和 `service=casdoor_owner`。P4_CONTAINER 仅用于一次性演练。部署方提供独立的密钥文件和非公开配置包。

```sh
export DEPLOYMENT=customer01 KEY_VERSION=rotation01
export EAC_DB=service=eac_owner IDENTITY_DB=service=casdoor_owner
export SIGNING_KEY=/secure/backup.key VERIFY_KEY=/trusted/backup.pub
export CONTROL_PASSPHRASE=/secure/control.pass IDENTITY_PASSPHRASE=/secure/identity.pass
export EVENTS_PASSPHRASE=/secure/audit.pass CONFIG_PASSPHRASE=/secure/config.pass
export CONFIG_BUNDLE=/secure/settings.tar
```

- **停写与数据库权限**。按 [P4.6 操作说明](P4.6-release.md) 停止双库写入、DDL、序列更新及配置变更，排空跨库流程。使用直连同一主库的稳定会话，禁止事务池化或读写分流。两个源库的备份角色均需能对所有用户普通表和分区表加 SHARE 锁，预留导出连接、锁表容量及空闲事务时限。遇锁冲突时停止本次备份，在维护窗口重新执行。核对新清单 barrier 为 `paired-share-v2`。备份和恢复须同时交付 vault.py、inventory.sql、recover.sql 及 activate.sql。为两库全表扫描、行摘要排序和序列核对预留时间与临时磁盘。备份角色需要读取序列的权限。
- **备份**。暂停 Casdoor 配置写入，摘流并排空任务，DBA 执行 `UPDATE eac_guard SET ready=false WHERE id=1`，停网关。记录共同时间点、签名密钥版本、业务库与身份库 WAL 水位。运行 `python3 deploy/production/vault.py backup /vault/checkpoint01` 和 `verify-backup /vault/checkpoint01`。工具分别加密两个逻辑导出和配置包，用 Ed25519 签名摘要清单。配置包由部署者准备，必须包含配置和密钥引用，私钥与解密口令独立存储。逻辑检查点不能代替连续 WAL 归档。
- **恢复前核对**。按 [P4.4 恢复步骤](P4.4-release.md) 提供含时区的实际故障时间。恢复命令追加 `--incident-at "$INCIDENT_ISO8601"` 强制检查 v2 格式、15 分钟窗口与完成时间。旧备份仅用于普通隔离恢复，升级前完成 v2 试恢复。配置输出目录须支持硬链接。核查两库 WAL、撤权证据及配置版本。
- **恢复**。将两个 DB 变量指向与原库隔离的空库，停止全部消费者，确认恢复点新鲜度及签名来源。运行 `python3 deploy/production/vault.py restore /vault/checkpoint01 --config-out /secure/restored.tar --incident-at "$INCIDENT_ISO8601"`。失败时保留隔离，重新准备空库。先执行角色复核，补放最新的 Casdoor 禁用名单和客户端撤销，重新签发敏感凭据。工具冻结全部历史实例、清除旧密钥和活动路由、撤销授权及业务令牌，取消未执行任务。恢复后以新实例号重新登记，策略、修订及授权重新核准。
- **对账**。使用独立只读业务库按 request_id、account、project、requester 核对单号，保存可验证的证据。在同一个隔离 psql 会话准备 [receipts.sql](../deploy/production/receipts.sql) 要求的临时 evidence 表，按已验证的项目与账号设置 eac.verified_project 和 eac.verified_account，执行脚本。无匹配时保留 UNKNOWN，不重发。其他不确定状态须由运维和业务方联合审查。核对新旧系统间撤权、未决写入和新增调用的差额，重建缓存并复测。恢复时业务库账号须有创建 schema 的权限，保留名称 `eac_restore_pending`。activate.sql 检出此标记或未决调用时拒绝开闸。禁止手工清除标记，失败时在全新空库重做。开闸时 epoch 更换，旧副本必须重启。
- **审计**。使用独立归档账号运行 `python3 deploy/production/vault.py archive /archive/batch01`，复制到独立不可变存储。使用 `verify-archive /archive/batch01` 验签并恢复到临时表逐字段比对。归档目标和临时目录都应加密。法务保留由 DBA 在 eac_legal_hold 指定 seq 与 case_ref。授权维护人员在确认异地副本可恢复后，使用数据库所有者执行 `prune /archive/batch01 --days 180`。只删除签名快照覆盖且超过期限的可删事件，跳过未决调用和保留项，写入删除证据。归档、导出与备份本身的到期清理由独立存储策略执行。
- **结果**。当前下载引用有效 10 分钟，到期释放密文。请求密文按 P2 规则清理。幂等键、回执及未决调用独立保留，禁止将结果清理等同于释放业务写入键。客户要求的 7 天业务结果策略需另行调整和验证。
