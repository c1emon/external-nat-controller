# M4A.3g 与 3h · IPv6 Firewall 隔离联测

[本地约定](m4a3.md) · [上轮复建记录](m4a2-lab.md) · [设备记录](../../opnsense-external-nat/docs/m4a3-device.md)

## 隔离边界

仅适用于获准的一次性实验。沿用 M4A.2f 的临时项目 m4a2、m6net 和新建的 m6k3s。常驻 lab、k3s、LABUP、lab0、labnet 和 lab-hold 不参与写入。执行前后均按[实验室手册](lab-host.md)核对。不得复用历史地址或下一跳，先确认无重叠、无其他占用。

本次使用 10.92.0.40 和 3ffe:6e61:7403::40。这一 IPv6 字面量满足两端 Direct 地址分类，仅在封闭实验内使用，不对外发布，也不能据此推断公网路由可达性。上轮 ULA VIP 不满足直连资格。WAN 和网关网络空间无默认路由。WAN 客户端到两族 VIP 都有经 OPNsense 的精确主机路由，切换时不更改路由。

| 位置 | 地址与路径 |
| --- | --- |
| en6wan / wan0 | 10.40.0.1、fd40::1，经隔离桥到来宾 vtnet1 的 10.40.0.2、fd40::2 |
| 3g 固定后端 | OPNsense 内一次性 VNET，两个 VIP 各有一个 TCP 和一个 UDP 回显监听 |
| 3h 来宾回程 | vtnet2 的 10.51.0.2、fd51::2 经 en6back 的 10.51.0.1、fd51::1 到两个 VIP |
| 3h 后端路由 | en6up 的 10.93.0.30、fd88:93::30 经 M6UP 的 OVN 下一跳 10.93.0.2、fd88:93::2 到 m6net |
| 管理面 | 临时节点 10.91.0.10 经 10.93.0.30:19443 到来宾 LAN 的 HTTPS，仅授予 Read、Write |

只在 en6gw 启用转发，独立 nftables 默认拒绝入站和转发。允许本地通信、邻居发现、临时节点管理流量、WAN 客户端到两个 VIP 的 56301 TCP 与 UDP 及回包。到 OVN 的流量使用 en6up 同族地址做源转换。该转换不改变目标 VIP 和端口，不验证源地址透明性。

## 独立观察

在 Controller 仓库根目录构建 [WAN 探针](../experiments/m4a2/wan.go) 和[标记回显](../experiments/m4a2/echo)。在 lab-host 将探针和[观察脚本](../experiments/m4a3/observe.sh)放入 /srv/lab/m4a3-wan，名称为 wan、observe.sh。将[串口观察工具](../../opnsense-external-nat/tests/m4a3/pf-console)放入 /srv/lab/m4a3-gw。目录和程序权限均为 0700。

```sh
export CGO_ENABLED=0 GOOS=linux GOARCH=amd64
go build -mod=readonly -o bin/m4a3-wan ./experiments/m4a2
go build -mod=readonly -o bin/m4a3-echo ./experiments/m4a2/echo
```

每个检查点运行一次 `/srv/lab/m4a3-wan/observe.sh fixed wall 40020`，按实际情况替换后端、模式和首个源端口。每轮换八个未用源端口，分别向 WAN 和 VIP 各发 TCP4、UDP4、TCP6、UDP6。逐一比对响应及后端标记，放行必须实收一次，阻断必须无完整标记收据。TCP 未建连时不发送标记，不能推断 SYN 是否到达后端。每轮前后精确核对专用 Anchor，包括行数、地址、端口、协议、标签、TCP flags 及 tagged。串口异常不计入通过，恢复后更换源端口再核对原阶段。

模式 all 表示四项 DNAT，wall 表示 IPv4 DNAT 和 IPv6 直连。tcp、udp 在 wall 基础上只保留对应的 IPv6 协议。v4 只保留 IPv4 DNAT，direct6 只保留 IPv6 直连，empty 全空。

## 3g · 固定后端

