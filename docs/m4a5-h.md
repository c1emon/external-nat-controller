# M4A.5h · 正式 LB 与 Dynamic 联测

2026-12-28 UTC · [阶段约定](m4a5.md) · [固定后端](m4a5-r5.md) · [联测程序](../internal/controller/m4a5_test.go) · [WAN 观察器](../experiments/m4a5/README.md)

**H01～H10 在本轮隔离环境通过。** [网关构建](../../opnsense-external-nat/docs/m4a5-h.md)与实际设备资格单独记录。M4A.6 尚未开始。

## 环境

使用 lab-host 内新建的 m4a2 项目、M6UP、m6net、m6k3s 和 OPNsense 26.7 CE Nano amd64 KVM 来宾。保留常驻 lab。K3s v1.37.4+k3s1，正式 incus-lb-controller v0.4.0，镜像摘要 `sha256:65947cb1d77a387eee65f8c744ab7af19e012a47c8fb3be152fbce544a3bc05e`。真实 Claim、准入、独立 Manager 身份、正式控制器协调逻辑。Controller 在临时节点内由联测程序启动，独立 TLS 客户端验证设备。实测 linux/amd64 测试程序 SHA-256 为 `55f97de779a6b2ecd33b9e1ee66466fdd3f81dccd548591e8fc682dfd140bb7b`。首次复制未完成，摘要不符的副本未运行。完整文件经校验后放在 /srv/m4a2-nat 执行。

lb-test/dual 使用双栈 VIP 10.92.0.40 和 fd88:92::40，端口 56301，TCP 和 UDP 各自映射到 NodePort 30573。隔离 WAN 从 10.40.0.1 和 3ffe:6e61:7404::1 发新流。管理经 10.93.0.30:19443 进入 vtnet0，临时节点的管理回程单独走 192.168.1.2。业务经 vtnet2 和 en6gw 转到 OVN，源地址按族转换。无公网、生产凭据或真实运营商。A 为 10.40.0.2、3ffe:6e61:7404::2，B 为 .3、::3。

## 设备自主阶段

表中版本按 TCP4、UDP4、TCP6、UDP6 排列。等待检查点后 Manager 停止，直到 H07 才重启。H05 先于 H04，便于在 A 上验证同址重拨。

| 阶段 | 观察 |
| --- | --- |
| H01 基础 | 新节点 Ready。两个 VIP 各有双协议监听，直达后端前缀为 a:。校验专用 CA、叶证书、网关身份及权限。revision 2 无声明和风险，初始探测曾短暂 GatewayUnknown，后确认通过 |
| H02 空入口 | IPCP 发放范围外的 .4，不发 IPv6 全局地址。四条声明版本 3/6/5/4，baseRevision 2/3/3/3。设备 WaitingForAddress，Controller Pending，零入口，四份 Claim 均为第一代 Reserved。管理断开后状态 ConnectionInvalid，声明和保护保留。上游等待夹具首次缺少旧址路由，补齐并核实后才发流 |
| H03 断联首次开放 | A 稳定期内验空。13:42:01～03 分钟巡检后四个端点 10/19/16/13 实收，revision 21。两族稳定记录间隔分别为 85178、82293 ms。未重发声明 |
| H05 同址恢复 | 13:42:19 停拨，IPv4 原端点及成功时间保留。IPv6 先撤净，13:42:39～40 独立恢复为 28/25，revision 30。两处父级和四项新流正常 |
| H04 换址 | 原地址继续路由入新 PPP 链路。13:43:09 只读查询撞锁，未按空处理。13:43:15 独立验空，revision 39。旧址和稳定期内的新址均阻断。13:44 巡检两族尚不足 60 秒，13:45:00～03 自主开放 B，版本 41/50/47/44，revision 52。所有逻辑版本与保护不变 |
| H06 IPv6 多址 | 13:45:14 手工给 pppoe0 添加 ::2/128，主动提示设备巡检。新增项等待时 ::3 可用。稳定记录从 429235 到 497464 ms，再次主动提示后 TCP6/UDP6 为 58/55。revision 60 六入口全通，四份 Claim 仍为第一代 Reserved。删除 ::2 并提示巡检后 revision 62，仅 ::2 阻断，其他端点及成功时间未变 |

## 重连、撤权和交接

