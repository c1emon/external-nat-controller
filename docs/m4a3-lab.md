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
