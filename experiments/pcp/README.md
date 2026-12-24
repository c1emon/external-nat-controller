# PCP 隔离实验

仅在一次性 Linux VM 内复现实验。使用 OPNsense Nano 26.7 amd64、FreeBSD 15 的 MiniUPnPd 和 os-upnp 安装包。网关是嵌套的 QEMU/KVM 实例，实验通过串口操作。没有通往真实 WAN 的链路。参见[实测结果与适用范围](../../docs/pcp-opnsense-validation.md)。

## 准备

1. 使用 Incus 创建支持 KVM 的临时 Debian 13 amd64 VM。安装 `qemu-system-x86 qemu-utils xorriso socat bzip2 iputils-ping tcpdump`，确认 `/dev/kvm` 可用。
2. 从 [OPNsense 镜像站](https://pkg.opnsense.org/releases/26.7/) 下载 Nano 镜像并核对 SHA-256。从[同版本软件源](https://pkg.opnsense.org/FreeBSD:15:amd64/26.7/latest/All/)取得匹配的 libpfctl、miniupnpd 和 os-upnp。具体版本见实验记录。latest 可能变化。
3. 在此目录构建客户端和回显工具。将两个二进制、脚本、lab.pf、plugin.php、三个 pkg 和压缩镜像（命名为 nano.bz2）放在 VM 的 /root/lab。移除临时 VM 的外部网卡，仅用 Incus agent 操作。

```sh
go test ./...
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o /tmp/probe .
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o /tmp/echoctl ./echo
```

## 拓扑与启动

MiniUPnPd 排除文档地址及私网地址作为 WAN 地址。实验只在完全隔离的 WAN 链路内模拟 11.0.0.1，切勿向真实网络发送测试流量。box 命名空间的三个网桥分别连接模拟 WAN、管理网和下一跳路由器。VIP 主机位于路由器后，TCP 和 UDP 443 的响应 A、B、C、D 分别标识 IPv4 尾号 10、11、12 和 IPv6 ::10。

在没有其他命名空间的临时 Debian VM 中执行以下命令。

```sh
cd /root/lab
test "$(ls /sys/class/net)" = lo || exit 1
bzip2 -dc nano.bz2 > nano.img
xorriso -as mkisofs -quiet -R -J -o lab.iso lab.pf plugin.php setup.sh *.pkg
bash topology.sh
bash boot.sh
socat -,rawer,escape=0x1d UNIX-CONNECT:serial
```

在 OPNsense 串口选择 Shell。仅在确认本机是隔离 Nano 来宾、三张网卡的 MAC 依次以 77:00、77:01、77:02 结尾后操作。脚本会替换这台来宾的运行时 PF 规则，严禁在业务设备运行。

```sh
mount -t cd9660 /dev/cd0 /mnt
pkg add /mnt/libpf*.pkg /mnt/mini*.pkg /mnt/os*.pkg
sh /mnt/setup.sh
```

本次 Nano 自动分配 LAN 为 vtnet0、WAN 为 vtnet1，恰好与物理实验链路相反。因此在调用插件前仅交换临时配置里的逻辑接口名。若实际为 WAN=vtnet0、LAN=vtnet1，则直接复制 plugin.php。其他情况先停止并调整拓扑。

```sh
sed 's/"wan"/"temp"/; s/"lan"/"wan"/; s/"temp"/"lan"/' /mnt/plugin.php > /tmp/lab.php
php /tmp/lab.php
grep -E '^(ext_if|listening|enable_|secure|pcp_|allow |deny )' /var/etc/miniupnpd.conf
sockstat -l | grep 5351
```

核对外部接口 vtnet0、监听接口 vtnet1、PCP 第三方映射开启、UPnP 关闭。脚本调用插件原有配置生成和启动函数，仅在内存中设置插件选项。重启实验网关后重新挂载光盘、运行 setup.sh、恢复临时 PHP 配置并启动服务，跳过已安装的软件包。

## 执行代表性检查

在 Debian VM 的 /root/lab 运行。探针、外部客户端、回显服务分别检查当前网络命名空间是否为 client、wan、vip。探针只向实验管理地址发送一次 MAP，返回 0 表示分配符合请求或撤销获零租期，2 表示 PCP 拒绝，1 表示超时、响应异常或分配不符。探针按文件保存随机 Nonce，续租和撤销须使用原文件。不要提交这些文件或包含规则标签的原始日志。服务端口固定为 443。以下命令逐条观察，遇到非预期分配时先清理，再继续下一项。

```sh
umask 077
m() { ip netns exec client ./probe "$@"; }
w() { ip netns exec wan ./echoctl "$@"; }
m tcp 198.51.100.10 8443 300 a
w tcp 11.0.0.1:8443
m tcp 198.51.100.11 8443 200 b
w tcp 11.0.0.1:8444
m tcp 198.51.100.10 8443 360 a
m tcp 198.51.100.10 8443 0 a
m tcp 2001:db8:4::10 443 160 v6
w tcp '[2001:db8:4::10]:443'
m tcp 2001:db8:4::10 443 220 v6
m tcp 2001:db8:4::10 443 0 v6
```

对应规则在实验网关串口核对。只显示规则主要字段，避开含 Nonce 的标签。

```sh
pfctl -a miniupnpd -sn | cut -d ' ' -f 1-16
pfctl -a miniupnpd -sr | cut -d ' ' -f 1-15
wc -l /var/run/miniupnpd.leases*
```

**固定端口对照**。先确认 8443 和 8444 都没有动态规则。在隔离来宾串口运行 `nc -lk 8443 >/dev/null &`，确认本地监听生效。重新申请 A 的 TCP 8443，核对返回端口、PF 和模拟 WAN 新连接。若出现替代入口，立即用原身份撤销并复查，停止该测试监听。

**来源对照**。实验网关执行以下命令，在原策略旁加入独立静态入口 9443，目标 C。保留原有的来源拒绝规则。只在本实验中加载此规则集。

```sh
awk '/^rdr-anchor/{print "rdr on vtnet0 inet proto { tcp udp } from any to 11.0.0.1 port 9443 -> 198.51.100.12 port 443"}1' /mnt/lab.pf >/tmp/control.pf
echo 'pass in on vtnet0 inet proto { tcp udp } to 198.51.100.12 port 443' >> /tmp/control.pf
pfctl -nf /tmp/control.pf && pfctl -f /tmp/control.pf
```

在 Debian 中用 `w tcp 11.0.0.1:9443` 和 `w tcp 11.0.0.1:9443 0 11.0.0.3` 对比允许和禁止来源。对已创建的 8443 与 UDP 重复检查。

**租期与会话**。请求 90 秒并记录获授值，用 `w tcp 11.0.0.1:8444 150` 保持同一连接 150 秒，另起进程验证新连接。UDP 用同一套接字持续收发。分别在撤销和自然到期后核对新流、旧流、规则和租约记录。服务重启测试用同一份临时 PHP 配置重新启动，先查规则和新连接，再发送同身份请求。

**端点复用对照**。只在隔离实验环境中，保持一个向 A 转发的 UDP 回显会话。精确撤销并确认动态锚点及租约为空，另开套接字验证新流失败。保持原套接字不变，在 vip 命名空间中核对并停止本次回显进程，用同一程序交换前两个服务地址的次序重新启动。若原套接字收到 B，说明旧流量抵达了新服务。

结束前撤销仍存的实验映射，核实无动态入口，关闭嵌套来宾，删除本次专用 VM 和仅为本次导入的临时镜像。保留脱敏结论。
