# M4A.2f 双栈隔离联测

[本地范围](m4a2.md) · [实验室手册](lab-host.md) · [IPv4 基线](m4a1.md)

**2026-12-28 通过。** 单网关双栈静态 DNAT 验证了 TCP 和 UDP 同号收发、失址与恢复、失联重启和双向撤销。真实 LB 阶段 38 次应通新流全部实收，26 次应阻断新流和 16 次 VIP 直连均无完整标记收据。六次 Claim 释放均在设备确认撤净后进行。多网关、高可用、Firewall 与发布资格另验。

下文的阻断按应用探针判断。TCP 未建连，UDP 未收到应用回显，后端没有对应的完整标记收据。拒绝连接和超时均可满足探针条件。TCP 建连失败时不会发送标记，不能据此判断 SYN 是否抵达后端或链路上是否有响应包。

## 复建边界

仿 M4A.1d 建独立项目。在 lab-host 内只用临时项目、临时网络和全新的 K3s VM。保留原 lab、lab0、LABUP、labnet、k3s、历史材料和原 Claim。所有 kubectl 命令均在临时 m6k3s 内执行。先核实[常驻基线](lab-host.md#先检查常驻环境)和临时资源均空闲。

| 临时对象 | IPv4 | IPv6 |
| --- | --- | --- |
| en6wan 内的 wan0 | 10.40.0.1 | fd40::1 |
| OPNsense 26.7 Nano vtnet1 | 10.40.0.2 | fd40::2 |
| 候选盘内部 VNET 回显 | 10.92.0.40 | fd92::40 |
| 最终盘 vtnet2 → en6gw 内的 en6back | 10.51.0.2 → 10.51.0.1 | fd51::2 → fd51::1 |
| en6gw 内的 en6up → m6up0 上的 OVN 下一跳 | 10.93.0.30 → 10.93.0.2 | fd88:93::30 → fd88:93::2 |
| m4a2 项目内 m6net 的节点网 | 10.91.0.0/24 | fd88:91::/64 |
| lb-test/dual 的 VIP | 10.92.0.40 | fd88:92::40 |

WAN 客户端没有默认路由。仅为两阶段的目标 VIP 配置经 vtnet1 地址的精确主机路由，用于核实不能绕开 DNAT 直连。两块来宾盘分别验证固定后端和真实 LB。双栈测试沿用 TCP、UDP 同号 56301。转发仅在 en6gw 内开启，主机两族转发保持关闭。独立的 nftables 表默认拒绝入站及转发，只允许必要的本地通信、邻居发现、管理连接、指定 WAN 客户端到 VIP 的两个端口协议和回包。到 VIP 的源地址改为 en6up 同族地址，不验证源地址透明传递。

使用独立上联 M6UP，核实 m6net 的实际 OVN 下一跳，不能直接套用表中历史值。节点 10.91.0.10 和两个 VIP 均配置精确路由。en6gw 内到 WAN 客户端的回程经 vtnet2。管理连接限临时节点到 10.93.0.30:19443，转发到来宾管理面，校验临时 CA 和 opnsense.internal。Controller 仅获 Read、Write。设备授权只允许两族 WAN 和相应目标 /32、/128 的 56301 TCP、UDP，逻辑和实际额度各 4。

## 复测入口

本入口从 `8cdff72` 起锁定 0.8.1 最终实验包。回放 0.8.0 需使用旧版本入口。两次复测的构建和结果分别记录。

K3s 使用[双栈环境](lab-host.md#复建双栈-lb-冒烟环境)的 Pod 与 Service CIDR，使用官方 LB v0.4.0 的 amd64 镜像和项目专属的受限证书。按[LB 消费者准入](m4a1.md#lb-消费者准入)渲染 NAT 专用补丁并核实两份 Deny 绑定，入口会以 Manager 身份验证 Explicit Reserve 正反例。Service 为 RequireDualStack、Local，选择 dual-a。用[记录实收的回显程序](../experiments/m4a2/echo/main.go)构建临时镜像，设置 GEN=a。只记录每项的实际协议、族和 15 字符随机标记。先查两个 VIP 各两个监听，直接请求四项，确认后端可用。

```sh
export CGO_ENABLED=0 GOOS=linux GOARCH=amd64
go build -mod=readonly -o bin/m4a2-wan ./experiments/m4a2
go build -mod=readonly -o bin/m4a2-echo ./experiments/m4a2/echo
go test -mod=readonly -tags=integration,m2,m4a2 -c -o bin/m4a2.test ./internal/controller
```

在 lab-host 的 /srv/lab/m4a2-wan 内放置 [wan](../experiments/m4a2/wan.go) 和 [observe.sh](../experiments/m4a2/observe.sh)，在 /srv/lab/m4a2-gw 内按插件仓库的 [pf-console](../../opnsense-external-nat/tests/m4a2/pf-console) 约定提供串口只读检查。目录、脚本和程序均为 0700。改用其他临时网关目录时，同步修改临时副本中 observe.sh 的 console 路径和 pf-console 的 chdir 路径。先用 fixed 在候选盘验证。确认设备资格后在全新最终盘复核版本、权限和组合。查空后才可联写。

在临时 m6k3s 安装本仓三个 NAT CRD。准备 /run/m4a2 目录和 /srv/m4a2-nat 可执行目录，均为 0700。在前者按仓库路径放置 config/examples/claim-consumer.yaml、internal/controller 工作目录和根下的四份 0600 文件。kubeconfig 仅连接该节点的回环 API，cluster-uid 为 kube-system UID，api 和 ca.crt 在实验室内直接传递。将测试程序放在后者。

```sh
cd /run/m4a2/internal/controller
ENAT_M4A2=isolated /srv/m4a2-nat/m4a2.test -test.v -test.run '^TestM4A2$' -test.timeout 100m
```

[专用入口](../internal/controller/m4a2_test.go)在每个阶段落盘 stage，最多等待 10 分钟。回到 lab-host 执行下列命令，每次换未使用的起始源端口，按阶段替换 all。每轮为每个组合发两次新流，direct 额外向两族 VIP 各发 TCP、UDP 直连。检查精确规则和跨阶段标签，按随机标记核对后端实收。禁止沿用旧连接作为证据。

```sh
/srv/lab/m4a2-wan/observe.sh lb all 48000 direct
```

仅在核对通过后向临时 VM 的 /run/m4a2/continue 写入与 stage 完全相同的阶段名，权限 0600。失败时暂停，不跳过证据或移除保护。完成后先确认设备、PF、日志与 Claim 撤净，再正常删除 Service，核实 OVN 监听回收。删除一次性凭据、磁盘、网络、证书和临时项目，复查常驻环境。

## 0.8.1 隔离回归

2026-12-28 使用 Controller `8cdff72` 对应的测试入口，Linux amd64 联测程序 SHA-256 为 `47582f4b2b35bd9df90f4f35c4ad4601347cca73ec8c40af953ba33a81501fff`。临时单节点 K3s v1.37.4+k3s1 使用独立 OVN 项目，LB v0.4.0 镜像摘要为 `sha256:65947cb1d77a387eee65f8c744ab7af19e012a47c8fb3be152fbce544a3bc05e`。两份准入策略均为 Fail，绑定均为 Deny，联测入口通过消费者正反例。

[候选与最终盘记录](../../opnsense-external-nat/docs/m4a2-device.md)分别列出包摘要和构建来源。候选盘保持 Unsupported，九组固定后端 WAN 共 46 次实收、26 次阻断，另 12 次 VIP 直连未收到完整标记。原生 configd 在回执后重绑。IPv4 地址恢复而 IPv6 事实未知的两轮中，revision 保持 30。事实恢复后仅 IPv4 端点换版。最终实验包使用另一块全新盘，限定 OPNsense 26.7 CE amd64。独立管理身份只有 Read 和 Write。管理连接经 en6gw 代理，临时节点通过 TLS 主机名和信任链校验，宿主双族转发始终关闭。

下表是最终盘独立观测结果。端点版本依次为 TCP4、UDP4、TCP6、UDP6，与各自逻辑版本一致。直连列的横线表示该轮不做额外直连。

| 检查点 | 探针参数 | revision | 端点版本 | WAN 实收 / 阻断 | 直连拒绝 |
| --- | --- | --- | --- | --- | --- |
| 启动前 | empty 52000 direct | 56 | — | 0 / 8 | 4 |
| dual | all 52020 direct | 68 | 57、63、60、66 | 8 / 0 | 4 |
| offline | all 52040 | 68 | 57、63、60、66 | 8 / 0 | — |
| three | no6udp 52060 | 71 | 57、63、60、— | 6 / 2 | — |
| ipv4 | v4 52080 | 74 | 57、63、—、— | 4 / 4 | — |
| restored | all 52100 direct | 80 | 57、63、75、78 | 8 / 0 | 4 |
| ipv6 | v6 52120 | 86 | —、—、75、78 | 4 / 4 | — |
| empty | empty 52140 direct | 92 | — | 0 / 8 | 4 |

`TestM4A2` 用时 140.72 秒，含七次独立检查点等待。64 次 WAN 新流中 38 次逐项回显且后端各实收一次，26 次按预期阻断，另 16 次直连无完整标记。移除管理 CA 并重启 Manager 时，四份 Claim 与四项映射保持保护。恢复后 IPv6 UDP、TCP 分别在 revision 71、74 核清再释放，重建后复用映射 ID，Claim UID、端点版本和 PF 标签更新。保留项的 PF 标签不变。IPv4 两项在 revision 86、IPv6 两项在 92 核清再释放。六份 Released 回执均匹配 generation 2。

最终网关 Ready，逻辑与实际占用均为零，PF 独立验空且无 Anchor 风险。申请、日志与 Claim 均已回收。后端 Pod 无重启，两个 VIP 各保留两个监听。en6gw 直测四项各 3/3。

正常删除临时 Service 后，OVN 监听归零。额外运行历史 LB 停服探针，TCP4、UDP4、UDP6 各 1/1。TCP6 两次均为 0/1，独立检查发现主机路由仍指向 OVN 下一跳，连接报 `Network is unreachable`，未建连。旧探针仅接受拒绝或超时，故这项单列，未计入上述 WAN 联测。

清理完成后，仅余 default、lab 两个项目。一次性网关盘、网络、代理、凭据、证书、临时节点和联测文件均已清理，宿主 IPv4、IPv6 转发均为 0。常驻 k3s Ready，LB 1/1，lab-hold 仍为 10.90.0.40 Confirmed Protected，原 80:30530/TCP 监听保留，HTTP 三次返回 lab-A。历史目录保留。

## 0.8.0 历史联测

2026-12-28，Controller 基于 `7c2ddd7`，插件基于 `926cd17`，随本次联测增加实验入口。临时集群为 K3s v1.37.4+k3s1 单节点，Incus OVN，正式 LB v0.4.0 amd64 运行镜像摘要 `sha256:65947cb1d77a387eee65f8c744ab7af19e012a47c8fb3be152fbce544a3bc05e`。两份准入均为 Fail 和 Deny，四个监听共用 NodePort 32389。通过独立客户端从网关网络直接访问两个 VIP，TCP、UDP 各 3/3。此项仅验证后端和路由。

Controller 联测程序 SHA-256 为 `975b5e3b587fd811b80654ca9e87707989ce53ee99d46614237a25a1b660f259`。进入临时 VM 后核对摘要和服务守卫。使用候选盘实测的 PF 回读为 inet 和 inet6 各两对精确 rdr 与 tagged pass。TCP 有 flags S/SA，UDP 不带该选项。

### 候选盘固定后端

0.8.0 候选包的 SHA-256 为 `22a846949d9798a9703dea64ae291baf38c56b03f00a1f77674b6d3432cd5e06`，构建保持 Unsupported。调用来宾内已安装的插件服务，未接入 Controller。每行统计一轮，按 TCP4、UDP4、TCP6、UDP6 顺序列出实际入口版本。直连检查另计。

| 操作 | 设备 revision | 实际入口版本 | WAN 实收 / 阻断 |
| --- | --- | --- | --- |
| 空 | 2 | — | 0 / 8 |
| 开四项 | 14 | 3、6、9、12 | 8 / 0 |
| 撤 IPv6 UDP | 17 | 3、6、9、— | 6 / 2 |
| 重开 IPv6 UDP | 20 | 3、6、9、18 | 8 / 0 |
| 移除 WAN 的 fd40::2 | 22 | 3、6、暂停、暂停 | 4 / 4 |
| 恢复原址 | 28 | 3、6、23、26 | 8 / 0 |
| 撤 IPv4 | 31 | —、—、23、26 | 4 / 4 |
| 撤净 | 34 | — | 0 / 8 |

失址及恢复阶段在来宾调用 observe 和 rebind，检查持有的四项声明、无风险及映射版本 3、6、9、18 不变。未测自动巡检的恢复延时。失址时没有可用 IPv6 地址，阻断同时核对 PF 及实收。单项撤销另在地址可用时验证。空态、开四项和恢复原址时各做四次直连 VIP 检查，均无完整标记收据。

### 最终盘与正式 LB 联测

[0.8.0 最终实验包](../../opnsense-external-nat/docs/m4a2-device.md) SHA-256 为 `2aab7360d4c3fdcc66a1bd88c8942f29128bce0cda14d3010390d5a1abc8b8a4`。管理面在 en6gw 内用 systemd-socket-activate 和 systemd-socket-proxyd 将 10.93.0.30:19443 转发至 127.0.0.1:19443 的来宾 LAN 端口。TLS 1.3 主机名与信任链核验通过。首次状态 Unknown，完整 Observe 后核实 Ready、空声明、无风险。设备只按本地授权公布四项静态单入口 DNAT 能力。

每阶段按表中起始源端口依次检查。版本按 TCP4、UDP4、TCP6、UDP6 排列，本轮逻辑和实际版本相同。表内直连单独统计。offline 只移除 Controller 的管理 CA，在申请撤销 IPv6 UDP 后重启 Manager，独立观察客户端仍持有 CA。

| stage | 探针参数 | 设备 revision | 版本 | WAN 实收 / 阻断 | 直连拒绝 |
| --- | --- | --- | --- | --- | --- |
| 启动前 | empty 48000 direct | 56 | — | 0 / 8 | 4 |
| dual | all 48020 direct | 68 | 57、63、60、66 | 8 / 0 | 4 |
| offline | all 48040 | 68 | 57、63、60、66 | 8 / 0 | 未测 |
| three | no6udp 48060 | 71 | 57、63、60、— | 6 / 2 | 未测 |
| ipv4 | v4 48080 | 74 | 57、63、—、— | 4 / 4 | 未测 |
| restored | all 48100 direct | 80 | 57、63、75、78 | 8 / 0 | 4 |
| ipv6 | v6 48120 | 86 | —、—、75、78 | 4 / 4 | 未测 |
| empty | empty 48140 direct | 92 | — | 0 / 8 | 4 |

- WAN 共 64 次新流。应通的 38 次均原样回显，后端每个标记精确实收一次。应阻断的 26 次及另外 16 次直连 VIP 均符合预期，TCP 未建连、UDP 无应用回显，后端均无完整标记收据。测量只覆盖新流。管理失联期间尚未执行撤销，原四项继续开放，四份 Claim 均保持保护。
- 以默认双族申请，按族或协议撤销，再用显式 IP 重建 IPv6。保留项的 Claim、日志身份、版本、提交时间和 PF 标签不变。IPv6 两项均复用原 mappingID，Claim UID、映射版本、入口版本及标签均更新。
- [Release 前检查](../internal/controller/m4a1_release_test.go)对每个 Claim UID 单独核实日志已确认撤销、设备完整观察无残留。首次 IPv6 UDP 和 TCP 分别在 revision 71 和 74 核清，两项 IPv4 在 86 核清，最后两项 IPv6 在 92 核清。六份 Released 回执均匹配原 UID、当前请求和 generation 2，随后对象消失。独立 PF 读取在各阶段检查点进行。
- 多项申请的顶层 status.eligible 保持 Unknown。当前代码只在单项决策时将资格上投。四项稳定时 status.decisions 逐项均为 True，每个入口的 Eligible、Applied、ConfigSynced 和 RuntimeVerified 均为 True。验收按逐项状态、实际 PF 和实收判断。
- TestM4A2 用时 231.37 秒（含等待独立检查），退出码 0。最终网关 Ready，逻辑和实际占用均为零，无未决风险、动作或隔离，专用 Anchor 已空，申请、日志和 Claim 已回收。保留的后端 Pod 无重启，两个 VIP 仍各有两个监听，网关网络内直测四项各 3/3，排除后端退出造成的假阴性。

### 回收与复核

Controller 退出后删除临时 API 凭据和管理代理，设备端撤销联合账户并清授权，revision 93。最终盘完成 lab46 退役故障复验并独立确认 PF 为空。核对 Service UID 后正常删除双栈 Service，两族 OVN 监听均已回收，Claim 仍为零。后端保持运行时，原 VIP 的四项直测均无回显。

移除两块实验盘、介质、临时 K3s、受限证书、m4a2 项目、M6UP、m6net、m6up0、临时路由、两个网络命名空间及临时文件。复查仅有原 default、lab 项目，宿主无默认路由，IPv4 和 IPv6 转发均关闭。原 k3s Ready，LB 1/1，原 Claim UID 不变，lab-hold 为 10.90.0.40 Confirmed Protected。labnet 仅原监听，echo 仍为 80:30530/TCP，HTTP 回显 lab-A。历史材料保留。
