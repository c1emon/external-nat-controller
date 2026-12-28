# M4A.6d～6e 隔离综合回归

## 环境与判据

使用 lab-host 内一次性 KVM 网关、无默认路由的 en6wan，管理、后端与 WAN 隔离。OPNsense 26.7 CE Nano amd64，插件产品代码 `34bb672`、[测试夹具](../../opnsense-external-nat/tests/m4a6/README.md) `31aa108`，Controller 产品代码 `2717d83`、[联测入口](../experiments/m4a6/README.md) `f6dcfbb`。Linux amd64 实际执行程序 SHA-256 为 `3e742d99cf6d36fc44504a8ec8d39fa5f05d137012c8ec7abe2f7e71e4668e9e`，传输后复核。每轮均用独立可写盘，先构建、安装和验空默认候选，再验证隔离实验包。版本均为 0.10.0。仅实验副本启用限定能力。

[6d 设备实测](../../opnsense-external-nat/docs/m4a6-device.md)使用独立 VNET 固定后端。D01～D10 共 118 条新流，69 条实收、49 条阻断。旧址流量由固定邻居送达网关。D07 返回原地址后一次探针早于 60 秒，首条超时后中止，另列。D10 满批新增有逐项加载成本，后续性能评估应保留这一样本。

6e 使用独立 m4a2 项目、M6UP、m6net、m6k3s，Incus OVN、K3s 和正式 incus-lb-controller v0.4.0。每轮从创建 Service 前的快照开始，临时管理身份只授予插件 Read 与 Write。核对专用 CA、主机名与证书指纹。三轮发流均使用 [5h 批量观察器](../experiments/m4a5/observe.go) 和 [pf-console](../experiments/m4a5/pf-console)，启用 ENAT_M4A5=isolated 和 ENAT_M4A5_TAKEOVER=1。每批使用独立源端口和唯一标记，对比原生规则、响应和两代 Pod 收据。静态共享在 before、partial、promoted、held、renewed、single、empty 依次验证 5、5、4、4、4、4、5 条。Firewall 在 dual、offline、firewall、tcp、mismatch、restored、dnat、empty 依次验证 8、6、7、6、7、6、6、8 条。后端直测单列。以下时间均为 UTC。

## 第一轮 · 共享与严格换号

覆盖 E01、E02 的静态部分、E03、E06、E08 和 E10。10.92.0.40 TCP 56301，NodePort 31474，实验额度 3/2。TestM4A4 通过，用时 268.34 秒。初始验空时一次串口输出不符合解析要求，重新核对两处调用点并取得原生验空后才放行。

- 版本 9 有两项开放、一项等待、一项拒绝。缩减后等待项保留逻辑版本，版本 15 的 .2:56301 和 .2:56302 同时开放，仍用第一代 Claim。
- 失联时将隔离 OVN 的 TCP4 监听临时指向无后端的 32232。正式 LB 自行恢复原监听，原 Claim 为 Invalidated / ProtectionInterrupted，回退未触发。核实直达与原入口后才恢复管理。
- 加强的换号见证在版本 18 确认两条旧声明均已撤净，版本 24 两条均以第二代保护开放。版本 27 缩减到单项，版本 30 先撤净再释放，第三代 Released。网关撤权后版本 31 再次验空。31 条 WAN 新流中 9 条实收、22 条阻断。dual-a 另有 2 条直测，dual-b 无收据。

## 第二轮 · 双栈与 Firewall 切换

覆盖 E01、E02、E05、E08 和 E10。IPv6 VIP 为 3ffe:6e61:7403::40，双栈双协议 NodePort 32597。TestM4A6Firewall 通过，用时 207.96 秒。

版本 14 双栈 DNAT 四项开放。管理失联、更换 Manager 后仍保持。版本 17 核清 IPv6 撤销并取得两份 Released，版本 23 改为直连。版本 26 仅撤直连 UDP，8443 到 56301 申请明确报 FirewallPortMismatch。版本 29 恢复 UDP，版本 38 回到双栈 DNAT。IPv4 两项版本未变。版本 41 撤净，撤权后版本 42 验空。54 条 WAN 新流中 26 条实收、28 条阻断。dual-a 另有 6 条直测，其中首批 UDP 直测的单字节读取超时，改用整报文读回后四项均通过。dual-b 无收据。

## 第三轮 · Dynamic 与正式 LB

覆盖 E01、E04～E10。双栈 VIP 为 10.92.0.40 和 fd88:92::40，双协议 NodePort 30587。在隔离 WAN 上使用本地 PPPoE 集中器、IPCP、IPv6CP、DHCPv6。无运营商网络。实验上游在 first 前增加 initial 阶段，发放范围外 .4，不发全局 IPv6 地址。旧址保留 /32 和 /128 路由，验证下一跳后才计入阻断样本。

### 失联撤单

先在真实 Claim 创建成功、响应交给 Manager 之前暂停联测传输，撤下临时管理 CA，再放行响应。真实 LB 对未写入设备的 TCP4 返回 Reserved。临时注入与首轮相同的监听变更，确认原监听由 LB 恢复、原 Claim 为 Invalidated 后，管理仍失联时删除 NATMapping。收到第二代 Released，资源版本 1103。创建前、绑定后、Release PUT 之前与清理后均为设备版本 2，无声明和入口。实机使用整份申请撤销。Service 不可读、仅删除端口与未决风险的细分条件由[本地回归](m4a6.md)覆盖。

### 插件断联自主跟随