- **H07** 恢复临时管理 CA 前先更换 Manager 写入者。重连后独立核对四份 Claim 的 UID 与请求、映射日志、实际入口、设备版本及成功时间。仍为 revision 62，端点 41/50/47/44。未要求插件重建。
- **H08** 再次撤下管理 CA。暂停 WAN 探测，按[4i 的受控方法](m4a4-lab.md#失效与换号)只将 IPv4 TCP 指向无后端的临时 NodePort 32232。正式 LB 自行恢复 30573，原端口直达成功后才恢复发流。第一代 IPv4 TCP 为 Invalidated / ProtectionInterrupted，三项仍为 Reserved。管理离线时旧声明仍在，清理责任保留。恢复后，换号见证器在 revision 65 确认该项已撤净，另三项仍在。原 Claim UID 的第二代 Reserved 后，TCP4 以逻辑版本 66、端点 67 开放，revision 69，其他三项不变。
- **H09** 再撤下 CA，把网关策略改成仅限 TCP，重启 Manager。失联期间四份保护均保留，设备仍按原授权转发。恢复后 revision 72 核清两个 UDP 撤销，两份第二代 Released 回执均已收到。余下 TCP4、TCP6 保持端点 67、47，两条 UDP 均阻断。原申请仍含 UDP，汇总 PartialSuccess，剩余两项已确认。
- **H10** 删除 NATMapping。revision 75 核实最后两条 TCP 撤净，收到 IPv4 第三代和 IPv6 第二代 Released。声明、风险、映射日志、NATMapping 和 Claim 清空。正常删除原 Service，确认 OVN 无监听，再由新 Service dual-b 接管原双栈 VIP，TCP/UDP 均改用 NodePort 31705。直测四项均回 B:，新 Pod 各实收一个独立标记。两个 Pod 同时保留，WAN 经原地址和直达 VIP 的十二条新流全部阻断。

## 新流计数

每项使用新源端口，独立从 pppoe0 到包记录核到 82 个源端口。按观察器比对批前后 PF 规则和真实 Pod 标记。首批使用临时包装器读取 dual-a，之后由仓内 pf-console 读取。接管后同时读取两代 Pod。TCP 建连失败不发送标记，故不靠后端无收据单独判阻断。

| 阶段 | 源端口 | 应通实收 | 应阻无收据 |
| --- | --- | ---: | ---: |
| H02 | 47000～03 | 0 | 4 |
| H03 | 47010～13、47020～23 | 4 | 4 |
| H05 | 47030～33 | 4 | 0 |
| H04 | 47040～47、47050～53 | 4 | 8 |
| H06 | 47060～67、47070～79 | 10 | 8 |
| H07 | 47080～83 | 4 | 0 |
| H08 | 47090～93、47100～03 | 8 | 0 |
| H09 | 47110～13、47120～23 | 6 | 2 |
| H10 | 47130～33、47140～51 | 0 | 16 |
| 合计 | 82 | 40 | 42 |

dual-a 的 41 个唯一标记含一次 H08 后端直测，dual-b 的 4 个均为直测。两 Pod 无重启。直测未计入 WAN。未测存量连接强制中断。

## 证据边界与收尾

TestM4A5 用时 735.66 秒，返回 PASS。网关探测曾出现 GatewayUnknown、GatewayHealthUnknown 和独立读取 503。13:48:59 换号后一次汇总为 Degraded、confirmed 4/4。按[汇总实现](../internal/controller/mapping_summary.go)，已确认数量可包含此前已确认但当前证据未知的端点。随后进入计划内失联，未单独测定本次波动根因、持续时间或恢复到 Ready 的时间。四个端点另由独立设备读回和新流确认。

实机版本的见证器拒绝未核实的换号，成功提交前核对撤净。未看到拒绝日志，但无法据此排除被拒后重试。事后加强测试断言，任何被见证器拒绝的 PUT 都会记录为测试失败。此变更未重跑 H08。五项保护与容量回归在本机原生竞态测试和禁网 Linux amd64 原生环境均通过。本机跨架构容器在 DynamicEvidenceCapacity 中出现 Go 运行时崩溃，原因未定位。未改产品代码。

清除网关账户、授权和额度，revision 76，双锚验空。销毁一次性网关、WAN、转发、临时集群、上联、凭据和信任。常驻 K3s Ready、LB 1/1、lab-hold 10.90.0.40 Reserved Confirmed Protected，原回显 lab-A。5h 的结论限本轮单网关隔离环境，默认资格仍关闭。