2026-12-28。设备候选来自插件 `19a1530`，WAN 探针 SHA-256 为 `4b3a744f49251363a6cfee3eb10f4cb5e3fb60defde35628fed52518efb19602`。IPv4 DNAT 与 IPv6 Firewall 同时生效时，专用 Anchor 恰有两条 rdr、两条带 tagged 的 pass、两条仅有独立 label 的直连 pass。

| 设备动作 | 观察模式 | 首源端口 | revision | 实收 / 阻断 |
| --- | --- | ---: | ---: | ---: |
| fixed | empty | 40500 | 2 | 0 / 8 |
| open | wall | 40020 | 14 | 4 / 4 |
| delete-udp | tcp | 40040 | 17 | 3 / 5 |
| reopen | wall | 40060 | 20 | 4 / 4 |
| drift | udp | 40080 | 22 | 3 / 5 |
| restore | wall | 40100 | 26 | 4 / 4 |
| to-nat | v4 | 40120 | 29 | 2 / 6 |
| nat6 | all | 40140 | 35 | 4 / 4 |
| to-direct | v4 | 40160 | 38 | 2 / 6 |
| direct6 | wall | 40180 | 44 | 4 / 4 |
| delete4 | direct6 | 40200 | 47 | 2 / 6 |
| delete6 | empty | 40220 | 50 | 0 / 8 |

初次 40000 空态探针在读取收据时串口超时，已排除。恢复后重读空态并从 40500 重测。12 组共 96 条新流，32 次实收、64 次按预期阻断。逐组检查 IPv4 保留项标签、UDP 单独撤销与重建、TCP 偏差恢复及两次模式切换。重建项均换标签，保留项均未变。IPv4 VIP 直连全程未收到标记。

## 3h · 正式 LB 联测

在 lab-host 内独立运行 Incus 6.0.4、OVN、K3s v1.37.4+k3s1 单节点和 LB Controller v0.4.0。LB 镜像摘要为 `sha256:65947cb1d77a387eee65f8c744ab7af19e012a47c8fb3be152fbce544a3bc05e`。lb-test/dual 使用 RequireDualStack、externalTrafficPolicy Local，两个 VIP 均开放 56301 TCP 和 UDP，节点端口同为 32765。先通过直达路径独立核实四种组合，再经 OPNsense 验证。仅对本轮临时资源操作。

按 [2f](m4a2-lab.md) 准备独立 K3s、准入、CRD、目录和 0600 文件。复用临时目录名，按本轮 VIP、CA 和集群身份重新填充。管理地址与 TLS 名称分别是 10.93.0.30:19443 和 opnsense.internal。通过管理通道核对兼容等级、权限、六项单入口授权、4 个声明与 4 个端点的额度、完整观察和空态。

```sh
# 管理机，Controller 仓库
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go test -mod=readonly \
  -tags=integration,m2,m4a2,m4a3 -c -o bin/m4a3.test ./internal/controller

# 只在本轮的 m6k3s，核实程序摘要后执行
cd /run/m4a2/internal/controller
ENAT_M4A3=isolated /srv/m4a2-nat/m4a3.test -test.v -test.run '^TestM4A3$' -test.timeout 100m
```

[专用入口](../internal/controller/m4a3_test.go)每次写入 stage 后最多等待十分钟。由 lab-host 独立执行 `/srv/lab/m4a3-wan/observe.sh lb all 48000`，按下表替换模式及首个源端口。核对 PF、跨阶段标签及 Pod 收据后，在临时节点的 /run/m4a2 下将同名阶段写入 0600 临时文件，原子改名为 continue。失败时停在原阶段，保留保护。系统盘与插件资格见[设备记录](../../opnsense-external-nat/docs/m4a3-device.md)。

### 2026-12-28 结果

Controller `036e15f` 对应的 Linux amd64 测试程序 SHA-256 为 `a2154924573ec4874c6f3d2b732b595e5b18ac03464d13fe6ed53cfe44b2a170`。OPNsense 26.7 CE amd64 与 0.9.0 最终实验包。K3s 侧核实 TLS 1.3、信任链与主机名。首次设备状态 Unknown，完整 Observe 后复核 Ready、空态、六种组合的 multipleExternalEntries 均为空数组、六项逐项 Allow。管理账户只有 Read 和 Write。映射前单独验证一轮空态，47000 起的 8 条全阻断，未计入下表。