1. 空地址阶段，四个映射从版本 3 到 6，均有第一代 Reserved。停止 Manager 后持续到多地址缩减结束，期间无 Controller 声明重发。
2. A 为 .2 与 3ffe:6e61:7404::2。15:05:18 两族地址就绪，稳定期间四项阻断。15:07:01～03 自主开放，设备版本 21。按 TCP4、UDP4、TCP6、UDP6 排列，端点版本为 16、10、19、13。
3. 同址重拨时 IPv4 两个版本和成功时间均未变，IPv6 先撤净，15:07:45～46 恢复到 28、25，未重等 60 秒。版本 30，四条新流实收。
4. B 为 .3 和 ::3。切换期间上游链路准备检查首次失败，重读后核对 IPCP、IPv6CP，补齐路由和 DHCPv6 再测。旧 IPv6 曾短暂进入 tentative。15:08:24 仅有 B，版本 34，旧址和新址合计八条新流全部阻断。15:10:00～03 四项自主恢复，版本 47，端点为 42、36、45、39，旧址四项均阻断。
5. 手工在 pppoe0 加入 ::2/128 并提示设备巡检。原 B 仍通，新增入口稳定前阻断。再提示巡检后版本 55，两个新增端点 53、50，六项均通。移除别名并提示后版本 57，原四项端点版本和成功时间未变。重启 Manager、更换写入者并恢复管理，仍为版本 57，四份 Claim 均为第一代。手工别名用于验证多地址增减，未模拟多个 IA_NA。

### 换号、撤权与争用

- 仅 IPv4 TCP 再次发生实际监听失效，其他三项仍为第一代 Reserved。独立核实四项新流后恢复管理。旧 IPv4 TCP 在版本 60 撤净，第二代 Reserve 后才出现新逻辑版本 61、端点 62。设备版本 64 时其他三项未重建。
- 管理失联时撤销 UDP 策略并重启 Manager。四项仍可达。恢复后版本 67 核清两项 UDP，取得两份 Released。原 TCP4、TCP6 均保持可达。
- E09 先删除 NATMapping，管理尚未恢复，两个 TCP 仍通。此时正常删除旧 Service dual。两族 OVN 保留空对象，无监听和后端。新 Service dual-b 请求相同双栈 VIP，报告 VIPConflict，未获地址。两个原 Claim 仍为 Reserved。六条负向新流均阻断。
- 管理恢复后，独立见证两个 TCP 入口均在版本 70 撤净。两份 Released 均早于新 Service 首次发布地址。Controller 夹具监听 Claim，集群侧另行监听 Claim 和 Service。下表仅记录本次单集群独立 watch 的观察顺序与资源版本，不假设跨资源类型具有通用的可比较版本。

| 族 | 原 Claim Released | 新 Service 首次发布 |
| --- | --- | --- |
| IPv4 | 第三代，RV 2484 | RV 2515 |
| IPv6 | 第二代，RV 2495 | RV 2530 |

新 Service 的双栈双协议监听指向 NodePort 31104。独立直测四条均返回 b:，与 dual-b 收据匹配。保留两个后端，旧 A、B 两组外部地址和直达 VIP 的双协议共 12 条新流均阻断。两 Pod 重启计数从本轮基线到结束均为 1。TestM4A6 通过，用时 858.63 秒。设备撤权后版本 71，双父级调用点仍在，专用规则为空。

## 统计和诊断

| 轮次 | 实收 | 阻断 | 合计 |
| --- | ---: | ---: | ---: |
| 6d 固定后端 | 69 | 49 | 118 |
| 6e 静态共享 | 9 | 22 | 31 |
| 6e Firewall | 26 | 28 | 54 |
| 6e Dynamic | 46 | 66 | 112 |
| 合计 | 150 | 165 | 315 |

315 条均使用独立源端口和不同标记。Dynamic 的 dual-a 收据为 52 条，含 6 条直测。dual-b 的 4 条均为直测。未将直测、提前中止的 D07 探测或存量连接计入 315 条。

| 阶段 | GatewayUnknown HTTP 503 | GatewayHealthUnknown | 独立读 503 重试 |
| --- | ---: | ---: | ---: |
| 静态共享 | 8 | 6 | 0 |
| Firewall | 7 | 9 | 1 |
| Dynamic | 6 | 6 | 1 |

正式程序日志中按类别去重的 503 告警有 18 条来自 capabilities，interfaces、status、check 各 1 条，均为 EvidenceIncomplete。未记录 ProtectionUnknown 或 Degraded 4/4。独立客户端的两次 503 均记录退避 1 秒。末轮 15:15:29 出现 GatewayHealthUnknown，Ready=True 的转换时间为 15:15:30。各检查点最终收敛，未逐次测量告警持续时间，也不能从同一错误码断定各次均由锁竞争引起。

[原生包摘要与设备边界](../../opnsense-external-nat/docs/m4a6-lb.md)。本次结论限单网关、单节点、上述组合和独立新流。没有测试存量连接强制中断、真实运营商或生产资格。联测结束时尚未启动整体验收。后续结论见 [M4A 整体验收](m4a-acceptance.md)。

## 清理

末轮 NATMapping 和 Claim 均已清空，设备账户、权限与额度已撤销。删除业务 Service 后复核 OVN 为空。已销毁临时盘、临时项目、节点与快照、临时网络和转发、测试凭据、项目受限信任、观察程序和上游进程。复查只余 default、lab 两个项目及 lab/k3s 单实例。常驻节点 Ready，LB 1/1，lab-hold 为 10.90.0.40 Reserved Confirmed Protected，原回显 lab-A，历史两目录保留。
