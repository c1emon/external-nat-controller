# OPNsense 动态 IPv6 地址筛选

2026-12-24 · [双栈与 PPPoE 隔离实验](gateway-followup-validation.md) · [现行地址组要求](external-addresses.md#动态地址发现) · [网关适配范围](gateway-adapter-design.md)

本文是独立调研记录。依据为 OPNsense 26.7 源码、公开标准和隔离 VM 实验。本轮只在可销毁来宾中测试诊断 API 和 ACL，未访问真实网关，未开发扩展，不改变首版基线、接入许可或默认行为。

## 建议

**动态 IPv6 DNAT 在 26.7 上需要补齐逐地址只读查询能力，配合管理员指定的 `Exact`。** 从 WAN 实际持有的地址中选取全部合规成员，按具体地址提交规则。现有 OPNsense HTTPS 防火墙 API 继续承担写入，网关侧只需补齐观察能力。IPv6 Firewall 直连模式不使用公网地址组。

**建议开发最小只读扩展原型。** 原版诊断 API 即使用全权限也丢失筛选必需的标志。若上游能直接补齐字段和独立读取权限，则优先复用。原型可复用现有 Web 服务和 configd，按请求运行，无需额外常驻进程。它需要网关管理员安装维护，属于待评估的接入依赖。控制器仍使用内置适配器，不动态加载代码。

若限定为原版 26.7 且只允许已验证的受限 API，目前不能据此认定动态 IPv6 已满足筛选条件。只阻塞证据不足的入口，不擅自切换匹配方式或用其他地址代替。

## 地址信息在哪里丢失

| 层次 | 能确认的内容 | 缺口 |
| --- | --- | --- |
| OPNsense 所用的 FreeBSD 内核 | 每个地址分别有 `temporary`、`tentative`、`duplicated`、`detached`、`deprecated`、`anycast` 等标志及寿命 | 控制器不能从远端的 IP 字面值还原这些状态。[内核标志](https://github.com/opnsense/src/blob/stable/26.7/sys/netinet6/in6_var.h#L457-L469)和 [ifconfig 实现](https://github.com/opnsense/src/blob/stable/26.7/sbin/ifconfig/af_inet6.c#L240-L358)可供核对 |
| [诊断接口](https://docs.opnsense.org/development/api/core/diagnostics.html) `GET /api/diagnostics/interface/get_interface_config` | 实测按运行设备返回地址数组，包含 `autoconf`、`tentative`、`deprecated`、`detached`、`pltime`、`vltime` | 26.7 的解析分支未保留 `temporary`、`duplicated`、`anycast`。寿命默认填字符串 0，无法单凭 0 判断是否已经过期 |
| [接口概览](https://docs.opnsense.org/development/api/core/interfaces.html) `interfaces_info`、详情、导出 | 前轮 VM 读到了逻辑接口、运行设备、接口状态和地址列表 | [概览控制器](https://github.com/opnsense/core/blob/26.7/src/opnsense/mvc/app/controllers/OPNsense/Interfaces/Api/OverviewController.php)重组了地址列表。普通条目主要保留 IP 与掩码，接口 flags 不能代替逐地址标志。主地址 `addr6` 也不能覆盖多地址 |
| 实际入站匹配 | [PPPoE 换址实验](gateway-followup-validation.md#opnsense-pppoe-断线与重新拨号)确认 `wanip` 会跟随新址，PPP 对端访问链路本地目的地址也能到达 ULA 后端 | 即便观察完全准确，控制器的筛选也无法限制接口通配规则在下一次轮询之前接受哪些包。精确规则能限制匹配范围，但旧址仍需主动撤销 |

诊断路径可沿 [InterfaceController](https://github.com/opnsense/core/blob/26.7/src/opnsense/mvc/app/controllers/OPNsense/Diagnostics/Api/InterfaceController.php) → [configd 动作](https://github.com/opnsense/core/blob/26.7/src/opnsense/service/conf/actions.d/actions_interface.conf) → [pluginctl -D](https://github.com/opnsense/core/blob/26.7/src/sbin/pluginctl) → [legacy_interfaces_details](https://github.com/opnsense/core/blob/26.7/src/etc/inc/interfaces.lib.inc#L252-L382) 复核。最后一层解析 `ifconfig -Lmv` 文本，未给每个缺失字段标明原因。[底层输出逻辑](https://github.com/opnsense/src/blob/stable/26.7/sbin/ifconfig/af_inet6.c#L325-L331)在两个到期时间均为零时省略寿命，解析器仍留下默认值。需要区分无限寿命、倒计时归零和读取失败。调用同一个后端并重新封装 JSON 不能补齐信息。

在 26.7 核心的 [Diagnostics ACL](https://github.com/opnsense/core/blob/26.7/src/opnsense/mvc/app/models/OPNsense/Diagnostics/ACL/ACL.xml) 和 [Core ACL](https://github.com/opnsense/core/blob/26.7/src/opnsense/mvc/app/models/OPNsense/Core/ACL/ACL.xml) 中未找到该诊断路径的专用权限。[opnsense2otel 的权限清单](https://m7kni.io/opnsense2otel/security/)也记录了这个限制。

## 26.7 隔离 VM 实测

Incus Debian VM 移除外部网卡后，通过内部网络运行 OPNsense Nano 26.7 amd64。测试账户和证书仅用于本次实验。外层 client 经串口核对 TLS 证书后调用 HTTPS，内层串口读取 `ifconfig -L vtnet0` 作为对照。使用以太网 WAN 和文档网段模拟地址状态，本轮没有测试 PPPoE、真实公网可达性或 DNAT 数据面。

### 逐地址字段

诊断响应按设备名索引，`vtnet0.ipv6[]` 的全部字段为 `ipaddr`、`subnetbits`、`autoconf`、`deprecated`、`detached`、`link-local`、`tentative`、`tunnel`、`pltime`、`vltime`。概览中 WAN 的 `device` 为 `vtnet0`，`ipv6[]` 仅含带前缀长度的 `ipaddr`。

| 内核对照 | 诊断 API 实际结果 |
| --- | --- |
| 同一 RA 前缀的普通和 temporary SLAAC | 同次响应除 IP 外字段完全一致，均为 `autoconf=true`，首选和有效寿命分别为字符串 595、1195。没有 `temporary` |
| 静态地址、ULA、链路本地 | 均列出，链路本地标志为真。永久地址两个寿命均为字符串 0 |
| 首选寿命为零、仍有效的 ::12 | `deprecated=true`，首选寿命为字符串 0，有效寿命仍为正 |
| ::14 正在 DAD，随后通过 | `tentative` 从 true 变为 false |
| ::13 与对端重复，内核标记 duplicated | 仍列出，`tentative=false`，无 `duplicated` |
| ::16 标记 anycast | 仍列出，无 `anycast`，与通过 DAD 的 ::14 除 IP 外字段相同 |

未触发 `detached=true`。只检查 `tentative=false` 会把已确认重复的地址当作可用地址。

### 最小权限

按诊断配置、接口概览、接口统计、DNAT 搜索四个动作记录 HTTP 状态。前三项为 GET，最后一项为只读 POST。诊断返回 200 时还核对了 WAN IPv6 数组。

| 账户权限 | 诊断配置 | 概览 | 统计 | DNAT |
| --- | --- | --- | --- | --- |
| page-firewall-nat-portforward-edit | 403 | 403 | 403 | 200 |
| page-filter-api | 403 | 403 | 403 | 403 |
| page-status-interfaces | 403 | 200 | 403 | 403 |
| page-diagnostics-netstat | 403 | 403 | 200 | 403 |
| 前三项权限合并 | 403 | 200 | 403 | 200 |
| 四项权限合并 | 403 | 200 | 200 | 200 |
| page-all，仅实验对照 | 200 | 200 | 200 | 200 |
| 仅实验权限，安装 ACL 前 | 403 | 403 | 403 | 403 |
| 仅实验权限，安装 ACL 并重启后 | 200 | 403 | 403 | 403 |

对镜像内 `OPNsense/*/ACL/*.xml` 的 pattern 用 fnmatch 匹配目标路径，原版仅命中 page-all 的通配符。仅增加一条精确路径 ACL，复制后立即复测仍为 403，重启后上述单项转为 200，其余结果不变。未验证其他缓存刷新方式。新权限仅在所测动作中实现隔离，诊断响应仍包含全部 7 个设备，不能限制到指定 WAN。无需也不建议向控制器授予 page-all。

### 复现

1. 按[隔离环境准备](../experiments/gateway-followup/README.md#p0-环境)使用全新 VM，跳过 OpenWrt 镜像。在 /root/lab 用 [diag-prepare.sh](../experiments/gateway-followup/diag-prepare.sh) 替换对 isolate.sh 的直接调用，随后运行 boot.sh。按[基础实验](../experiments/opnsense-api/README.md)初始化、重启，进入串口 Shell 并在外层运行 trust.sh。所有脚本用 bash 执行。全权限对照账户只允许在断网的一次性实验中使用。
2. 外层执行 `bash diag-read.sh matrix`，再执行 [diag-address.sh](../experiments/gateway-followup/diag-address.sh) 注入 RA 和弃用地址。用 [diag-read.sh](../experiments/gateway-followup/diag-read.sh) 的 `control` 模式核对结果。该模式及 `single` 的第二行来自另一个 overview 账户。
3. 在内层串口依次执行下列命令。添加 ::14 后立即从外层读取一次，再添加对端已占用的 ::13。等待 DAD 完成后重复对照串口和 API。

```sh
ifconfig vtnet0 inet6 2001:db8:2::16 prefixlen 64 anycast alias
sysctl net.inet6.ip6.dad_count=12
ifconfig vtnet0 inet6 -no_dad
ifconfig vtnet0 inet6 2001:db8:2::14 prefixlen 64 alias
ifconfig -L vtnet0
# 暂停，外层读取
sysctl net.inet6.ip6.dad_count=1
ifconfig vtnet0 inet6 2001:db8:2::13 prefixlen 64 alias
```

4. 完成原版测试后，仅在内层临时来宾执行以下命令，重启后重新核对证书，复跑 matrix 和 single。完成后销毁实验环境。

```sh
mount -t cd9660 /dev/cd0 /mnt
mkdir -p /usr/local/opnsense/mvc/app/models/OPNsense/DiagLab/ACL
cp /mnt/ACL.xml /usr/local/opnsense/mvc/app/models/OPNsense/DiagLab/ACL/ACL.xml
```

## 方案取舍

| 路径 | 适用性 | 代价与限制 |
| --- | --- | --- |
| 原生概览加地址类型、唯一地址和 60 秒等待 | 适合发现地址变化 | 只有一个地址也可能是临时地址或尚未完成重复地址检测。等待只解决抖动。[RFC 8981](https://www.rfc-editor.org/rfc/rfc8981.html#section-3.8) 给出的临时地址首选寿命参数默认值为一天，观察一分钟不足以排除它 |
| 诊断 API 加运维约束 | 26.7 隔离实测不足以筛选 | 即使管理员关闭隐私地址，仍缺少对重复地址等状态的正面确认。不能仅凭 PPPoE、DHCPv6、/128 或配置约定判定全部合规 |
| 补齐 HTTPS 逐地址查询 | **推荐**。优先上游支持，必要时用可独立安装的只读扩展验证 | 需要维护网关侧兼容性与权限。上游提供等价能力后可移除自维护部分 |
| [受限 SSH 固定命令](https://man.openbsd.org/sshd.8)或串口读取 `ifconfig -L` | 适合作为 VM 对照，能直接看到标志 | 作为正式依赖会额外引入 SSH 信任、密钥、命令授权和输出兼容问题。不给控制器通用 Shell 权限 |
| [SNMP IP-MIB](https://www.rfc-editor.org/rfc/rfc4293.html#section-5) | 标准定义了地址来源和状态，已有监控环境可辅助核对 | 未证实目标代理完整映射 FreeBSD 的临时标志、地址状态及寿命。额外管理协议的成本高于复用 HTTPS |
| [Dynamic IPv6 Host 别名](https://docs.opnsense.org/manual/aliases.html#dynamic-ipv6-host)、PD 拼接、外部回显 | 分别适合已知主机后缀跟随前缀、下游编址或出口观测 | 无法证明拼出的地址由 WAN 持有，也无法枚举接口上的所有合规地址。IA_NA 与 IA_PD 的用途见 [RFC 9915](https://www.rfc-editor.org/rfc/rfc9915.html) |

## 最小实现与验证范围

1. **读取。** 只允许查询管理员选定的逻辑 WAN，响应带逻辑接口、当前设备、链路状态、地址列表、每项标志与寿命及读取是否完整。由网关解析当前设备，避免固定写死 `pppoe0`。用[独立 ACL](https://docs.opnsense.org/development/components/acl.html)限定读取动作，不增加写权限，不接收任意命令或返回完整配置。参见 [OPNsense 官方扩展示例](https://docs.opnsense.org/development/examples/helloworld.html)。
2. **获取字段。** 原型可由 [configd](https://docs.opnsense.org/development/backend/configd.html) 固定动作读取 `ifconfig -L`。命令异常、警告、无法解析或设备在读取中重建时报告不完整。若文本无法可靠区分未知、无限和过期，再用系统原生接口逐地址读取标志和寿命。参考 [SIOCGIFAFLAG_IN6 与 SIOCGIFALIFETIME_IN6](https://github.com/opnsense/src/blob/stable/26.7/sbin/ifconfig/af_inet6.c#L284-L302)。
3. **筛选。** 按族分别确认接口就绪。只用当前 WAN 上的单播地址，按[基线公网策略](api.md#dnat-公网地址)及 [IANA 特殊地址表](https://www.iana.org/assignments/iana-ipv6-special-registry/iana-ipv6-special-registry.xhtml)排除不可公网路由范围。排除临时、弃用、失效、待检测、重复、已脱离接口和任播地址。不能把 `autoconf` 等同于临时地址，也不能凭地址尾部看似随机就排除。参见 [RFC 7217](https://www.rfc-editor.org/rfc/rfc7217.html) 和 [RFC 8981](https://www.rfc-editor.org/rfc/rfc8981.html#section-3.8)。
4. **调谐。** 每个合规地址独立执行现有稳定等待和复核。多个合规地址都参与展开。读取失败不等于地址消失，不据此批量撤销。`down` 时即便仍列出旧地址，也不能据此新建入口。重拨后 IPv4 先恢复的情况见 [PPPoE 实测](gateway-followup-validation.md#opnsense-pppoe-断线与重新拨号)。可信观察确认旧址失效时，核清旧规则后再建立替代项。已弃用地址仍可能收包，见 [RFC 4862](https://www.rfc-editor.org/rfc/rfc4862.html#section-5.5.4)。实验网段 2001:db8::/32 只用于模拟，不能作为公网策略的正例。
5. **下一步验证原型。** 在隔离 VM 复用下述地址样本，补测 PPPoE 断线及重拨、读取失败与权限边界。另用 `Exact` 做转发对照，核实未获准地址不转发、获准地址能到达指定 ULA。
