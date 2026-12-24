# 多网关原生 API 复验

[验证报告](../../docs/gateway-api-validation.md)记录了测试版本、实测结果和限制。以下只适用于一次性、无外网的 Debian 13 amd64 Incus VM。不要对现有设备或已有业务配置执行。脚本使用固定实验地址和规则编号，缺少生产所需的归属与并发检查。

## 公共环境

1. 按 [OPNsense 实验](../opnsense-api/README.md)准备具备 KVM 的 VM，另安装 fdisk、e2fsprogs。复制本目录 *.sh、[PCP 实验](../pcp/README.md)的 boot.sh、topology.sh 和编译好的 echoctl，以及 opnsense-api 的 api.sh、bootstrap.php、trust.sh、prepare.sh 到权限为 0700 的 /root/lab。只在 VM 中的副本做以下调整。
2. 按需准备 [OpenWrt 25.12.7 x86/64](https://downloads.openwrt.org/releases/25.12.7/targets/x86/64/) 的 generic-ext4-combined.img.gz 为 ow.gz，或 [VyOS 2026.12.24-0014-rolling](https://github.com/vyos/vyos-rolling-nightly-builds/releases/tag/2026.12.24-0014-rolling) 的 generic-amd64.iso 为 vy.iso。准备脚本按该版本校验哈希和磁盘布局，其他版本需重新核对。OPNsense 使用前轮 Nano 镜像。
3. 移除外部网卡。仅通过 Incus agent 操作。在 Debian 的 /root/lab 中执行以下初始化一次。prepare.sh 建立网络、启动回显、生成 lab.iso。只有 OPNsense 挂载这张光盘。调试不得打开 shell 跟踪或输出凭据、会话响应和完整配置。

```bash
cd /root/lab
test "$(ls /sys/class/net)" = lo || exit 1
sed -i 's/page-firewall-nat-portforward-edit,page-filter-api/page-firewall-nat-portforward-edit,page-filter-api,page-firewall-rules,page-diagnostics-system-pftop/' bootstrap.php
bash prepare.sh
ip -n wan -6 addr add 2001:db8:2::3/64 dev eth0 nodad
ip netns exec box sysctl -qw net.ipv6.conf.br-client.accept_ra=0
```

每次仅启动一个来宾，在 /root/lab 使用独立 Bash 会话。串口可通过 `socat -,rawer,escape=0x1d UNIX-CONNECT:serial` 连接，Ctrl+] 退出。每组先核对前置条件和返回值，遇到非预期结果即停。关机等 qemu.pid 消失，确认 box 内无 IPv4、IPv6 默认路由再切换。脚本依赖可销毁 VM，最后应移除 VM 和专为此次导入的镜像。

`testflows` 同时发送 TCP 和 UDP。参数 4、6 为公网 8443，4x、6x 换为拒绝来源，44 为 IPv4 8444，direct 为直连 IPv6 VIP 的 443。函数只报告各探针结果，需对照报告判断正反例。以下命令按场景逐步执行。

## OpenWrt

`bash openwrt-prepare.sh` 解压并挂载本轮新建的 ext4 镜像，写入隔离网络、实验 ACL 和证书并启动。待 HTTPS 就绪后运行。使用默认 rpcd 服务超时。独立会话和运行规则要分别核对。

```bash
. ./flows.sh
. ./openwrt.sh
login
cfg
active
testflows 4 6 direct
add rule mv_d4 '{"src":"wan","dest":"lan","src_ip":"203.0.113.3","dest_ip":"198.51.100.10","dest_port":"443","proto":"tcp udp","target":"DROP","family":"ipv4"}'
add rule mv_d6 '{"src":"wan","dest":"lan","src_ip":"2001:db8:2::3","dest_ip":"2001:db8:4::10","dest_port":"443","proto":"tcp udp","target":"DROP","family":"ipv6"}'
for p in tcp udp; do maprule mv_4$p ipv4 $p; maprule mv_6$p ipv6 $p; done
cfg; active; testflows 4 6; apply; cfg; active; testflows 4 6 4x 6x direct
```

