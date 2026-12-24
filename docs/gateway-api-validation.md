# 三种网关原生 API 隔离验证

2026-12-24 · [复现步骤](../experiments/gateway-api/README.md) · [适配研究](gateway-adapter-research.md) · [当前需求基线](requirements.md)

> 本文保留研究当时的结论和建议。现行行为与验收范围见[原生 API 基线](requirements.md)和[网关适配与入口状态](gateway-adapter-design.md)。

**三种指定版本均能通过原生 API 实现双栈端口转发、IPv6 直接放行及显式撤销。** 方案 A 可继续推进。只有 OpenWrt 在本轮受限远程接口测试中同时读到了配置与实际转换规则。OPNsense 的过滤统计不能确认某一条 DNAT 的具体生效内容，VyOS 的运行配置不能证明启动配置已经更新。三者都接受了相同公网入口的重复申请，需由控制器处理冲突。

| 验证项 | OPNsense 26.7 | OpenWrt 25.12.7 | VyOS rolling 2026.12.24 |
| --- | --- | --- | --- |
| IPv4 和 IPv6，TCP 与 UDP，8443 转 443 | 通过 | 通过 | 通过 |
| DNAT 期间禁止 IPv6 直连 443 | 通过 | 通过 | 通过 |
| 切到仅允许 IPv6 直连 443 | [前轮通过](opnsense-api-validation.md) | 通过 | 通过 |
| 指定来源不可达 | [前轮通过](opnsense-api-validation.md) | 通过 | 通过 |
| 另一条 TCP 规则接管相同入口 | [前轮复现](opnsense-api-validation.md) | 复现 | 复现 |
| 重启后还原已保存映射 | [前轮通过](opnsense-api-validation.md) | 通过 | 通过 |
| 确认清理 | API 删除、Apply 后新流失败 | 独立会话、运行规则和新流均核对 | 删除并保存，冷启动后路径不存在且新流失败 |

## 实验范围

