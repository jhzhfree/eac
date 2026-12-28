# 网关提交与回执恢复

提交 POST /v1/call/desk/submit 前，网关先保存唯一执行记录，将执行决策号放入 Idempotency-Key。EAC 使用启用了 RequireProof 的独立设备，并按既有业务审批流程执行。若响应丢失，向 GET /v1/receipt/desk/submit 发送同一键。每次请求用设备的 Ed25519 密钥为实际方法、URL、令牌和新 jti 生成 DPoP。密钥和请求键均不应写进 URL 或访问日志。

查单仅接收一个 Idempotency-Key 请求头，取值为 1 至 64 个英文字母、数字、下划线或连字符。EAC 在当前实例和工具范围内定位原调用，再执行与 GET /v1/status/{id} 相同的账号、委派、版本和授权检查。查询 UNKNOWN 工单可能触发下游回执读取和本地状态更新，不会重新提交工单。

HTTP 202 表示待处理或待核实，HTTP 200 仍需读取 status，只有 SUCCESS 可确认成功。查单失败时先核实原业务记录，禁止自动换键重发。网关仅向上层暴露调用号和状态。

## 验证

在隔离的 PostgreSQL 和 Redis 上设置 EAC_TEST_DATABASE、EAC_TEST_REDIS，运行以下命令。测试模拟工单提交后连接中断，核对原调用号、工单数量和跨主体拒绝。

```sh
go test -race -count=1 -run '^TestLostReceiptRecovery$' ./internal/pilot
```

可选的跨仓库实验需同级 agent-iam 和 ai-governance-gateway 分支，按 IAM 的 Keycloak 联调文档准备依赖。EAC_IAM_LAB 只能指向可信的本地 IAM 工程，该模式会执行其中的 tests/run-keycloak-proxy.sh。测试自动创建一次性设备，模拟 EAC 审批人和调度器，使用真实运行时路由和 TLS 工单服务，并断开两段写响应。子进程最多运行 10 分钟，包含 Keycloak、IAM 和网关冷启动。外层测试需给数据准备和清理预留时间。

```sh
EAC_IAM_LAB="$(cd ../agent-iam && pwd)" go test -race -timeout 12m -count=1 -v -run '^TestLostReceiptRecovery$' ./internal/pilot
```
