# 多厂商网关适配研究

2026-12-24 · [当前需求基线](requirements.md) · [OPNsense API 实验](opnsense-api-validation.md) · [PCP 实验](pcp-opnsense-validation.md)

> 本文保留研究当时的结论和建议。现行行为与验收范围见[原生 API 基线](requirements.md)和[网关适配与入口状态](gateway-adapter-design.md)。

本轮已选择 **A，持久化规则加持续调谐** 作为原生 API 路线的设计前提。下文是研究建议，未修订 `requirements-v1`、CRD 或验收场景。只有 OPNsense 26.7 做过隔离 VM 流量实验，其余依据官方文档或源码，均未认定为已支持。

**建议围绕一条公网入口抽象。** 控制器决定哪个入口应该存在，厂商适配器负责观察和变更网关，逐项报告结果。第一步只做进程内的 OPNsense 适配器。第二家优先用 VyOS 验证边界，暂不设计通用防火墙模型、插件协议或跨厂商事务。

## 同一条申请在不同设备上的含义

例如申请 TCP `203.0.113.10:8443 → 192.0.2.10:443`。只开放这个入口，保留管理员拒绝策略，不额外开放直连目标。各厂商实现此意图所需的配置和提交步骤差异很大。

| 网关 | 如何表达和定位规则 | 影响适配的行为 |
| --- | --- | --- |
| OPNsense 26.7 | [防火墙 API](https://docs.opnsense.org/development/api/core/firewall.html) 分别管理 DNAT 和过滤 UUID。实验首选转换打标签、过滤匹配标签 | [隔离实测](opnsense-api-validation.md)中先保存再 Apply，其他账户重载或重启也能激活已保存的配置。自动关联曾同时开放 IPv6 直连。仅 DNAT 权限也能修改其他账户的 DNAT |
| VyOS rolling | [NAT44](https://docs.vyos.io/en/rolling/configuration/nat/nat44.html) 按编号顺序匹配，可转换端口。另有 [IPv4 转发过滤](https://docs.vyos.io/en/rolling/configuration/firewall/ipv4.html)。宜预留编号范围并核对实际内容 | [HTTP API](https://docs.vyos.io/en/rolling/automation/vyos-api.html) 的 `/configure` 每次提交到运行配置，同一规则的必需字段要一起提交。跨组件可部分成功，需另用 `/config-file` 保存启动配置。[API 密钥](https://docs.vyos.io/en/rolling/configuration/service/https.html) 具有完整 API 权限 |
| MikroTik RouterOS | [REST API](https://manual.mikrotik.com/docs/developer-guides/rest-api/) 使用菜单路径和 `.id` 操作记录。[官方示例](https://manual.mikrotik.com/docs/containers/)包含 IPv4 和 IPv6 的端口转发 | 一次 PUT 新建一条记录。重新读取时核对规则内容，不能假定记录 ID 在导入或重建后始终不变。多个请求之间的中间状态、过滤顺序和重启行为需验证 |
| OpenWrt firewall4 | [rpcd 的 UCI 接口](https://lxr.openwrt.org/source/rpcd/uci.c)支持读写配置节、调整顺序、提交、应用和确认。[redirect 模板](https://lxr.openwrt.org/source/firewall4/root/usr/share/firewall4/templates/redirect.uc)生成转换规则 | [规则集模板](https://lxr.openwrt.org/source/firewall4/root/usr/share/firewall4/templates/ruleset.uc)包含按 DNAT 连接状态放行转发的逻辑。要核对生成效果和已有区域策略，不能固定要求每条 DNAT 再建一条放行。远程访问及权限取决于设备部署 |
| Palo Alto PAN-OS | [REST 资源](https://docs.paloaltonetworks.com/ngfw/api/get-started-with-the-pan-os-rest-api/access-the-rest-api)区分 NAT 与安全策略。[安全策略](https://docs.paloaltonetworks.com/ngfw/networking/nat/nat-policy-rules)匹配转换前地址及转换后安全区 | [候选与运行配置](https://docs.paloaltonetworks.com/ngfw/api/pan-os-xml-api-request-types-and-actions/configuration-api)可分别读取。[提交](https://docs.paloaltonetworks.com/ngfw/api/pan-os-xml-api-request-types-and-actions/commit)可能只返回任务编号，须查询任务结果。适配器应能在下次调谐继续核对 |

**双栈要按具体操作判断。** 分别核对 IPv4 DNAT、IPv6 指定端口 DNAT、IPv6 直连放行及 TCP/UDP。VyOS 的 [NAT66 文档](https://docs.vyos.io/en/rolling/configuration/nat/nat66.html)描述前缀转换，不能据此确认支持 IPv6 8443 转 443。[RouterOS IPv6 NAT](https://manual.mikrotik.com/docs/cli-reference/ipv6/firewall/nat/)列出 `dst-nat` 和 `to-ports`，仍需验证目标版本的实际行为。能力不足或未确认时只拒绝受影响项，绝不自动改为直连放行。

## 控制器和适配器各管什么

| 控制器统一处理 | 厂商适配器处理 |
| --- | --- |
| 读 Service、校验 UID、按策略选择 VIP，展开端口和协议，核对授权及端点保留 | 连接认证、证书校验、接口或安全区、规则范围、配置字段和顺序 |
| 按实际网关、公网地址、协议、端口仲裁冲突，保留在途占用。核对显式或自动获取的实际地址 | 查询受管规则和可见的其他占用，报告通配匹配、管理范围外冲突及查询盲区。解析 WAN 地址或说明无法确定 |
| 保存每条入口的归属、预期内容、未决操作和设备引用，决定新增、更新或撤销 | 将一条入口转换为所需的原生对象，核对引用与内容，选择写入、启用、重载、保存和回读的顺序 |
| 控制重试、逐项报错、发布期限、Finalizer、端点释放与人工确认 | 返回已观察到的事实、未完成步骤及原因，不直接修改 Kubernetes 资源或 DNS |

**网关配置只在管理员侧暴露厂商差异。** 应用仍引用一个 `NATGateway`，无需知道 WAN 接口名、规则编号或提交方式。接入地址、凭据引用和信任配置可共用，厂商特有参数按类型校验。管理地址不能代替公网地址。同一实际映射表仍只注册一次，统一协调写入。

## 最小接口草案

借鉴 ExternalDNS 的 [Provider](https://github.com/kubernetes-sigs/external-dns/blob/master/provider/provider.go) 和 [变更计划](https://github.com/kubernetes-sigs/external-dns/blob/master/plan/plan.go) 分工。网关操作需要额外保留逐项结果和未决信息。这里只定义内部职责，不规定 Go 类型或 CRD 字段。

| 操作 | 输入 | 返回 |
| --- | --- | --- |
| `Observe` 核对 | 指定网关、待核对入口、已有设备引用和未决操作 | 支持的模式、实际地址、匹配对象与占用、读取范围、运行与持久化证据，必要时给出未完成任务的进度 |
| `Apply` 执行差异 | 同一网关的一组变更，每项带稳定入口 ID、操作 ID、旧引用与预期内容、新目标或删除意图 | 每项已完成、待确认或失败，附设备引用、已知副作用和原因。共享提交结果不明时，标出所有受影响项 |

这里的 `Apply` 指执行计划，内部可以是多个请求或一个异步任务。两种操作都可返回网关级故障。无变化时只核对。接管或超时后先 `Observe`，核清再写，不能盲目重发创建请求。操作 ID 用于本地关联，不假定设备支持请求去重。

例如 TCP 和 UDP 共用公网 8443，TCP 已保存，UDP 校验失败，随后共享的重载超时。若能确认 UDP 从未写入，则 UDP 报校验错误，TCP 待核实。若 UDP 的配套过滤规则已经写入，还要记录并清理该副作用。不能整批重放，也不能用一次全局回滚覆盖其他人的变更。

以示例入口为例，控制器记录稳定入口 ID、申请 UID、Service UID、网关 UID、模式、协议、外部地址端口及目标端点。OPNsense 适配器返回 DNAT 和过滤两个引用。换成 VyOS 时引用可包含配置路径与编号。设备引用只用于定位，描述、标签或编号都不能单独证明归属。若创建响应丢失，只能找回与原操作唯一对应且内容吻合的对象，否则暂停该项，不能接管同端口的管理员规则。

**避免把整个网关当成期望清单。** 未被本轮选中的规则可能属于其他申请或管理员。只有带明确删除意图且归属通过核对的对象才可删除。适配器看不全既有规则时，先由管理员划定可独占的范围。剩余歧义限于相关入口，无法界定共享提交影响时才扩大到该网关。

## 方案 A 下的判断依据

对一条规则分别判断**当前是否生效**和**重启后是否保留**。两者均允许未知。根据设备能给出的回执、运行配置和启动配置核对。运行配置符合预期也不代表端到端可达。

| 观察到的情况 | 控制器处理建议 |
| --- | --- |
| 期望存在，运行与持久化均已确认 | 本地结果落盘且授权、目标及保留仍有效后，才开始或延长发布。后续定期读回，无变化不重写 |
| 已保存，尚未确认运行 | 如 OPNsense 保存后 Apply 超时。不可发布新入口，也不可视为无副作用，继续保护目标并核对 |
| 查询失败或只能看到部分配置 | 未读到不等于不存在。暂停依赖该信息的写入，不延长发布。确认旧入口失效时立即取消其发布资格 |
| 已运行，尚未确认保存 | 如 VyOS 修改后保存失败。按可能已经对外开放处理，重读后补完保存或按最新授权清理，不重复创建 |
| 已删除运行规则，但旧启动配置仍可恢复 | 清理未完成。即使新流已失败也不能释放旧端点 |
| 控制器、集群或管理链路失联 | 持久规则可能无限期继续转发。发布方遵守原截止时间，端点继续保留。恢复后重新核对授权、Service UID、占用和未决操作 |
| 已知撤权、删除或换址 | 停止旧入口发布，主动撤销。排除未决写入及重启恢复旧规则的风险，再按共享引用和[端点保留协议](vip-reservation.md)交接。不能按离线时长推定清理成功 |

**接受的代价**是失联期间已撤权入口仍可能可达，集群永久丢失可能遗留规则，需管理员隔离并清理。发布过期只约束发布方。旧连接仍由网关管理，[旧 UDP 流可能抵达复用端点](opnsense-api-validation.md#端点复用的实测边界)。

## 后续验证优先级

1. **先补 OPNsense 纯 API 的确认依据。** 已有实验用串口查看 PF 并从模拟外网发流。还需确定运行时仅凭允许的 API，能否区分保存、有效、撤销和未知，尤其是超时、重启和跨账户 Apply。先自动复核，证据仍不足时保留未知，转人工核实。
2. **再用 VyOS 检验抽象。** 用同一条 IPv4 端口转换，验证创建、无变化调谐、运行后保存失败、删除后重启和管理员规则共存。优先看能否在不改控制器逻辑的前提下处理相反的生效顺序。其他厂商按实际接入需求推进。
3. **保留 PCP 作为独立参考。** [PCP 的内部端点冲突](pcp.md#映射身份与冲突)、Nonce、Epoch 和续租有协议依据。不能假设所有厂商都需要这些字段，也不能假设 PCP 能列举网关规则。持久化后端是否允许多个公网入口指向同一端点，留待单独评估，本轮不放宽基线。
