# P8B 单网关端到端测量

仅用于获准的可销毁实验室。使用同轮插件仓库 tests/p8b 的隔离来宾、实验资格包、单个 IPv4 Static TCP DNAT 授权、508 个独立回显监听和原生巡检。使用全新 API 身份，仅授予 Read、Write。管理操作另用本地管理员。不要向常驻 K3s 注册测试资源。

## P8B.1 准备

在 Controller 仓库根目录执行，OUT 指向私有临时目录。离线 envtest 使用当前平台的 1.37.0 二进制。

```sh
go test ./experiments/p8b/https
go test -tags 'integration m2' -count=1 -run '^TestP8B(Objects|Offline)$' ./internal/controller
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o "$OUT/https" ./experiments/p8b/https
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go test -c -tags 'integration m2' -o "$OUT/manager.test" ./internal/controller
```

Linux 临时目录内保留 charts/external-nat-controller/crds 和 internal/controller 的相对布局。由独立 netns 执行，只有 lo、wan0 (10.40.0.1/24)，无默认路由。127.0.0.1:9443 经隔离管理网 TCP 转发至测试设备，TLS 校验 opnsense.internal。/run/m2 权限 0700，ca.crt、api 各 0600，后者为本轮 API key:secret 无换行。不得记录、提交或复用凭据。执行前检查设备无旧声明、风险、保护事件、残留规则，按组授权，巡检并确认 Ready。

## P8B.2 HTTPS

```sh
./https -inventory 0 -batch 8 -rounds 3 > group.jsonl
```

- 独占一个网关。存量 0、50、100 分别加 1、8，额度等于两者之和。100 档核实无误后才考虑 500。经同一客户端分批预置和清空。每轮检查、新增、观察、WAN 新流、仅更新描述、观察、新流、删除、观察。逐项核对声明与入口，首个新增端口抽样。将本组新增的来宾收据与 probe 和 target_port 一一核对。
- elapsed_us 含客户端协议处理和传输。按动作单独取中位数、最大值和失败数。round=0 的准备与清场单列，flow 单列。小样本不估算尾部分位。每个写回复都需后续观察，pending 表示仍需确认。保留失败和 HTTP 状态，不按成功样本覆盖。
- 两套工具共享 /run/m2/p8b.pending。中断或失败后停测，确认进程已退出，独立读取设备声明、版本、运行态和风险，按原身份处理未完成责任，复核空库空锚后再人工解除标记。不得盲目重复请求。清空、撤回授权并复验后再切换档位。

## P8B.3 Controller

在 internal/controller 目录使用同一网络隔离和 Linux 版 KUBEBUILDER_ASSETS。每次运行全新 envtest。只模拟 Service 的 LB 地址，由真实 Manager 处理一个 Service、一个 NATMapping 和一个 NATGateway。1、8、32 条用 controller 32，100 条用 controller 100。

```sh
ENAT_P8B1=8 ../../manager.test -test.v -test.run '^TestP8B1$' -test.timeout 20m
```

从创建声明到全量状态确认计时。抽查首、中、末端口，核对设备和收据。删除计时包含回收日志对象，另验设备为空及新连接阻断。记录总墙钟和轮询粒度，区分端到端等待上限与单请求的读 10 秒、写 30 秒。该组不涉及真实 LB 分配、Claim 或生产发布资格。

## P8B.4 至 P8B.6

在相同规模上叠加管理页读取、手动核对、巡检与紧急停用，区分忙、响应超时和最终生效。验证回复不确定、临时离线及重启后的独立复核和安全清理。单独比较在线备份的耗时和写入影响。发现新流误投、旧记录未清、保护不确定或超时即停止扩量。仅对实测路径提出容量建议。升级、恢复和卸载留到 P8C。

可选 ENAT_P8B_RESTART=1 在收敛后停止并重启 Manager，要求所有入口的核实时间向前推进，逻辑版本、入口版本及网关 revision 不变。创建、重启、删除分别限时 300 秒，轮询间隔 250 毫秒。

单独执行 `./https -inventory 0 -batch 8 -rounds 1 -lost-reply` 可在客户端内部丢弃已验证的成功创建回执，独立观察并校验全部八项后继续。该实验不模拟服务端断开，也不证明 Controller 在网络中断时的表现。

详细口径如下。

- 独立证据读取沿用 M2 夹具，读超时 20 秒，允许只读重试。业务 Manager 与直测客户端保持默认 10/30 秒。重启前须连续两次观察到网关 Ready、无隔离及未结束轮次、资源版本相同，停机后再查。未核清的轮次仍须保留保护。
- 新的写入样本用 write_started_us 标记 Linux Unix 微秒，first_external_port 和 count 标明连续批次。对齐来宾时钟后才能将备份区间与写请求比较。缺时间戳的早期样本只计耗时。
