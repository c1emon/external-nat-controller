# OPNsense 防火墙插件钩子与独立 Anchor 对照

2026-12-24 · [实验脚本与复现](../experiments/opnsense-hooks/README.md) · [前轮 PPPoE](gateway-followup-validation.md#opnsense-pppoe-断线与重新拨号) · [原生 API](opnsense-api-validation.md)

独立研究记录。用 OPNsense 26.7 Nano amd64 的原生插件入口验证两种方式，不改变需求基线。下文的 B 和 C 指规则管理方式。

## 实现路径

1. [plugins.inc](https://github.com/opnsense/core/blob/26.7/src/etc/inc/plugins.inc#L243-L258) 扫描 /usr/local/etc/inc/plugins.inc.d 下的 .inc，按文件名调用对应的 firewall 函数。实验从独立的 OPNsense/Proof 配置节点读 B、C，节点通过 Config::save 持久化。使用固定样本和 CLI，未做完整 MVC 模型、安装包、ACL 或远程写接口。
2. **B** 用 [registerForwardRule 和 registerFilterRule](https://github.com/opnsense/core/blob/26.7/src/opnsense/mvc/app/library/OPNsense/Firewall/Plugin.php#L257-L303) 生成打标签的 rdr 及匹配该标签的 pass。configctl filter reload 会重新生成并加载整套主规则。[filter.inc](https://github.com/opnsense/core/blob/26.7/src/etc/inc/filter.inc#L407-L446) 使用 pfctl -f，失败分支可尝试旧规则。必须检查实际运行结果。
3. **C** 通过同一个 [registerAnchor](https://github.com/opnsense/core/blob/26.7/src/opnsense/mvc/app/library/OPNsense/Firewall/Plugin.php#L223-L251) 注册两个同名调用点，分别位于 rdr 和过滤阶段的 tail。初次安装需要主规则加载。日常只对 proofC 执行 [pfctl -a](https://github.com/opnsense/src/blob/stable/26.7/sbin/pfctl/pfctl.8) 预检和加载，使用一份含转换及过滤规则的文件。配置保存与运行加载分两步，不保证跨步骤事务。
4. [IPv4](https://github.com/opnsense/core/blob/26.7/src/etc/rc.newwanip#L125) 和 [IPv6](https://github.com/opnsense/core/blob/26.7/src/etc/rc.newwanipv6#L122) 地址事件能触发全局规则生成。启动恢复另测 [rc.syshook start](https://github.com/opnsense/core/blob/26.7/src/etc/rc#L243)，不需要常驻进程。

## 对照条件

已移除网卡的 Incus Debian 13 VM 内以 QEMU/KVM 启动网关。内部 PPPoE 模拟运营商提供两轮地址，IPv4 为 203.0.113.70 和 .71，IPv6 为 2001:db8:90::70 和 ::71。固定目标分别为 A（198.51.100.10）和 D（fd12:3456::10），端口 443。B 使用 TCP 18443，C 使用 TCP 19443，均为精确地址。管理员用另一条原生 API 路径保存 IPv4 WAN 地址 20443 到 A 的规则，未主动 Apply，21443 为无映射对照。每次探测使用新 TCP 连接。

## 实测结果

| 操作 | PF 与新连接结果 |
| --- | --- |
| 空白配置 | 两个调用点已存在，八个双栈探针均超时 |
| 管理员保存新增，先提交 C 再提交 B | C 加载后主规则未出现 20443。B 全局重载后 20443 命中 A，两方案的 IPv4、IPv6 分别命中 A、D |
| 管理员保存删除，关闭 C | C 子规则变为 0 条转换、0 条过滤，双栈超时。B 双栈仍通，20443 仍到 A。重建 C 后 IPv4 三个入口均通 |
| 关闭 B 并全局重载 | B 及 20443 超时，C 双栈继续命中 A、D。重建 B 后两个方案共存 |
| 只清空 C 子过滤规则 | 持久配置不变，C 仍有 2 条转换但过滤为 0，C 双栈超时，B 双栈正常 |
| 管理员重新保存新增，仅重载 C | C 恢复，B 不变，20443 超时。此时两个方案双栈均通 |
| 不提交管理员改动，断开 PPPoE 再拨号 | down 时 IPv4 消失、旧 IPv6 仍列出，B、C 旧转换仍在。新 IPv4 先就绪，随后 IPv6 就绪。20443 已出现在主规则，访问新 IPv4 命中 A |
| 向新链路同时路由旧地址 | 两方案均仅旧地址能通，换址本身不会更新 Exact。显式撤旧并核对 PF、重建后，旧地址均超时，新地址均命中 A、D |
| 重启，不加载 C 子规则 | 配置仍为 B=71 C=71。B 两族规则和转发自动恢复。C 两个调用点存在，子规则为 0+0，两族均超时 |
| 加入一次性启动钩子后再次重启 | 串口确认启动脚本执行。C 子规则自动恢复为 2+2。B、C 两族均命中 A、D，没有手动加载 C |
| 仅把 C 的 IPv6 过滤目标端口从 443 改成 444 | 标签、规则数和持久配置不变，PF 能读到 444。仅 C 的 IPv6 新流超时。重放 C 并全局重载后回到 443，双栈恢复 |

负对照 21443 在完整探测中均超时。两次重启后重新准备模拟上游的 DHCPv6/RA，并人工恢复两条临时实验后端路由。自动恢复结论仅涉及防火墙规则。首次只加载 C 后的流量读取及换址撤旧到重建之间的一次读取遇到 Incus 超时，未计作流量结果。分别用再次保存管理员新增后只加载 C、迁移完成后并测新旧地址验证。

## 结论与取舍

**共用网关优先推进 C 的受限原型**。复用原生持久化、规则生成钩子和启动钩子，主配置只提供挂载点，日常只加载专用 Anchor。B 更适合可协调每次全局提交的网关。建议选定一条写入路径，不在 C 出错时自动切到 B。

- **隔离边界**。C 的日常提交不需要加载其他已保存配置。首次挂载、移除、系统重载、重启或 PPPoE 地址事件仍受全局行为影响。实验未验证并发写入、掉电事务或 HA 同步。
- **运行核对**。检查主调用点及其顺序，分别读主规则和指定 Anchor 的 pfctl -Psn、-Psr。按地址族、接口、方向、协议、来源、目标、端口、转换目标、动作、标签和相关状态选项比较。实验标签可关联两段规则。遇到重复、缺失或无法解析时不能认定归属或生效。读取 PF 可发现样本漂移，不能独立证明端到端可达，亦不能证明旧连接已清除。
- **优先级和回程**。本次 C 挂在尾部，前面的匹配转换或 quick 规则可能优先。B 自动生成了 PPPoE 的 reply-to，C 的固定规则未生成，实验只有一个上游。未证明两种规则在不同路由、已有拒绝策略或其他插件共存时等价。不能仅为通流将 C 前移绕过既有策略。
- **恢复边界**。试验中的启动钩子直接重放固定配置，生产接入前须检查当前接口与地址、挂载点和受管范围，不能盲目重放过期 Exact。冷启动时链路迟到、启动失败后的再次核对及全局加载失败仍需验证。没有验证 UDP、独立 IPv6 直连、其他版本或真实网关。
