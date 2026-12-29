# OPNsense 原生钩子与 PF Anchor 隔离实验

仅用于全新、可销毁的 Debian Incus VM，嵌套 OPNsense 26.7 Nano。不得在真实设备或已有配置上安装。固定规则只接受两个实验租约编号和关闭状态。脚本不提供远程服务、安装包或控制器集成。

## 启动

1. 依照[先前 PPPoE 实验](../gateway-followup/README.md#opnsense-pppoe-补测)准备文件、KVM、PPP、实验镜像、echoctl 和依赖。再将本目录脚本、proof.inc 及 proof.php 放入外层 /root/lab。先断开外层所有网卡，只使用 Incus agent。
2. 外层工作目录 /root/lab。执行 `bash hook-prepare.sh`，它会改动本次实验副本、调用 isolate.sh pppoe 和 dial.sh 70，无需重复执行。校验镜像并解压至 nano.img 后运行 `bash boot.sh`。
3. 按[基础实验](../opnsense-api/README.md)进入内层串口 Shell。挂载实验 CD 并执行一次 bootstrap.php。只在看到 Lab configuration saved 后执行下列步骤。所有文件目的路径必须为空。

```sh
php -l /mnt/proof.inc && php -l /mnt/proof.php
test ! -e /usr/local/etc/inc/plugins.inc.d/proof.inc && cp /mnt/proof.inc /usr/local/etc/inc/plugins.inc.d/
cp /mnt/proof.php /mnt/show.sh /root/
php /root/proof.php
# 确认 B=off C=off 后重启
reboot
```

4. PPP 接口建立、IPv6CP 就绪后在外层运行 `bash ppp-v6.sh 70` 和 `bash trust.sh`。内层核对 `ifconfig pppoe0`，确认两族地址。在首次启动和每次重启后核对后端路由，仅缺失时在内层补齐。

```sh
route add -net 198.51.100.0/24 10.77.3.2
route add -inet6 fd12:3456::/64 2001:db8:3::2
```

## 观察与提交

- 内层 `php /root/proof.php` 读持久配置。`sh /root/show.sh` 同时读 PF 主规则和子规则。另查 `pfctl -sn`、`pfctl -sr` 确认调用位置和先后顺序。检查 /tmp/rules.debug.error，不能仅凭 configctl 返回判断规则加载成功。
- 外层 `bash flows.sh 70` 从 PPP 对端对 18443（B）、19443（C）、20443（管理员）、21443（负对照）发起新 TCP 连接。70 可换为 71，第二参数 4 或 6 可单测一族。核对具体错误，路由错误不能计作规则拒绝。后端 A 为 IPv4，D 为 IPv6 ULA。
- B 在内层执行 `php /root/proof.php B 70` 保存，再执行 `configctl filter reload`。C 用 `php /root/proof.php C 70` 保存，`php /root/proof.php load` 仅加载 proofC。两者均可将 70 换为 off 并走各自的提交路径。真实换址时先撤旧再建新。

## 对照顺序

管理员动作使用外层 `source ./op.sh` 中的实验 API 账户，插件由内层 CLI 保存。不要执行 op_apply。先测空白，再在外层执行以下命令。

```bash
source ./op.sh
op_filter admfilter tcp "$v4"
op_map admnat tcp 20443 "$v4" wanip admfilter
op_list
```

1. 内层 C 保存 70 并加载，查 PF。B 保存 70，全局重载，再查 PF 和流量。
2. 外层 `op_remove admnat`、`op_remove admfilter filter` 只保存删除。内层先关闭并重开 C，分别检查 IPv4 的 20443；再关闭 B 并重载，复测双栈，最后恢复 B。
3. 仅在实验来宾中执行 `pfctl -a proofC -F rules` 清空子过滤规则，检查配置、两类运行规则和新流。外层用新名称 admfilter2 和 admnat2 重做管理员保存，内层只执行 C 的 load，记录各端口，不点 Apply。
4. 按[换址流程](../gateway-followup/README.md#opnsense-pppoe-补测)执行 dial.sh down、dial.sh 71、ppp-v6.sh 71。确认新地址后将 203.0.113.70/32 和 2001:db8:90::70/128 分别路由到模拟上游的 ppp0。对新旧两址分别探测，检查 20443。关闭 C 和 B，核对后用 71 重新建立 B 和 C，复测两址。
5. 重启时保持实验拨号服务，停止旧 PPP 链路的 radvd 和 Kea。仅操作已核对进程名、PID 和 wan 命名空间的实验进程。等新 PPP 链路恢复后复用 ppp-v6.sh 71 的配置，使用新的配置目录，重验管理证书和临时后端路由。若 Debian 安装时已启动默认 kea-dhcp6-server，应先在隔离来宾停止该默认实例，避免占用实验 PID 文件。
6. 第一次重启不加任何恢复动作。记录 B/C 配置、主规则及 `pfctl -a proofC -sn` 和 `pfctl -a proofC -sr` 的行数，对照探测。第二次重启前，仅在实验来宾已有启动目录中新建 /usr/local/etc/rc.syshook.d/start/95-proof，内容见 [95-proof](95-proof)，权限 0755。保持 C 子规则为空，检查启动日志及新流，禁止手动加载来替代自动恢复。

为避免重复启动 Kea 时变量解析错误，可在外层按下列方式产生每轮独立的脚本副本。这里仅适用于已切换至 71 并继续沿用同一模拟上游的两次重启。待 ppp0 重新协商、旧实验进程已退出、旧 PID 文件已移走后再执行，每轮只执行一次。

```bash
cycle=a  # 第二轮用 b
sed "s/ppplab\\\$n/ppplab71$cycle/" ppp-v6.sh > "restart-$cycle.sh"
bash "restart-$cycle.sh" 71
```

结束时关闭嵌套来宾，核对 QEMU 已退出，销毁专用外层 VM、临时镜像和实验账户所在存储。实验只用于检查机制，不可直接部署。

## 同标签漂移对照

第二次重启后、销毁前，仅在临时来宾确认 C 恰有两条过滤规则，IPv6 目标端口为 443，且 /tmp/drift.pf 不存在。只在实验 Anchor 内替换过滤规则。对照外层 flows.sh 71，然后从持久配置恢复。

```sh
pfctl -a proofC -Psr | sed "/inet6/s/port = 443 /port = 444 /" > /tmp/drift.pf
pfctl -a proofC -nRf /tmp/drift.pf && pfctl -a proofC -Rf /tmp/drift.pf
php /root/proof.php
pfctl -a proofC -Psr
pfctl -a proofC -Psn
# 外层测新流后再恢复
php /root/proof.php load && configctl filter reload
```

[结果与边界](../../docs/gateway-api-validation.md#地址与防火墙)
