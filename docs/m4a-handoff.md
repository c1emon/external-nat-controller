# M3 之后的 Controller 与 OPNsense 插件交接

2026-12-28 · [总路线图](../ROADMAP.md) · [M3 结果](m3.md) · [实验室手册](lab-host.md)

**当前进度**　[M4A.2a 至 2e](m4a2.md) 完成本地开发和跨仓回归。[M4A.2f 双栈隔离联测](m4a2-lab.md)已用 0.8.1 最终实验包与正式 LB v0.4.0 通过隔离回归，保留 0.8.0 的历史记录。[M4A.3a 至 3f](m4a3.md) 已完成 IPv6 Firewall 和模式切换本地回归。[3g 与 3h](m4a3-lab.md) 已用 0.9.0 候选盘、最终实验包和正式 LB v0.4.0 完成隔离联测。[M4A.4a 至 4g](m4a4.md)已完成两端本地开发与跨仓回归。[4h 固定设备与 4i 正式 LB 联测](m4a4-lab.md)已通过，范围限 IPv4 TCP 静态 DNAT 多入口及独立 UDP 恢复。[M4A.1d 单网关 IPv4 基线](m4a1.md)使用 0.7.0 最终实验包，各版本均按摘要区别同版候选。

[M4A.5a 至 5f](m4a5.md#5f-跨仓本地复验)已完成本地开发与跨仓回归。IPv4 按映射判唯一，新建可复用可信稳定时间，歧义恢复须重新计时。使用新建的 SQLite v10、格式 3 映射 Secret 及同版 NATGateway CRD。已补[网关诊断和 PPPoE 离线验证](m4a5.md#设备验证前的补充)，仅覆盖单链路、启用 tcpmssfix 且 IPCP 已接入的候选路径。插件默认设备资格仍关闭。[5g 设备验证](m4a5-lab.md)已执行 14 组。同址重拨按[新的恢复规则](m4a5.md#5g-初测后的同址恢复)完成本地回归。[第二轮复测](m4a5-retest.md)未通过。[5g-R1～R4](../../opnsense-external-nat/docs/m4a5-r1-r4.md) 已完成插件重载协调、确认恢复与跨仓本地回归，[R5 定向复测](m4a5-r5.md)已通过，5g 达到隔离固定后端阶段要求。[正常换址](external-addresses.md#匹配方式与换址)允许检测与撤销延迟，流量只能到仍获授权和保护的原目标。IPv6 残留地址单列。[5h 正式 LB](m4a5-h.md) H01～H10 已通过，82 条 WAN 新流均符合预期。[M4A.6a～6c](m4a6.md)已完成本地审查、修复和回归。保留历史波动的归因边界，[6d～6e 隔离综合联测](m4a6-lab.md)已通过，315 条新流符合预期。一次提前探测单列。一次性环境已清理。

[M4A 整体验收](m4a-acceptance.md)在单网关隔离范围限定通过。插件纯展示 Update 的计时修复仅做本地复验，默认资格仍关闭。跨平台、正式定额与发布保留原验收要求。

## 已完成的本地验证

- [同号样例](../contracts/gateway/v1/examples/static-tcp-udp.json)沿用 v1-d2。单个外部地址和一个 VIP 共用 56301，拆成两个 mappingID、两份协作 Claim、两个实际入口。设备只需各协议的单入口能力，两项额度均需至少为 2。
- Controller 的 [TestStaticPairRecovery](../internal/controller/udp_loop_test.go) 用 envtest 1.37.0、真实 Claim 准入与 RBAC、模拟 LB 和 HTTPS 网关验证 Local Service 的同号双协议。UDP 删除丢回包后离线重启，重读同一份格式 1 的 Secret，核清后释放原 UDP Claim。重建 UDP 再撤 TCP，留下的协议保持 Claim、映射及实际版本和提交时间。最后撤净。上述格式号仅对应当时的测试版本。
- 复测按 [M3.1 的本地准备](m3.md#m31-隔离控制面)设置 KUBEBUILDER_ASSETS，运行 `go test -race -count=1 -tags=integration ./internal/controller -run '^TestStaticPairRecovery$'`。本轮使用相邻 LB 仓库 `ac1a564` 的 config/claims 和 config/examples，核对与 `9094364` 相同。
- 插件 0.7.0 候选用临时 SQLite 和模拟 PF 做[本地回归](../../opnsense-external-nat/tests/README.md)。候选保持 Unsupported，不能用于 Controller 联写。隔离来宾核实真实 PF 文本、实际新流和构建资格后，另用[最终实验包](../../opnsense-external-nat/docs/m4a1-device.md)联验。原 M2、M3 测试仍用于 TCP 对照。

## M3 历史基线

| 仓库 | 交接时的工作基线 | 已有证据 |
| --- | --- | --- |
| external-nat-controller | `feat/vip-reservation-claims`，M3 提交 `dd0c000`、`8026437`、`97a2875` | C1–C5 本地验证。M3.1 共用 Claim 准入与权限，M3.2 覆盖单网关失联重启，M3.3 两轮同址交接。仍使用实验入口，未交付正式部署包 |
| opnsense-external-nat | `test/m3-device-preflight`，联测基线 `6f18a42`，记录 `4294f4b` | P4.6，OPNsense 26.7 Nano amd64、0.6.7 最终实验包。已验证能力限单入口 IPv4 TCP 静态 DNAT |
| incus-lb-controller | 后续使用正式版 `v0.4.0`，提交 `9094364` | 已完成 sea 的四组直接 VIP 迁移。真实 M3 使用 `38d0f24` 和修正后的准入清单。正式版单独通过双栈 TCP/UDP 回显 |

交接时 NAT 的三项 M3 提交尚未推至跟踪分支，插件测试分支未设上游。先在各仓库用 `git status -sb`、`git branch -vv` 和 `git log --oneline main..HEAD` 复核。两仓的 main 都不能单独代表这次联测。插件包身份见[设备基线](lab-host.md#复建临时网关)。相邻仓库缺失时先取得对应版本，勿用最新默认分支替代。

M3 通过的范围是单网关 IPv4 TCP。管理失联时原 Claim 保持保护，Service 退出后 LB 关闭转发，后继申请等待。恢复后先确认设备规则撤净，再按原 Claim UID 核对当前请求和代次的 Released，最后由 B 取得 VIP。两轮均未发现 A 的流量到达 B。第二轮原后端收到一条迟到数据，PF 规则删除后仍可能保留连接状态。**存量连接交给防火墙处理**，本阶段不增加强制断流或固定等待时长。新流误投、原责任未清即释放仍须判失败。真实多副本切主、跨网关交接仍沿用 [M3 余项](../ROADMAP.md#m3让中断和恢复可验证)。

## M4A.1 实施范围与联测条件

1. 对照 [Gateway API v1-d2](gateway-api.md)、[共享样例](../contracts/gateway/v1/examples/README.md)和[资源契约](api.md)。先确定同址同号 TCP 与 UDP 的声明、冲突和撤销样例。对只公布 TCP 的设备，UDP 要明确拒绝且无写入，TCP 保持可用。
2. Controller C6 从 [能力探测](../internal/controller/gateway_probe.go)、[Claim 身份核验](../internal/controller/claim_identity.go)、[写前日志](../internal/controller/journal.go)向业务选择、Service 端口解析和恢复路径核对。按协议区分端点、占用和释放责任。保留原 IPv4 TCP 日志可恢复性。只改准入或能力字段会遗漏重启后的处理。
3. 插件 P5 从相邻仓库 `net/external-nat/src/opnsense/mvc/app/library/Clemon/ExternalNat/` 的 `StaticProfile.php`、`StaticAllocation.php`、`PfObservation.php` 检查到 PF 生成、回读和清理。语法允许 UDP 不代表设备会转发。先让模拟客户端证明两种协议可分别识别，再按实际实现公布能力。
4. 先跑两端本地测试，复用[准入与故障回归](m3.md#m31-隔离控制面)。隔离联测分两步：先让 WAN 客户端通过真实 PF 访问固定后端，再接真实 LB 和 Claim。原 [TestM2](../internal/controller/m2_test.go) 只覆盖 TCP，需补 UDP 发送、实收和对应协议的 PF 观察，不能直接把 TCP 结果沿用到 UDP。

**首轮判据**：在实验地址上用同一个 56301 端口同时开放 TCP、UDP。每次使用不同标记，记录外侧请求、实际后端和回包。先撤 UDP，验证新 UDP 不再到达、TCP 继续可用、剩余保护未释放。恢复后反向撤 TCP。最后撤净，复核网关映射、实际入口、PF、风险和 Claim。UDP 超时须结合后端日志与规则回读。保留一例管理失联或丢响应后的恢复，核对不会误撤另一协议。

## M4A 分步记录

下表是实施顺序，正式范围以[联合验收判据](../ROADMAP.md#m4a双栈与动态地址)为准。各步分别记下版本、通过组合和未覆盖项。

| 步骤 | Controller | OPNsense 插件 | 最小联合验证 |
| --- | --- | --- | --- |
| M4A.1 | C6 IPv4 UDP | P5 UDP 执行和观察 | 上述同号分协议收发与独立撤销 |
| M4A.2 | 按族选取 Service VIP 和保护端点 | P5 IPv6 TCP、UDP 同族 DNAT | 双栈四组合，撤掉一族不影响另一族 |
| M4A.3 | 按 IPv6 目标网段选取模式 | P5 IPv6 Firewall 直连 | 两种模式双向切换，先核清旧入口再开放，未授权目标拒绝 |
| M4A.4 | 展开端口列表、范围和多地址，限制每份申请逻辑数量 | P5 逐项冲突、双额度与部分成功 | 分别验证 Addresses、Ports、Combined，不能推导混合能力。保留合法共享入口，记录实验额度下的等待与批量成本 |
| M4A.5 | 提交 Dynamic 声明，不附地址快照 | P6 发现、筛选、稳定期、事件及巡检 | [无地址接纳与跟随](../contracts/gateway/v1/examples/dynamic-follow.json)、离线首次开放、换址、改绑、同址重现和删除竞态 |
| M4A.6 | 回归 C3–C5 的写入、恢复与保护 | 回归冲突、设备恢复和清理 | [综合联测](m4a6-lab.md)与[整体验收](m4a-acceptance.md)限定通过 |

## 首个业务候选

sea 的 mbox qBittorrent 使用双栈 Local Service，TCP 和 UDP 共用 56301。现网仍由 OPNsense 既有规则负责。实验可复用端口和流量形态，地址、设备与凭据必须独立。生产 PF、Caddy 和现有 VIP 均不作为实验对象。动态 WAN、权限、交接和回退具备证据后再单独评估接管。

本轮暂缓 M4B OpenWrt、P7 界面、P8 正式性能定额和 C7 交付。M4A 已按实验额度验证等待和递补，默认额度仍由 P8 确定。M5 仍要求汇合 M3、M4A、M4B。LB 侧仅在复现具体契约缺口时回到上游处理。
