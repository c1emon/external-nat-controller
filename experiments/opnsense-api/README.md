# OPNsense 原生 API 隔离实验

[验证报告](../../docs/gateway-api-validation.md#原生-api)记录了完整结果和适配建议。以下步骤复现权限、保存与应用、双栈转发和 IPv6 直连隔离的代表性场景。

仅用于一次性 Incus VM 里的 OPNsense Nano 26.7 来宾。初始化会改写来宾的三张网卡并添加短期实验账户。不要在业务设备、生产网络或带有真实配置的镜像上执行。这里复用 [PCP 实验的网络拓扑和回显程序](../pcp/README.md)，不安装 UPnP 插件，不加载 PCP 实验的 PF 规则。

## 准备 Debian 来宾

1. 创建具备 KVM 的 Debian 13 amd64 Incus VM。本次使用 3 vCPU、5 GiB 内存，虚拟磁盘 32 GiB。安装 qemu-system-x86、xorriso、socat、bzip2、iputils-ping、jq、openssl、curl 和 ca-certificates。
2. 下载 [OPNsense 26.7 Nano](https://pkg.opnsense.org/releases/26.7/) 并核对发布清单。将压缩包命名为 nano.bz2。按 PCP 实验说明编译 Linux amd64 的 echoctl。
3. 在 Debian 来宾创建权限为 0700 的 /root/lab，放入 nano.bz2、echoctl、本目录的脚本、bootstrap.php 及 ../pcp 的 boot.sh、topology.sh。移除临时 VM 的外部网卡，剩余操作只走 Incus agent 和嵌套虚拟机串口。

在 /root/lab 里执行，脚本要求初始命名空间只有回环设备。管理网、模拟 WAN、内部路由和 VIP 均在隔离命名空间。模拟 WAN 使用 203.0.113.0/24。

```sh
set -e
cd /root/lab
echo '28d5e2f37e40d87468a924e3006ef10e2ddc6de485b85333d9e3958c84d0cb9d  nano.bz2' | sha256sum -c -
bzip2 -dc nano.bz2 > nano.img
bash prepare.sh
bash boot.sh
socat -,rawer,escape=0x1d UNIX-CONNECT:serial
```

## 一次性初始化

在实验网关串口进入 Shell。确认是新装 Nano，vtnet0、1、2 的 MAC 分别以 77:00、77:01、77:02 结尾。挂载只读实验光盘，初始化成功后重启来宾。不要重复执行初始化。

```sh
mount -t cd9660 /dev/cd0 /mnt
php /mnt/bootstrap.php
```

重启后核对 WAN=vtnet0、LAN=vtnet1、OPT1=vtnet2。每次启动后在网关串口设置临时路由，下一跳为 Linux router 命名空间。路由仅用于模拟非直连的 VIP。

```sh
route add -net 198.51.100.0/24 10.77.3.2
route add -inet6 2001:db8:4::/64 2001:db8:3::2
```

回到 Debian 来宾。客户端仅连接隔离管理网 192.0.2.1。通过串口记录核对 HTTPS 证书指纹，在请求前加载匹配的实验凭据。nat、filter、both 分别对应仅 DNAT、仅过滤和两种权限。密钥只在临时 VM 的 /run/extnat 中，禁止复制回仓库。

## 代表性复验

在 Debian 新开的交互式 Bash 中逐步执行。预期的 403 和超时会返回非零退出码，不要沿用准备阶段的 `set -e`。每次变更都要核对响应体，HTTP 200 仍可能返回 `result=failed`。出现非预期结果时停止并核对当前规则。临时记录只保存实验创建返回的 UUID。不同实验重名会被拒绝，避免误操作既有规则。

```bash
cd /root/lab
bash trust.sh
source ./api.sh
lab_api nat d_nat/search_rule POST | jq '.total'
lab_api nat filter/search_rule POST   # 预期 HTTP 403
flow tcp 203.0.113.1:8443             # 预期超时
```

创建管理员来源拒绝规则。随后用另一个账户建立 DNAT，检查保存与应用之间的差异。下例使用实验标签，未包含生产控制器需要的并发、授权和归属核对。

```bash
remember deny filter filter "$(filter_rule test-deny TCP 198.51.100.10 203.0.113.3 block 40)"
lab_api filter filter/apply POST
remember a nat d_nat "$(dnat test-tcp tcp 8443 198.51.100.10 rule)"
recorded a nat d_nat get_rule | jq '.rule | {descr,target,tag}'
flow tcp 203.0.113.1:8443             # 尚未应用
lab_api nat d_nat/apply POST
flow tcp 203.0.113.1:8443             # A
flow tcp 203.0.113.1:8443 0 203.0.113.3  # 被拒绝
```

验证 IPv6 DNAT。分别观察自动过滤和手工标签配对。新增第二个 WAN 来源后，请显式绑定发送地址，避免 Linux 自动选源改变对照组。

```bash
ip -n wan -6 addr add 2001:db8:2::3/64 dev eth0 nodad
remember v6t nat d_nat "$(dnat test-six-tcp tcp 8443 2001:db8:4::10 rule)"
lab_api nat d_nat/apply POST
flow tcp '[2001:db8:2::1]:8443' 0 2001:db8:2::2
flow tcp '[2001:db8:4::10]:443' 0 2001:db8:2::2
recorded v6t nat d_nat set_rule '{"rule":{"pass":"","tag":"natlab6"}}'
remember sixdenytcp filter filter "$(filter_rule test-deny6 TCP 2001:db8:4::10 2001:db8:2::3 block 60)"
remember tagtcp filter filter "$(filter_rule test-tag6 TCP 2001:db8:4::10 | jq -c '.rule.tagged="natlab6"')"
lab_api filter filter/apply POST
flow tcp '[2001:db8:2::1]:8443' 0 2001:db8:2::2  # D
flow tcp '[2001:db8:4::10]:443' 0 2001:db8:2::2  # 超时
flow tcp '[2001:db8:2::1]:8443' 0 2001:db8:2::3  # 超时
```

在网关串口用 `pfctl -sn` 核对重定向，用 `pfctl -sr` 核对过滤顺序。每次流量检查都使用新连接，残留会话测试单独保留套接字。UDP 使用同一组端口，DNAT 的协议值用 udp，过滤规则用 UDP。

仅撤销本段独立复验产生的规则。只在确定是本轮创建且期间未被其他方改动时执行，任何结果未知都应先查规则再决定。

```bash
recorded v6t nat d_nat del_rule
recorded tagtcp filter filter del_rule
recorded a nat d_nat del_rule
recorded sixdenytcp filter filter del_rule
recorded deny filter filter del_rule
lab_api filter filter/apply POST
```

结束后检查新流不再可达，并与初始规则清单对照。关闭嵌套来宾并移除本次临时 VM 及独占导入镜像。不要保存原始串口日志、认证文件、配置备份或带凭据的镜像。