确认初始无实验项，应用前新流不通，应用后 4、6 各返回 A、D，其他探针失败。以下片段只在本实验独占的会话里执行。回滚后关注 `changes`，不要在未清理的原会话中继续 Apply。

```bash
readport() { rpc uci get '{"config":"firewall","section":"mv_4tcp"}' | jq '.values.src_dport'; rpc uci changes '{"config":"firewall"}' | jq -c '.changes'; rpc file exec '{"command":"/usr/sbin/nft","params":["--terse","--json","list","ruleset"]}' | jq -c '.stdout|fromjson|.nftables[].rule|select(.comment=="!fw4: mv_4tcp")|.expr|[.[]|.match.right? // empty,.dnat? // empty]'; }
readport
cp "$r/ow.sid" "$r/first"; login; cp "$r/ow.sid" "$r/second"; cp "$r/first" "$r/ow.sid"
change mv_4tcp '{"src_dport":"8444"}'
rpc uci apply '{"rollback":true,"timeout":8}'; sleep 2; readport; sleep 9
echo original; readport; echo independent; cp "$r/second" "$r/ow.sid"; readport
cp "$r/first" "$r/ow.sid"; rpc uci revert '{"config":"firewall"}'; readport; testflows 4 44
```

切换至仅 IPv6 直连放行，验证后再切回。最后一条 confirm 仅在 8443 两个协议均返回 D 且直连失败时执行。超时后按上面的独立会话方法复核。

```bash
for p in tcp udp; do change "mv_6$p" '{"enabled":"0"}'; done
add rule mv_f6 '{"src":"wan","dest":"lan","dest_ip":"2001:db8:4::10","dest_port":"443","proto":"tcp udp","target":"ACCEPT","family":"ipv6"}'
apply
active
testflows 6 direct 4
drop mv_f6
for p in tcp udp; do change "mv_6$p" '{"enabled":"1"}'; done
rpc uci apply '{"rollback":true,"timeout":35}'
sleep 2
active
testflows 6 direct
rpc uci confirm '{}'
```

重启来宾后再次 login、cfg、active 和 testflows。确认实验项只包含自己创建的六项后清理。

```bash
for s in mv_4tcp mv_4udp mv_6tcp mv_6udp mv_d4 mv_d6; do drop "$s"; done
apply
login
cfg
active
testflows 4 6 direct
```

## OPNsense

按[原生 API 实验](../opnsense-api/README.md)完成 Nano 解压、boot.sh 启动、串口初始化、重启、设置路由和 trust.sh 校验。跳过已执行过的 prepare.sh，不要预先创建其他入口。以下仅在 VM 内扩展 API 路径白名单，并为诊断读取生成单独的函数。

```bash
sed -e 's@/api/firewall/\$endpoint@/api/diagnostics/firewall/list_rule_ids@' -e 's/^lab_api()/diag_api()/' api.sh | sed '/^dnat()/,$d' >opdiag
sed -i 's@d_nat|filter|filter_base@d_nat|filter|filter_base|filter_util@' api.sh
. ./flows.sh
. ./opdiag
checkop() {
  local n f
  n=$(cat /run/extnat/d_nat-mvt); f=$(cat /run/extnat/filter-mvf)
  lab_api both d_nat/search_rule POST | jq -c --arg n "$n" '[.rows[]|select(.uuid==$n)|{port:.["destination.port"],disabled,tag}]'
  lab_api both filter/search_rule POST | jq -c --arg f "$f" '[.rows[]|select(.uuid==$f)|{enabled,tagged}]'
  diag_api both filter/get GET | jq -c --arg n "$n" --arg f "$f" '{count:(.items|length),rd:[.items[]|select(.id==$n)]|length,pass:[.items[]|select(.id==$f)]|length}'
  lab_api both filter_util/rule_stats GET | jq -c --arg n "$n" --arg f "$f" '{status,rd:(.stats[$n]!=null),pass:(.stats[$f]!=null)}'
}
testflows 4 6 direct
for p in tcp udp; do
  for a in 4 6; do
    if [[ $a = 4 ]]; then vip=198.51.100.10; else vip=2001:db8:4::10; fi
    name=$a$p
    if [[ $name = 4tcp ]]; then dn=mvt; fn=mvf; else dn=mvtn$name; fn=mvfn$name; fi
    remember "$dn" both d_nat "$(dnat "$dn" "$p" 8443 "$vip"|jq -c --arg t "mv$name" '.rule.tag=$t')"
    remember "$fn" both filter "$(filter_rule "$fn" "${p^^}" "$vip"|jq -c --arg t "mv$name" '.rule.tagged=$t')"
  done
done
checkop
testflows 4 6
lab_api both d_nat/apply POST
checkop
testflows 4 6 direct
```

