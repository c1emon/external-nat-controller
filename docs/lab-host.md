# lab-host 隔离实验室手册

本页记录隔离实验的历史拓扑。每轮开始前另行确认授权和现场状态。日常[本地回归](acceptance.md#本地回归)不需要访问实验室。受管设备、K3s、账号和网络均使用一次性资源，禁止接入生产、复用常驻凭据或改动常驻资源。

## 先检查常驻环境

从配置过实验 Incus remote 的管理机进入。现场别名为 `astra`，项目 `dev`，实例 `lab-host`，位置 `europa`。其他工作站先确认 remote 指向同一实验环境。以下查询不更改配置。

```sh
incus list astra: lab-host --project dev -c nsL
incus exec astra:lab-host --project dev -- bash
```

以下命令在 **lab-host 内** 执行。内层项目名为 `lab`。所有 kubectl 命令显式进入内层虚拟机，勿使用管理机的默认集群。

```sh
hostname
test -c /dev/kvm && echo KVM
ip route
incus list --project lab -c ns4
incus network show LABUP
incus network show labnet --project lab
incus network load-balancer list labnet --project lab
incus exec k3s --project lab -- kubectl get nodes
incus exec k3s --project lab -- kubectl -n incus-lb-system get deploy incus-lb-controller
incus exec k3s --project lab -- kubectl -n lb-test get svc echo
incus exec k3s --project lab -- kubectl get vipreservationclaims lab-hold \
  -o jsonpath='{.status.currentVIP} {.status.protection.history} {.status.reason}{"\n"}'
curl -fsS --max-time 4 http://10.90.0.40/
```

历史基线为一个 Ready 节点、一个就绪 LB 副本、`lab-hold` 返回 `10.90.0.40 Confirmed Protected`、一个 80/TCP 监听，HTTP 返回 `lab-A`。NodePort 由 Kubernetes 分配，复测时读取实际值。若状态不符，先核实是否有人正在实验。不要删除原 Claim、手工改归属或把现有 VIP 当成空闲地址。

| 层次 | 现场配置 |
| --- | --- |
| 外层 | Debian 13 VM，16 vCPU、24 GiB、200 GiB。无外网默认路由，管理走 Incus agent。使用 KVM，离线材料在 `/srv/lab` |
| 内层网络 | Linux bridge `lab0` 为 10.88.0.1/24，物理上联 `LABUP`，OVN 路由器 10.88.0.2。10.89.0.0/24 和 10.90.0.0/24 均经该路由器静态转发，无真实 BGP |
| 内层节点 | `lab/k3s`，6 vCPU、8 GiB、40 GiB。网卡 enp5s0，10.89.0.10。K3s v1.37.4+k3s1、Incus 6.0.4 OVN。两层 VM 均自动启动 |
| 常驻 LB | `incus-lb-controller:38d0f24`，受限安装，VIP 池 10.90.0.40/31。Pod 通过 hostAliases 访问 lab-host:8443。TLS Secret 仅用于内层项目，按现场记录在 2027-12-27 到期前更新 |

外层和内层各有 `/srv/lab`。外层的 `README.md` 记录初装、启动顺序和历史故障。内层的 `claim.yaml`、`service.yaml`、`echo.yaml` 和 `lb.yaml` 对应常驻演示。早期 Service 准入策略渲染曾多出换行，后续已修正。使用匹配版本的清单，核实 Deny 绑定和策略类型，发现 admission-gap 时按 LB 运维文档处理。

## 复建临时网关

- 验证静态或故障路径时，按[设备夹具](../../opnsense-external-nat/tests/m2/README.md)准备独立 OPNsense 来宾、管理通道、WAN 客户端和后端。分别参照 [M2](m2.md) 与 [M3](m3.md) 的控制面要求。
- 在独立项目和全新 VM 中构建临时 K3s。所有集群操作显式指向该 VM。分离管理、WAN 和后端，客户端不设默认路由，只给目标 VIP 添加经过网关的主机路由。主机保持双族转发关闭，转发仅限隔离网关网络命名空间内获准的接口、地址和端口。检查回程，避免直连绕过网关。
- 控制器仅获专用 Read、Write 权限，独立核实设备 TLS、能力、本地授权和空状态。每轮从新流、PF 规则、后端收据和 Claim 同时核对，区分已有连接与新连接。

## 复建双栈 LB 冒烟环境

[M4A](m4a-acceptance.md) 使用独立 K3s、LB v0.4.0、项目专用证书和 [Claim 准入](operations.md#claim-访问与初始化)。以下为历史夹具要求，使用前核对隔离边界、地址冲突和实际下一跳。IPv6 Firewall 使用可路由的隔离全球单播 VIP，不能沿用 ULA 示例。

| 网络 | IPv4 | IPv6 |
| --- | --- | --- |
| OVN 节点 | 10.91.0.0/24 | fd88:91::/64 |
| VIP | 10.92.0.40 | fd88:92::40 |
| K3s Pod CIDR | 10.44.0.0/16 | fd88:44::/56 |
| K3s Service CIDR | 10.45.0.0/16 | fd88:45::/112 |

[M4A.5](../experiments/m4a5/README.md) 与 [M4A.6](../experiments/m4a6/README.md) 在临时节点安装三个 NAT CRD。测试程序置于 `/srv/m4a2-nat`，在 `/run/m4a2` 下按仓库相对路径准备 `internal/controller` 和 `config/examples/claim-consumer.yaml`。两个根目录权限 0700。仅在临时节点内提供权限 0600 的 `kubeconfig`、`cluster-uid`、`api` 和 `ca.crt`，核对回环 API 及 kube-system UID。确认每个检查点后才能放行下一步。

详细的历史拓扑与夹具操作保存在整理前的提交 `bd13ab7`，例如 `git show bd13ab7:docs/m4a2-lab.md`。旧版脚本仅适用于对应实验环境。

## 收尾与交接

先核清实验映射、迟到请求、风险、PF 规则及 Claim 释放结果。观测失败时隔离 WAN，保留可恢复现场，禁止强拆 Finalizer。正常退出后销毁临时网关、集群、授权、信任、磁盘和网络。重跑开头的检查，复核常驻状态，记录配对版本、通过范围、失败项和收尾结果。
