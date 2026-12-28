# M4A 双栈与动态地址整体验收

2026-12-28 · [正式判据](../ROADMAP.md#m4a双栈与动态地址) · [验收场景](acceptance.md) · [插件验收与资格矩阵](../../opnsense-external-nat/docs/m4a-acceptance.md)

**M4A 限定范围通过。** Controller C6 与 OPNsense P5、P6 在单网关隔离场景达到独立变更与撤销、断联跟随不超授权、旧入口未核清不释放的要求。结论只覆盖下列已验证组合和独立新流。默认设备资格保持关闭。M4B、M5 与生产准入各自保留。

本次复核 Controller `b2fe227`、插件 `898da52` 及验收修复 `d7609f9`。实机依据沿用各轮原包，最近一轮见 [6d～6e](m4a6-lab.md)。修复的计时条件由本地执行器直接验证，修后包未上机。下表中“通过”指完成该项列明的检查，“限定通过”只在所列证据范围成立。

## A · 范围与契约

| 任务 | 判定 | 可复核依据 |
| --- | --- | --- |
| A01 需求追溯 | 通过 | [需求](requirements.md)与路线图对应 C6 逻辑规划、P5 双栈与多入口、P6 自主跟随。沿用 [M3](m3.md) 的单网关保护条件。申请与授权、端点保护、恢复分别见 A02、C02～C04、C05 |
| A02 功能覆盖 | 限定通过 | [IPv4 UDP](m4a1.md)、[双栈 VIP 和 DNAT](m4a2-lab.md)、[IPv6 Firewall 双向切换](m4a3-lab.md)、[多地址、列表、范围和部分成功](m4a4-lab.md)、[Dynamic](m4a5-h.md)经分阶段验证，6d～6e 组合回归 |
| A03 设备资格 | 限定通过 | 双栈 Static 和 Dynamic DNAT、IPv6 Direct Firewall 分别支持 TCP 与 UDP 的实验组合。仅 IPv4 Static TCP 验证 Addresses、Ports、Combined，IPv6 Dynamic TCP、UDP 仅验证 Addresses。前两项不能推导 Combined，Firewall 不共享。6d 的 full 配置可公布十项，6e 正式 LB 分轮启用，未验证十项同时承载流量 |
| A04 跨仓协议 | 通过 | [Gateway API v1-d2](gateway-api.md) 和[样例](../contracts/gateway/v1/examples/README.md)以 Controller `b2fe227` 为准。TestWireExamples 覆盖 24 组 163 步，其中 140 步校验请求响应，23 个事件只计入步骤总数，插件直接读取同源样例。三份 CRD、DeepCopy 重生成一致。[Claim](claim-design.md) 使用正式 LB v0.4.0 的 Explicit 路径，保留原协议 |

## B · 实现与结构复审

| 任务 | 判定 | 职责与核查点 |
| --- | --- | --- |
| B01 Controller | 通过 | [规划层](../internal/mapping)做同族 VIP 选择、授权、冲突和上限判断。[调谐层](../internal/controller)登记写前意图，分项处理同批成功与不确定回复。TestApplyGroupPartialReply、TestDynamicRestoreRetainsPartialVersionFence 核查恢复边界 |
| B02 插件 | 修复后通过 | [插件复核](../../opnsense-external-nat/docs/m4a-acceptance.md)覆盖设备资格、选址、双额度、持锁、撤旧与回读。修正纯展示 Update 推进稳定计时的问题，见 D03 |
| B03 跨仓 | 通过 | [6a～6c](m4a6.md)复核逻辑版本、端点版本和 Claim 责任。Controller 不把接口快照写入 Dynamic 声明，插件不替平台选择 VIP。6e 管理恢复后版本仍为 57，四份 Claim 均保持第一代 |
| B04 职责与文件拆分 | 通过 | Controller 分开处理申请仲裁、提交、恢复、状态汇总与 Claim 续约和释放。插件分开处理逻辑准入、实际分配、地址历史、持久化与 PF。计时修正在批次分派处完成，保留统一采样实现。未发现需为验收再拆分的职责冲突 |

## C · 业务与失败边界

| 任务 | 判定 | 观察与判据 |
| --- | --- | --- |
| C01 新流正确性 | 限定通过 | 以独立源端口、标记、规则与后端收据核对。快速换址允许检测和撤销延迟，窗口内只能到仍获授权和保护的原目标。撤净后旧址不得再通，新目标不能收到旧入口流量。存量连接由防火墙管理 |
| C02 入口生命周期 | 限定通过 | [6d 设备 D01～D06](../../opnsense-external-nat/docs/m4a6-device.md)核对同号分协议、切换、两种提交顺序、共享及双额度。6e 静态共享 3/2 下两项开、一项等、一项拒。缩减后等待项保留逻辑版本并开放，仍用原 Claim。每份申请的逻辑上限另由本地规划测试覆盖 |
| C03 自主跟随 | 限定通过 | [5g](m4a5-lab.md)、[R5](m4a5-r5.md)、[5h](m4a5-h.md)与 6e 覆盖空集接纳、失联首次开放、改绑、同址恢复、换址和 IPv6 多址缩减。6e 管理停止时仍由插件执行，新增别名等待期间原四项继续开放 |
| C04 Claim 保护与交接 | 限定通过 | 6e 静态换号先在版本 18 核清旧声明，再于 24 确认第二代保护下开放。双栈争用时 OVN 留空占位，新 Service 收到 VIPConflict。版本 70 撤净后，独立 watch 逐族记录 Released 先于新地址发布。新后端直测四条成功，旧入口和直达 VIP 的十二条 WAN 新流均阻断 |
| C05 异常恢复 | 限定通过 | 6e 管理失联期间撤销 Controller 侧 UDP 策略，设备维持原有四项。重连后只撤净两项 UDP。未提交且已明确撤单的失效 Claim 可离线退出。读取失败、写入在途或残留不明均须继续保护。设备本地撤权、锁忙、重载和重启见 [6d 设备 D08～D09](../../opnsense-external-nat/docs/m4a6-device.md)，恢复要重读规则和持久状态 |

[选址与稳定](m4a5.md)按逻辑接口、配置设备、地址族和 IP 判断。会话变化本身不要求重等。新建可复用连续稳定满 60 秒的证据，开放前仍要复核。IPv4 按每条映射完整授权判唯一，歧义解除后重等。仅 A 换成仅 B 再回 A 也重等。IPv6 集合有重叠时逐址处理，持续存在的 B 保留，符合恢复条件的 A 可复核恢复，新 C 等待。连续性不明时重新计时。6e 使用隔离 PPPoE 上游和手工 IPv6 别名，未验证运营商网络或多 IA_NA。

## D · 回归与补测

### D01 最终本地回归 · 通过

- Go 离线执行 race 全量单测、vet、build，使用 Kubernetes 1.37.0 envtest 执行 integration,m4a2 竞态回归及跨仓 PHP 测试，191 个顶层测试通过，无跳过。全量回归启动后修改了插件，修复后独立重跑全部五组跨仓 PHP 测试通过。按 [6e 构建说明](../experiments/m4a6/README.md#准备) 的构建标签交叉编译 Linux amd64 联测程序，SHA-256 与 [6e 实际执行程序](m4a6-lab.md)一致，未执行联测入口。
- 用 Makefile 锁定的 controller-gen v0.23.0 在临时副本生成文件，逐文件比对一致。未锁定版本的本地编译工具曾写入 `(devel)` 注解，未将该结果写入仓库。
- 插件禁网 PHP 8.3、SQLite 及本地测试 80 次通过。PPPoE C 离线夹具严格编译、地址与未定义行为检查通过。Linux 交叉构建和离线夹具均不证明原生 PF 行为。

### D02 历史联测与失败闭环 · 限定通过

| 证据 | 结果与保留项 |
| --- | --- |
| [4h、4i](m4a4-lab.md) | 155 条新流，32 通、123 阻。历史 ProtectionUnknown、GatewayUnknown 波动自行恢复，未确认根因 |
| [5g 第二轮](m4a5-retest.md)及 [R5](m4a5-r5.md) | 第二轮失败记录保留。撤旧前两条旧 IPv4 新流到原固定后端按 C01 处理。父级调用点丢失经重载协调修复后定向复验。R5 跨规则变化的两条不计严格通过，采样间隙与原触发顺序仍不确定 |
| [5h](m4a5-h.md) | 正式 LB 十组、82 条 WAN 新流符合预期，独立于后续综合回归 |
| [6d、6e](m4a6-lab.md) | 20 组共 315 条，150 通、165 阻。固定后端 69/49，正式 LB 静态共享 9/22、Firewall 26/28、Dynamic 46/66。D07 提前探测超时另列，直测与存量连接不计入 |
| [6e 诊断](m4a6-lab.md#统计和诊断) | 去重后 21 条 503，另记录 21 条 GatewayHealthUnknown，独立读重试两次。检查点收敛，未记录 ProtectionUnknown 或 Degraded 4/4。历史确认可在本地故障用例中保留，不能据此扩张或宣称实时就绪 |

### D03 定向补测 · 通过

[纯 Update 反例](../../opnsense-external-nat/tests/local/dynamic-execution.php)在原实现提前开放。修复后只更新 owner 不启动计时、不安排后续重算，首次巡检后 59999 ms 仍等待，满 60000 ms 才开放。混合批次中的 Dynamic Create、Restore 与独立巡检仍可采样。该条件由本地可控时钟直接验证，无需追加实机测试。离线撤单实机覆盖整份申请，Service 不可读、仅删端口及未决风险的细分保护由本地测试覆盖。

## E · 遗留与结论

**E01 遗留分级通过。** 当前范围没有未解决的阻断项。

| 等级 | 事项与触发条件 | 承接 |
| --- | --- | --- |
| 跟踪 | 状态波动、父级调用异常再现时保留同轮探测、锁、重载、原生规则与收据。若出现误投、未撤净先释放或越权开放，立即重开验收 | Controller 与插件联合排查 |
| 待验证 | [D10](../../opnsense-external-nat/docs/m4a6-device.md)记录实验额度与写入成本，八项新建用时 8480 ms，不能当作时限。修后包及新增组合申请资格时需另验 | P8 容量与设备资格复核 |
| 范围外 | 跨网关交接、高可用与多管理方、OpenWrt、完整管理界面、部署发布和生产准入 | 保留原 M3 相关保护要求，按 M4B、C7、P7、P8、M5 各自判据推进 |

**E02 两仓记录通过。** 本页与[插件记录](../../opnsense-external-nat/docs/m4a-acceptance.md)共同界定验收基线。使用同版 CRD、格式 3 映射 Secret 和新建 SQLite v10，不承诺旧格式迁移。本结论不改变分支、默认资格或发布状态。