每次写入都要检查响应体。依次比较保存前后、Apply 前后首次核对的 TCP 入口与实际流量，最后删除全部本轮对象。

```bash
checkop
recorded mvt both d_nat set_rule '{"rule":{"destination":{"port":"8444"}}}'
checkop
testflows 4 44
lab_api both filter/apply POST
checkop
testflows 4 44
recorded mvt both d_nat del_rule
checkop
testflows 44
lab_api both d_nat/apply POST
checkop
testflows 44 6
recorded mvf both filter del_rule; checkop;
for name in 6tcp 4udp 6udp; do recorded mvtn$name both d_nat del_rule; recorded mvfn$name both filter del_rule; done
checkop; testflows 4 6; lab_api both filter/apply POST; checkop; testflows 4 6 44; lab_api both d_nat/search_rule POST | jq '.total'
lab_api both filter/search_rule POST | jq '[.rows[] | select((.description // "")|startswith("mv"))]|length'
```

### IPv6 直连过滤规则复验

在新建的隔离 Nano 来宾上独立执行。按上面的 OPNsense 准备步骤生成 `opdiag`、扩展 `filter_util` 白名单并验证证书，跳过全部 DNAT 创建。确认 Debian 初始命名空间仅有回环、box 没有默认路由、wan 已有两个 IPv6 来源，网关已设置 VIP 网段路由。使用独立 Bash 会话，逐步操作。预期的连接超时会返回非零。遇到非预期结果先停止并查明原因。

```bash
cd /root/lab
. ./api.sh
. ./opdiag
pair6() {
  local n
  for n in 2 3; do
    echo "source ::$n"
    flow tcp '[2001:db8:4::10]:443' 0 "2001:db8:2::$n"
  done
}
check6() {
  local f
  f=$(cat /run/extnat/filter-fw6) || return 1
  lab_api both filter/search_rule POST | jq -c --arg f "$f" '[.rows[]|select(.uuid==$f)|{enabled,source_net,destination_net,destination_port}]'
  lab_api both filter_util/rule_stats GET | jq -c --arg f "$f" '{status,count:.stats[$f].pf_rules}'
  diag_api both filter/get GET | jq -c --arg f "$f" '[.items[]|select(.id==$f)]|length'
  pair6
}
lab_api both d_nat/search_rule POST | jq '.total'
lab_api both filter/search_rule POST | jq '[.rows[]|select(.description=="extnat-fw6-check" or .destination_net=="2001:db8:4::10")]|length'
pair6
```

