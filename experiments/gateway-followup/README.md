# 双栈地址组补测

[实验结果](../../docs/gateway-followup-validation.md) · [基础拓扑和 OPNsense 用法](../opnsense-api/README.md) · [OpenWrt 用法](../gateway-api/README.md)

只在可销毁的 Debian 13 amd64 Incus VM 内运行。脚本在来宾内以 root 执行，使用固定的测试网段、命名空间、账户和串口。测试会修改来宾网络和规则。不要接入业务网、复用现有配置或导入真实密钥。测试地址仅模拟公网，测试不放宽控制器的地址策略。

## P0 环境

按基础实验准备 KVM、测试镜像和 echoctl，额外安装 radvd、kea-dhcp6-server、dnsmasq-base、pppoe、ppp 和 jq。断开外层来宾所有网卡，后续只用 Incus agent。下列文件放在来宾私有的 /root/lab 中，沿用原文件名，保留 echoctl 可执行位。

- 本目录的 *.sh，../pcp 下的 boot.sh 和 topology.sh。
- ../opnsense-api 下的 bootstrap.php、prepare.sh、api.sh、trust.sh。
- ../gateway-api 下的 openwrt-prepare.sh、openwrt.sh。
- 已按基础实验校验并解压的 nano.img，校验后的 OpenWrt 压缩包 ow.gz。

```bash
cd /root/lab
bash isolate.sh
bash boot.sh
```

isolate.sh 仅修改 VM 内的副本，替换 IPv6 后端网段、增加接口读取权限、生成实验账户和隔离网络。按基础实验挂载 CD、初始化和重启 OPNsense。在内层来宾串口执行以下命令，每次重启后补临时路由。

```sh
route add -net 198.51.100.0/24 10.77.3.2
route add -inet6 fd12:3456::/64 2001:db8:3::2
```

回到 Debian，先运行 `bash trust.sh` 核对串口和管理网证书。以下示例均在该目录下的 Bash 执行。接口只读取指定字段，避免导出完整设备配置。

```bash
source ./iface.sh
overview interfaces_info/1 | jq '.rows[]|select(.identifier=="wan")|{device,addr4,addr6,ipv4,ipv6}'
overview export | jq '.[]|select(.identifier=="wan")|.ipv6'
```

## P1 地址变化与共享端点

```bash
for f in 4 6; do
  if [[ $f == 4 ]]; then
    dst=$v4
    src=203.0.113.3
  else
    dst=$v6
    src=2001:db8:2::3
  fi
  for p in tcp udp; do
    id="$f${p:0:1}"
    remember "deny$id" filter filter "$(filter_rule "deny$id" "${p^^}" "$dst" "$src" block 40)"
    op_filter "f$id" "$p" "$dst"
    op_map "nat$id" "$p" 8443 "$dst" wanip "f$id"
  done
done
op_list
probe 2001:db8:2::1 8443 & probe 203.0.113.1 8443 & wait
op_apply
probe 203.0.113.1 8443
probe 2001:db8:2::1 8443
```

在 OPNsense 串口模拟管理员调整 WAN，比较调整前后的接口 API、`ifconfig -L vtnet0`、`pfctl -sn` 和 WAN 新流。

```sh
ifconfig vtnet0 inet 203.0.113.11/32 alias
ifconfig vtnet0 inet6 2001:db8:2::11 prefixlen 64 alias
ifconfig vtnet0 inet6 fd77::1 prefixlen 64 alias
ifconfig vtnet0 inet6 2001:db8:2::12 prefixlen 64 pltime 0 vltime 900 alias
```

在 Debian 侧执行 `ip -n wan -6 route add fd77::/64 dev eth0`，用 `probe 2001:db8:2::12 8443` 等命令验证。测试旧地址时先把 .11、::11 的单主机路由分别指向 .1、::1，再从串口撤掉别名。这可让包继续送达同一网关，排除仅因 ARP/NDP 失败导致的假阴性。