- 一台临时 Incus Debian 13 VM，3 vCPU、5 GiB 内存、32 GiB 磁盘。通过 QEMU/KVM 依次启动三个独立来宾。镜像核对 SHA-256。安装工具后移除外部网卡，初始网络命名空间仅剩回环。模拟 WAN、管理、内网路由和 VIP 均在 VM 内，未连接真实网关，未使用真实凭据。切换来宾时检测到前一台通过 IPv6 RA 留下的内部管理桥默认路由，移除并关闭该桥的 RA 接收后重查通过。
- 管理网 192.0.2.2 到 192.0.2.1，校验证书。模拟 WAN 入口 203.0.113.1 和 2001:db8:2::1。允许来源分别为 .2 和 ::2，拒绝来源为 .3 和 ::3。经路由访问非直连 VIP。回显 A、B、D 分别为 198.51.100.10、198.51.100.11、2001:db8:4::10 的 443。以上均是文档地址。
- 每次使用新建 TCP 或 UDP 套接字，只有收到预期后端标识才算通过。失败包括超时和拒绝，不能据此判断具体拦截位置。本轮没有清空连接状态或重复测试端点复用。[既有 UDP 流风险](opnsense-api-validation.md#端点复用的实测边界)仍需网关和地址分配方处理。

## OPNsense 26.7 Nano

补充[前轮实验](opnsense-api-validation.md)。以下 DNAT 实验的串口只用于初始化、设置实验路由和关机。对规则状态的判断仅使用 HTTPS API，再用外部流量独立对照。给实验用组合账户增加 `page-firewall-rules` 和 `page-diagnostics-system-pftop`。每个入口使用一个 DNAT 和一个按独立标签放行的过滤对象。

| IPv4 TCP 操作 | 配置查询 | 诊断接口 | 新流 |
| --- | --- | --- | --- |
| 保存 8443，未 Apply | 对象存在 | 尚未看到放行 UUID | 8443 超时 |
| 首次 Apply | 8443 | 看到放行 UUID，未看到 DNAT UUID | 8443 到 A |
| 只改 DNAT 为 8444 | 8444 | 同上 | 8443 到 A，8444 超时 |
| 过滤 API 执行 Apply | 8444 | 同上 | 8443 超时，8444 到 A |
| 删除 DNAT，未 Apply | 已查不到 | 同上 | 8444 仍到 A |
| 再次 Apply，保留配对过滤规则 | 已查不到 | 同上 | 8444 超时 |
| 最后撤销所有配对规则并 Apply | DNAT 总数和实验过滤项均为 0 | 统计已无放行 UUID，ID 列表在观察窗口内仍有旧项 | 双栈新流均失败 |

- `/api/firewall/d_nat/search_rule` 和 `get_rule` 读取配置。前者字段为扁平的 `"destination.port"`，后者为嵌套对象。仅用配置判断撤销会提前释放端点。
- `/api/firewall/filter_util/rule_stats` 和 `/api/diagnostics/firewall/list_rule_ids` 看到的放行对象无法辨别 8443 与 8444。与该版本的[过滤统计](https://github.com/opnsense/core/blob/26.7/src/opnsense/scripts/filter/rule_stats.py)和[标签读取实现](https://github.com/opnsense/core/blob/26.7/src/opnsense/scripts/filter/lib/states.py)相符。未证明其他接口也存在这一限制。
- **结论。** 可用原生 API 维护规则。正常流程核对归属、变更响应、Apply 结果和回读。若需要从一次未知结果中独立确认当前 DNAT，以上只读接口证据不足。先核对配置和其他写入方的待提交变更，在确认可安全重载时再执行 Apply。仍无法确认则不延长发布、不释放端点，转人工核实。不能将全局 Apply 当作无副作用的查询。

### IPv6 直连过滤规则的只读核对

**同一 UUID 下，所测只读接口不能独立证明实际运行的过滤条件。** 2026-12-24 06:07–06:09 UTC 另建一次性 Incus Debian 13 VM，外部网卡全部移除后运行 OPNsense 26.7 Nano。沿用上文的实验账户权限和证书核对方式。只创建一条 IPv6 TCP 直连放行，不建 DNAT。固定 UUID、描述和目标 `[2001:db8:4::10]:443`，只改变允许来源。来源变化用于区分规则版本，不增加业务侧来源限制功能。[复现步骤](../experiments/gateway-api/README.md#ipv6-直连过滤规则复验)。

每行分别从 `2001:db8:2::2` 和 `2001:db8:2::3` 建立新连接。下表用末段表示来源，D 为 VIP 回显。配置列取自 `filter/search_rule`，两次改动另用 `filter/get_rule` 核对。统计列显示 `filter_util/rule_stats` 中该 UUID 的 `pf_rules` 数量，ID 列取自 `diagnostics/firewall/list_rule_ids`。

| 操作 | 配置允许来源 | 统计 | ID 列表 | ::2 新连接 | ::3 新连接 |
| --- | --- | --- | --- | --- | --- |
| 新增并保存，未 Apply | ::2 | 无 | 无 | 超时 | 超时 |
| 首次 Apply | ::2 | 1 | 有 | D | 超时 |
| 同 UUID 改为 ::3，未 Apply | ::3 | 1 | 有 | D | 超时 |
| Apply | ::3 | 1 | 有 | 超时 | D |
| 同 UUID 改回 ::2，未 Apply | ::2 | 1 | 有 | 超时 | D |
| Apply | ::2 | 1 | 有 | D | 超时 |
| 删除，未 Apply | 无 | 1 | 有 | D | 超时 |
| 删除后 Apply 并复查 | 无 | 无 | 仍有 | 超时 | 超时 |

两次改动均返回 `saved`，每次 Apply 均返回 `OK`。串口只读 `pfctl -sr` 交叉核对，两次保存后仍匹配旧来源，Apply 后才变化。删除并 Apply 后目标匹配数为 0，约 12 秒后的第二轮只读和流量检查仍见旧 ID。实验结束时 API 过滤配置恢复到初始 24 条，实验项为 0，DNAT 为 0。

统计只给出规则数、字节、包、匹配评估和状态计数，ID 列表只给出标识与描述。两者都未返回实际来源。**即使配置与曾经确认的版本相同，运行条件也可能不同**，例如首次 Apply 与改回 ::2 尚未 Apply 两行。计数变化不能识别具体版本。串口和探流只作实验对照，不作为控制器依赖。该结论仅覆盖上述版本、接口与用例，未排除其他只读能力。

## OpenWrt 25.12.7

[官方 x86/64 ext4 镜像](https://downloads.openwrt.org/releases/25.12.7/targets/x86/64/)自带 firewall4、uhttpd-mod-ubus、rpcd、rpcd-mod-file 和 nftables-json。通过 HTTPS 调用 `/ubus`。在来宾首次启动前放入独立实验登录配置、接口路由、自签证书与 ACL。将 rpcd 服务超时改为 900 的首次尝试出现服务反复退出，恢复默认 30 并重启服务后正常，重启系统后也正常。未单独定位退出原因。复现脚本沿用默认值。

- **权限。** 账户可读写 UCI 的 firewall 包，能查 WAN 地址，读取 network 配置包报 RPC 6。按 [LuCI 的 ACL 示例](https://github.com/openwrt/luci/blob/master/modules/luci-mod-status/root/usr/share/rpcd/acl.d/luci-mod-status.json)仅放行 `/usr/sbin/nft --terse --json list ruleset`，通过 `file.exec` 拿到运行规则 JSON，换成 `nft --version` 被拒绝。该授权能读整个规则集，也能改其他人的防火墙配置。没有授予通用 Shell 或任意命令执行权。
- **规则。** 每个协议和地址族使用独立命名的 `redirect`，指定 WAN 地址、端口和目标，关闭 reflection。两条按来源拒绝的规则排在前面。原会话 UCI 配置从 13 节增至 19 节，应用前内核没有实验规则，入口不可达。应用后出现 4 条 DNAT 和 4 条按协议展开的拒绝规则。TCP 和 UDP 均通过双栈正反例。未额外创建 DNAT 放行规则，依赖本镜像的 [fw4 转发逻辑](https://lxr.openwrt.org/source/firewall4/root/usr/share/firewall4/templates/ruleset.uc)。
- **直连切换。** 禁用 IPv6 的两个转换项并创建针对 D:443 的转发放行，双协议直连成功，8443 关闭。删除放行、重新启用转换并确认提交，直连再次失败。重启后重新登录，6 个命名配置节和 8 条实验运行规则仍在，双栈映射、拒绝来源与禁止直连复测通过。
- **冲突。** 同一 IPv4 TCP 8443 追加指向 B 的规则，设备接受，新流先到 A。删除前一条后 TCP 到 B，UDP 仍到 A。最后按名称撤销全部实验项，新会话 UCI 恢复至 13 节，运行规则无实验标记，新流全部失败。

### 回滚后的会话差异

将 IPv4 TCP 从 8443 改到 8444，带回滚执行 `uci.apply`，不确认。首次等待 12 秒超时后，流量回到 8443，但原会话读到 8444。随后提交另一组 IPv6 变更，8444 又生效。恢复 8443 后，用 8 秒超时和两个会话复验。

| 核对位置 | 超时回滚后的观测 |
| --- | --- |
| 原会话 `uci.get` | 8444，`uci.changes` 仍列出修改端口的待提交项 |
| 独立会话 `uci.get` | 8443，无待提交项 |
| nftables | 目标端口匹配 8443，转到 A:443 |
| 原会话显式撤销待提交项后 | 配置回到 8443，待提交项清空。新连接 8443 到 A、8444 失败 |

**建议每批操作使用专用会话。** 超时或回滚后先隔离原会话，核对待提交项、独立会话配置和运行规则。确认归属后才清理本批遗留，不得在有未决变更的会话中继续提交。此回滚保护单次变更，不能当作映射租约。

## VyOS 2026.12.24-0014-rolling

使用[官方 rolling amd64 ISO](https://github.com/vyos/vyos-rolling-nightly-builds/releases/tag/2026.12.24-0014-rolling)安装到一次性虚拟盘。仅用串口完成安装、管理地址、静态路由、证书、REST 引导和重启关机。通过 [HTTPS API](https://docs.vyos.io/en/rolling/automation/vyos-api.html) 的 `/configure`、`/retrieve`、`/config-file` 管理实验策略。密钥只在实验 VM 内生成和使用。[该 API 的授权范围较大](https://docs.vyos.io/en/rolling/configuration/service/https.html)，接入时需单独评估。

- **双栈。** 先配置转发默认丢弃、允许来自内网侧的回程和拒绝测试来源。IPv4 用 `nat destination`，IPv6 用 `nat66 destination`，分别对 TCP、UDP 配置地址和端口转换。配套转发规则仅允许从 WAN 进入、命中目标端点且 `connection-status nat destination` 的包。两个地址族均能将 8443 转到 443，拒绝来源和 IPv6 直连测试均失败。该构建的结果补充了仅凭 [NPTv6 文档](https://docs.vyos.io/en/rolling/configuration/nat/nat66.html)无法确定的端口转换能力，不能推及所有稳定版。
- **模式切换。** 禁用 IPv6 两条转换并删除配套放行规则中的 NAT 条件，直连 443 的 TCP、UDP 返回 D，8443 不通。恢复后仅 8443 转发成功。
- **重复规则。** 先核对规则 100 和 110，另加编号 105 的 TCP 8443 到 B 的转换和过滤。100 启用时到 A，禁用后到 B，UDP 保持 A。删除 105 并恢复 100 后双协议回到 A。测试中一次外层 Incus 执行请求超时，重查编号和流量确认初态后再做此组验证。

### 为什么删除也要保存

| 操作 | 管理 API 与实际新流 |
| --- | --- |
| 两组双栈映射写入运行配置并显式保存 | 8443 的 TCP、UDP 到 A 或 D |
| 修改 IPv4 TCP 到 8444，同时删除 IPv6 UDP 转换及放行，均不保存 | 运行配置显示 8444，IPv6 转换只余 100。8444 到 A，原 IPv4 TCP 与 IPv6 UDP 8443 均关闭，另外两项正常 |
| 重启 | IPv4 TCP 恢复 8443，8444 关闭。IPv6 110 重新出现，UDP 再次到 D。四项转发和拒绝来源复测通过 |
| 删除两族的 100、110 转换与配套过滤，显式保存并关机再启动 | 四个转换路径 `exists` 均为 false，转发过滤保留实验基础策略 10 和 20。四项新流与 IPv6 直连均不通 |

本次用省略保存来覆盖运行和启动配置分离的情形。未模拟磁盘写入故障。不要从 `/retrieve` 读到运行配置消失就批准释放。保存还会涉及同一设备上的其他配置，接入时要协调管理员和其他写入方。

## 对适配设计的影响

建议保留 [Observe 和 Apply 两个入口](gateway-adapter-research.md#最小接口草案)。每条结果至少区分运行状态、持久化状态和未决变更，未知要保留为未知。各厂商自行解释配置会话、设备对象及提交回执。控制器统一判断冲突、授权、发布期限与端点保留。

1. OPNsense 带来先保存、后生效的风险。不能只看配置中的规则已删除。IPv6 直连的过滤 UUID 和统计也不能证明同一规则已按新条件生效。
2. OpenWrt 还需区分当前会话草稿、独立会话配置和内核运行规则。回滚后不能直接复用旧会话。
3. VyOS 存在先运行、后持久化的风险。撤销也必须保存，不能只看新连接失败。

建议延续 OPNsense 与 OpenWrt 优先的顺序。VyOS 可作为第三个候选，固定目标版本并接受其 API 权限范围后再考虑实际接入。没有必要为这三种设备引入额外 Agent。本轮没有评估多写入者并发下的强一致性，也没有证明在任意配置漂移后都能自动恢复。

## 清理及证据边界

三台来宾已关机。确认本次 Incus VM 和独占导入镜像的匹配数均为 0。没有导出网关配置、认证文件或串口日志。未运行 Kubernetes 控制器，未接入真实网络、生产防火墙、LB 或 DNS。本报告是隔离可行性证据，未更改冻结需求、既有 PCP 资料和原 API 报告。

IPv6 直连补验使用的独立来宾已关机，另建的 Incus VM 及专用导入镜像已删除并复查匹配数均为 0，本地临时镜像和回显程序已清理。