确认上述两项计数为 0，两个来源都超时。每行执行后对照[实测表](../../docs/gateway-api-validation.md#ipv6-直连过滤规则的只读核对)。新增须返回本轮 UUID，修改须返回 `saved`，删除须返回 `deleted`，Apply 的 `status` 去掉空白后须为 `OK`。每次写入前核实仍为本次独占的实验规则。修改后另用 `recorded fw6 both filter get_rule | jq '.rule | {source_net,destination_net,destination_port}'` 确认保存值。

```bash
remember fw6 both filter "$(filter_rule extnat-fw6-check TCP 2001:db8:4::10 2001:db8:2::2)"
check6
lab_api both filter/apply POST
check6
recorded fw6 both filter set_rule '{"rule":{"source_net":"2001:db8:2::3"}}'
check6
lab_api both filter/apply POST
check6
recorded fw6 both filter set_rule '{"rule":{"source_net":"2001:db8:2::2"}}'
check6
lab_api both filter/apply POST
check6
recorded fw6 both filter del_rule
check6
lab_api both filter/apply POST
check6
```

两次改变来源时，分别在保存和 Apply 后通过来宾串口执行 `pfctl -sr | grep '2001:db8:4::10'`，只比较该目标的来源条件。最后再次执行 `check6`，核对实验规则已清理、两个来源均超时，单独记录诊断 ID 是否滞留。不要用串口结果代替 API 的观察能力。

## VyOS

在 /root/lab 运行 `bash vyos-prepare.sh`，从 ISO 中的内核启动安装环境。通过串口遵循[官方安装流程](https://docs.vyos.io/en/rolling/installation/install.html)，用 `install image` 安装，仅允许选择来宾内唯一全新的 8 GiB /dev/vda。使用一次性密码、串口 S、默认配置 1。安装成功关机，等 qemu.pid 消失。执行 `bash vyboot` 从虚拟盘启动。首次登录后只在来宾串口执行下列引导。配置文件含随机密钥，不要打印。

```sh
sudo mount -o ro /dev/sr0 /mnt
sudo /bin/vbash /mnt/setup >/tmp/setup-result 2>&1
sudo umount /mnt
```

回到 Debian，确认管理地址返回预期。以下只针对干净镜像，基础转发策略默认丢弃，编号 10、20、100、105、110 均由本次实验独占。每个操作都要检查成功后再继续。

```bash
. ./flows.sh
. ./vyos.sh
vyread 'interfaces ethernet eth1 address'
vybase | vyset
vysave
testflows 4 6 direct
vymap ipv4 | vyset
vyread 'nat destination rule 100'
testflows 4 4x
vymap ipv6 | vyset
vyread 'nat66 destination rule 100'
testflows 6 6x direct
{ for n in 100 110; do echo "set nat66 destination rule $n disable"; echo "delete firewall ipv6 forward filter rule $n connection-status"; done; } | vyset
testflows direct 6
{ for n in 100 110; do echo "delete nat66 destination rule $n disable"; echo "set firewall ipv6 forward filter rule $n connection-status nat destination"; done; } | vyset
testflows direct 6; vysave
echo 'set nat destination rule 100 destination port 8444' | vyset
vyread 'nat destination rule 100 destination'; testflows 4 44 6
printf '%s\n' 'delete nat66 destination rule 110' 'delete firewall ipv6 forward filter rule 110' | vyset
vyread 'nat66 destination rule' | jq -c '.rule|keys'
testflows 4 44 6
```

此时不要保存。在串口执行 `sudo systemctl reboot`。HTTPS 恢复后检查旧规则是否回来。以下先读回，再核对实验归属并清理映射，保留实验基础策略。

```bash
vyread 'nat destination rule 100 destination'; vyread 'nat66 destination rule'| jq -c '.rule|keys'; testflows 4 44 6 direct 4x 6x
for f in 'nat' 'nat66'; do vyread "$f destination rule" |jq -ce '.rule|to_entries|map({id:.key,owner:.value.description})|select(length==2 and all(.[];(.owner|startswith("mv-"))))'; done
{ for n in 100 110; do for f in nat nat66;do echo "delete $f destination rule $n";done;for f in ipv4 ipv6;do echo "delete firewall $f forward filter rule $n";done;done; } | vyset
vysave; testflows 4 6 direct
for f in ipv4 ipv6;do vyread "firewall $f forward filter rule"|jq -c '.rule|keys';done
```

关机后用 `bash vyboot` 冷启动，重新检查流量和过滤规则，对两族的 100、110 共四项检查均应返回 false。

```bash
for f in nat nat66; do
  for n in 100 110; do
    vyapi retrieve "$(jq -nc --arg f "$f" --arg n "$n" '{op:"exists",path:[$f,"destination","rule",$n]}')"
  done
done
testflows 4 6 direct
```

关闭来宾并销毁临时 VM。禁止带出 /run/extnat、串口记录、实验光盘或虚拟盘。