```bash
ip -n wan -6 route replace 2001:db8:2::11/128 via 2001:db8:2::1 dev eth0
ip -n wan route replace 203.0.113.11/32 via 203.0.113.1 dev eth0
for n in nat4t nat4u nat6t nat6u; do op_remove "$n"; done
op_apply
# 串口恢复两个 .11 和 ::11 别名后执行
for stage in add corner diagonal remove; do bash multi.sh op "$stage"; done
```

每阶段都要核对每个地址、协议、端口和目标字母。期望命中数依次为 16、12、8、0。完整清理前可用 `bash multi.sh op check` 重读流量。若拆开最后一步单独撤销一项，剩余各项也按返回的 UUID 分别撤销，勿重复运行 remove。持续连接用 `flow tcp '[2001:db8:2::11]:9443' 15 2001:db8:2::2`，另开会话执行撤销。

## 动态接入

需要动态上游时，单独运行一次 `bash isp.sh`。确认 wan 内有 radvd、kea-dhcp6、dnsmasq 和 pppoe-server，配置和租约仅留在来宾。测试使用 Debian 13 的 _kea 账户和原有 AppArmor 路径。先测试静态别名，再进行以下动态调整。

1. OPNsense 串口开启 `sysctl net.inet6.ip6.use_tempaddr=1` 和 `ifconfig vtnet0 inet6 accept_rtadv`。Debian 中为 wan 的 eth0 加上 2001:db8:22::2/64，将 /run/extnat/isp/ra.conf 的前缀从 2001:db8:2::/64 改为 2001:db8:22::/64，向该命名空间的 radvd 发 HUP。观察自动生成的普通地址与临时地址。直接 NDP 失败时单独记录，再把这两个 /128 的下一跳设为已知可达的网关。给 `wanip` 加 TCP 13443 到 D，核对后删除并 Apply。
2. 通过来宾侧实验配置把 WAN 调整为 DHCPv4、DHCPv6，请求 /56 PD 和 IA_NA。保留 LAN 和 OPT1。此次在串口用原 bootstrap.php 的 Config 对象设置下列参数，再重启，补路由并验证证书。不要把配置内容或账户材料导出来宾。

   ```php
   $w = $cfg->object()->interfaces->wan;
   unset($w->subnet, $w->subnetv6);
   $w->ipaddr = "dhcp";
   $w->ipaddrv6 = "dhcp6";
   $w->{"dhcp6-ia-pd-len"} = "8";
   $w->{"dhcp6-ia-pd-send-hint"} = "1";
   $cfg->save("Isolated lab fixture");
   ```
3. 实际租约以本轮读取为准。分别用 `op_map` 为 TCP 15443 指定 wanip，16443 指定刚获得的准确地址。IPv6 探针用 2001:db8:22::2 作为来源。变更上游 DHCPv4 时仅停止 wan 中这一个实验 dnsmasq，改用 203.0.113.75–79 地址池、独立租约文件及 --dhcp-authoritative 重启它。网关串口执行 `configctl interface reconfigure wan`。将旧地址单主机路由指向新地址，再复测。撤销旧 Exact，Apply，等待新地址满 60 秒且复核成功后再创建。不要把测试网段或人工观察当作线上合法性判断。
4. 更换内层来宾前先移除额外的下一跳路由，清理规则、正常关机，确认 qemu.pid 消失。保留模拟上游，OpenWrt 用同样的 WAN 链路。不要并行启动两个网关。

## P2 和 P3

OPNsense 需先创建 `op_filter b4 tcp "$v4"`。模拟管理员另用 nat 账户创建独立入口，单独验证后再跑批次。故障实验与批量实验分开，防止相互提交。

```bash
remember admin nat d_nat "$(dnat admin tcp 11443 198.51.100.12 rule | jq -c '.rule.destination.network="203.0.113.1"')"
op_apply
probe 203.0.113.1 11443
for n in 1 16 64 256; do bash op-batch.sh "$n"; done
bash op-loss.sh
op_map saveonly tcp 14443 "$v4" 203.0.113.1 b4
probe 203.0.113.1 14443
# 不执行 Apply，重启并恢复上述路由。若地址已更换，给原地址设置经新址的 /32 路由。
```