| 检查点 | 模式 | 首源端口 | revision | IPv6 端点版本 TCP / UDP | 实收 / 阻断 |
| --- | --- | ---: | ---: | --- | ---: |
| dual | all | 48000 | 67 | 59 / 65 | 4 / 4 |
| offline | all | 48020 | 67 | 59 / 65 | 4 / 4 |
| firewall | wall | 48040 | 79 | 74 / 77 | 4 / 4 |
| tcp | tcp | 48060 | 82 | 74 / 无 | 3 / 5 |
| mismatch | tcp | 48080 | 82 | 74 / 无 | 3 / 5 |
| restored | wall | 48100 | 85 | 74 / 83 | 4 / 4 |
| dnat | all | 48120 | 97 | 92 / 95 | 4 / 4 |
| empty | empty | 48140 | 109 | 无 / 无 | 0 / 8 |

- 管理失联通过移除临时网关引用的 CA ConfigMap 模拟。此时请求切换为 Firewall，等两项旧 IPv6 写前日志均标记 Cleaning 且尚未撤回，再重启 Controller。新写者接续原日志，复核两项仍在清理且标记 ModeChanged，四项 Claim 仍为原 UID 且 Reserved。独立观察仍见四项原 DNAT，新流只能经 WAN 抵达。
- 恢复 CA 后，两个旧入口在版本 73 核清撤回。两个协议分别更换 Claim UID，重新取得保护后开放 Direct。只撤 IPv6 UDP 时在 82 核清，保留 TCP。再申请 UDP6 外部 8443 到 Service 56301，平台策略允许该端口组合，业务决策为 FirewallPortMismatch、Eligible=False。设备状态保持 82，仍为三项。此负例检查决策和完整规则集，WAN 探针仅使用 56301。恢复同端口申请后，UDP6 获得新 Claim 和端点版本 83。
- 切回 DNAT 时两项直连在 91 核清撤回。两次切换的同协议旧入口都先退出，再以新身份重建。IPv4 在最终删除前始终使用端点 56、62，首次应用时间、Claim UID 和 PF 标签未变。最后四项在 109 核清，合计九次 Release 都由[独立观察](../internal/controller/m4a1_release_test.go)在提交前核对日志、完整设备视图和旧入口缺席，再检查真实 LB 的 Released 回执。
- TestM4A3 通过。八组 64 条新流共 26 次实收、38 次阻断，逐项符合预期。专用 PF Anchor 为空、emptyVerified 为真且 anchorRisk 为假，设备额度占用、NATMapping、映射日志和 Claim 均归零。仅覆盖单网关隔离路由和新流。未验证公网可达性、存量连接、源地址透明性或 HA。

### 清理与常驻复核

结束后先确认专用 Anchor、映射、Claim 和映射日志为空，管理进程已退出。唯一的 NATGatewayAction 为初始化时的 confirm，状态 Completed / Confirmed，UID 与 edge 的 confirmedBy 一致。进程退出后验证 Webhook 已停，单独删除这条记录被拒绝。未关闭准入或强拆 finalizer，随本轮临时 VM 一同移除。

关闭管理代理、断开临时上行，撤销设备管理身份并完成退役。核实 Service UID 后正常删除 dual，两个 VIP 的 OVN 监听各由两项归零。核销临时证书，删除本轮来宾、双栈 VM、m4a2、网络和精确路由、两个网络命名空间、临时文件与凭据。

最终仅余 default 和 lab 项目。宿主 IPv4、IPv6 转发均关闭，无默认路由。常驻 K3s Ready、LB 1/1、lab-hold 在 10.90.0.40 上 Confirmed / Protected。原 Service 保留 80:30530/TCP，独立复查连续三次返回 lab-A。历史目录 m3-20261227 和 dual040 均保留。