每个批次只运行一次。另开会话每隔约 350 毫秒调用一次 `probe 203.0.113.1 11443`。测试通过仅限所有样本均命中 C、批次快照和新流与阶段一致。结束时用创建回执执行 `op_remove`，过滤项指定第二个参数 filter。独立入口由创建方用 `recorded admin nat d_nat del_rule` 删除，检查响应、Apply、核对列表和新流。脚本不清空网关、不根据名称批量删除未知规则。

## OpenWrt 对照

在 Debian 运行 `bash openwrt-prepare.sh`，待网关启动后在串口把 eth0 调整为两族各两个地址。

```sh
uci del network.wan.ipaddr
uci add_list network.wan.ipaddr=203.0.113.1/24
uci add_list network.wan.ipaddr=203.0.113.11/32
uci del network.wan.ip6addr
uci add_list network.wan.ip6addr=2001:db8:2::1/64
uci add_list network.wan.ip6addr=2001:db8:2::11/64
uci commit network
/etc/init.d/network reload
```

回到 Debian。

```bash
source ./ow.sh
login
ow_addr
add rule mv_d4 '{"src":"wan","dest":"lan","src_ip":"203.0.113.3","dest_ip":"198.51.100.10","dest_port":"443","proto":"tcp udp","target":"DROP","family":"ipv4"}'
add rule mv_d6 '{"src":"wan","dest":"lan","src_ip":"2001:db8:2::3","dest_ip":"fd12:3456::10","dest_port":"443","proto":"tcp udp","target":"DROP","family":"ipv6"}'
ow_map mv_admin tcp 11443 198.51.100.12 203.0.113.1
apply
active
probe 203.0.113.1 11443
for stage in add corner diagonal remove; do bash multi.sh ow "$stage"; done
for n in 1 16 64 256; do bash ow-batch.sh "$n"; done
bash ow-loss.sh
```

- 每次提交后用新会话 `login`、`cfg`、`active` 复验。对照候选匹配时，分别给 `ow_map mv_any6 tcp 10443 "$v6" ""` 和 `ow_map mv_if6 tcp 12443 "$v6" @wan`，IPv4 同理。查运行规则和串口 `fw4 check`，探测 WAN、VIP 两种目的地址。用 `drop` 精确移除这些实验项并 `apply` 后再进行其他试验。
- DHCP 和 PPPoE 由实验串口配置。变更前撤销上一轮测试项并核对，换址实验需要保留的旧项除外。

```sh
uci delete network.wan.ipaddr
uci delete network.wan.ip6addr
uci set network.wan.proto=dhcp
uci set network.wan6=interface
uci set network.wan6.device=eth0
uci set network.wan6.proto=dhcpv6
uci set network.wan6.reqprefix=56
uci commit network
/etc/init.d/network reload
# 读接口和通流测试完成后单独切换 PPPoE
uci set network.wan.proto=pppoe
uci set network.wan.ipv6=0
uci commit network
/etc/init.d/network reload
```

在 Debian 用 `ow_addr`、`ow_addr wan6` 观察，按实际地址创建精确规则。首次 PPPoE 获得 .70。串口 `ifdown wan` 后只重启 wan 命名空间内本实验的 pppoe-server，将 -R 改为 203.0.113.71，再执行 `ifup wan`。旧址残留用 `ip -n wan route add 203.0.113.70/32 dev ppp0` 验证，先检查 ppp0 是实验对端。撤旧、复测、重读新址并按新址提交。

结束时只清理本轮已创建的实验项，重新登录核对配置、运行规则和探针。正常关机并销毁该专用外层 VM，清理本轮专用镜像及临时文件。不要保留会话、原始串口输出或网关配置。

## OPNsense PPPoE 补测

本轮使用新的隔离 Debian VM 和空白 Nano 来宾。[结果和证据边界](../../docs/gateway-followup-validation.md#opnsense-pppoe-断线与重新拨号)与前面的固定 WAN 对照实验分开。按 P0 准备环境，无需 OpenWrt 文件及 dnsmasq。确保有 /dev/ppp、pppoe-server、pppd、radvd 和 kea-dhcp6。将本目录的 pppoe.php 和所有 .sh 放入 /root/lab，保留 P0 的 OPNsense 脚本。不要运行 isp.sh。

```bash
cd /root/lab
# 只在新建的专用 Debian VM 内处理刚安装的默认服务。
systemctl stop kea-dhcp6-server
bash isolate.sh pppoe
bash dial.sh 70
bash boot.sh
```

1. 串口按 P0 挂载 CD 并运行 bootstrap.php。它会在保存前加载 pppoe.php，只在指定网卡、空白实验配置下创建 PPPoE。配置字段参考 [OPNsense 26.7 的接口实现](https://github.com/opnsense/core/blob/26.7/src/etc/inc/interfaces.inc)。重启来宾。拨号服务不校验运营商身份，不引入业务密钥。
2. Debian 侧观察 `ip -n wan -br addr`。ppp0 同时出现 IPv4 对端与 IPv6 链路本地地址后，再运行 `bash ppp-v6.sh 70`。该脚本只在 PPP 接口提供 DHCPv6 和路由通告。Kea 的分配记录只核对地址和前缀，避免输出完整日志。
3. 在 OPNsense 串口补上 P0 的两条后端路由。用 `ifconfig -L pppoe0`、`pfctl -sn` 对照。管理 API 的地址、配置、串口运行状态和 WAN 新流分别判断。后端路由在设备重配后若丢失，先记录并恢复，不能把回程失败算作拒绝成功。回到 Debian 执行 `bash trust.sh`，确认证书与串口一致再读取 API。

以下均在 Debian 来宾执行。首次核对时记录两族地址，30 秒再读一次，至少 60 秒后再读成功才执行写入。实际测试由实验端计时，未运行控制器。探针检查从 ppp0 发送的流量，脚本非零时应先核实现场，不要重放整批写入。

```bash
source ./iface.sh
read_wan() {
  overview interfaces_info/1 | jq -ec '.rows[] | select(.identifier=="wan") | {device,status,ipv4,ipv6}'
}
read_wan
bash ppp-probe.sh before
# 初次稳定等待完成后，核对 Kea 分配与来宾 /tmp/pppoe0_prefixv6
bash ppp-rules.sh first
bash ppp-probe.sh first
bash dial.sh down
read_wan
op_list
# 保持断线，检查是否仍有旧地址，核对控制台 pppoe0 和 PF 规则
bash dial.sh 71
# 等待 ppp0 上 IPv4 和 IPv6CP 对端均出现
bash ppp-v6.sh 71
read_wan
```

断线时曾观察到 IPv6 旧地址仍在列表中。不把它当作有效地址，也不要求先从列表消失才可让模拟上游恢复。第二次的 IPv4 和 IPv6 使用不同于第一次的地址。为让旧目的地址的包也能到达实验设备，以下两条主机路由只加在模拟上游 wan 中。

```bash
ip -n wan route add 203.0.113.70/32 dev ppp0
ip -n wan -6 route add 2001:db8:90::70/128 dev ppp0
read_wan
bash ppp-probe.sh second
bash ppp-rules.sh removed
bash ppp-probe.sh removed
# 自确认发现新地址起至少 60 秒，复核后再提交 Exact
read_wan
bash ppp-rules.sh rebuilt
bash ppp-probe.sh rebuilt
bash ppp-rules.sh final
bash ppp-probe.sh final
bash dial.sh down
```

- 对应关系为 Native 15443、Exact 16443，后端均为 443。两个协议分别建规则，按族、协议各复用一个标签过滤。记录每阶段 search_rule 中的 UUID、端口、地址、目标与标签，和新流交叉核对。拨号状态与 PF 规则通过串口独立观察。
- ppp-v6.sh 在上游把 Linux 点对点对端属性改为本机链路本地地址的 /64 路由。否则本轮 Kea 尝试绑定对端 fe80::1，进程存在却没有 DHCPv6 监听。脚本同时检查 UDP 547 的组播监听。没有改动 OPNsense 协商结果或使用静态 WAN 地址代替 DHCPv6。
