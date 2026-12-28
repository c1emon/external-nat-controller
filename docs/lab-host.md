# lab-host 隔离实验室手册

2026-12-28 复核 · [下一阶段](m4a-handoff.md) · [M2 固定后端](m2.md) · [M3 结果](m3.md)

**目前可直接使用的是单节点 IPv4 LB 实验室。** 复测 M3 要重建临时网关和 NAT 控制面。双栈测试保留了镜像、清单、探针及源码，需要恢复临时网络和独立 K3s 数据目录。三种环境没有同时运行。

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

正常基线为一个 Ready 节点、一个就绪 LB 副本、`lab-hold` 返回 `10.90.0.40 Confirmed Protected`、一个 80/TCP 监听，HTTP 返回 `lab-A`。NodePort 由 Kubernetes 分配，复测时读取实际值。若状态不符，先核实是否有人正在实验。不要删除原 Claim、手工改归属或把现有 VIP 当成空闲地址。

| 层次 | 现场配置 |
| --- | --- |
| 外层 | Debian 13 VM，16 vCPU、24 GiB、200 GiB。无外网默认路由，管理走 Incus agent。使用 KVM，离线材料在 `/srv/lab` |
| 内层网络 | Linux bridge `lab0` 为 10.88.0.1/24，物理上联 `LABUP`，OVN 路由器 10.88.0.2。10.89.0.0/24 和 10.90.0.0/24 均经该路由器静态转发，无真实 BGP |
| 内层节点 | `lab/k3s`，6 vCPU、8 GiB、40 GiB。网卡 enp5s0，10.89.0.10。K3s v1.37.4+k3s1、Incus 6.0.4 OVN。两层 VM 均自动启动 |
| 常驻 LB | `incus-lb-controller:38d0f24`，受限安装，VIP 池 10.90.0.40/31。Pod 通过 hostAliases 访问 lab-host:8443。TLS Secret 仅用于内层项目，按现场记录在 2027-12-27 到期前更新 |

外层和内层各有 `/srv/lab`。外层的 `README.md` 记录初装、启动顺序和历史故障。内层的 `claim.yaml`、`service.yaml`、`echo.yaml` 和 `lb.yaml` 对应常驻演示。早期 Service 准入策略渲染曾多出换行，后续已修正。使用匹配版本的清单，核实 Deny 绑定和策略类型，发现 admission-gap 时按 LB 运维文档处理。

## 复建临时网关

先决定验证哪层。普通 Go 测试和 [M3.1 envtest](m3.md#m31-隔离控制面)无需访问实验网关。设备实验在确认范围后单独进行。所有网卡、磁盘、客户端、授权和转发都限制在 lab-host 内，禁止桥接生产网络或复用生产 kubeconfig、网关或凭据。

1. 从相邻仓库 `opnsense-external-nat/tests/m2/README.md` 取得启动与隔离步骤，配套 `wan.json`、`backend.sh`、`pf-console`。原 M2 使用 QEMU TCG，lab-host 上的 M3 使用 KVM。准备一次性 OPNsense 26.7 Nano amd64 磁盘、独立 WAN 客户端和受限管理通道。历史盘及授权已销毁，先确认镜像与包可用。
2. M3 历史对照用 0.6.7 最终实验包，SHA-256 为 `1582600436058e8d3a0f05ffd10c5cf48caa3a6d86be0119e82f08f99c81fa4b`。同版本有不同能力的候选包。核实 TLS、Gateway API v1-d2、实际组合及专用 PF Anchor。该包只作 TCP 对照，UDP 联测须换成已实现、公布相应能力的 P5 构建。
3. WAN 客户端 10.40.0.1 访问 10.40.0.2:8443，M3.2 后端为 10.50.0.10 和 .11 的 TCP 443。先验证 A/B 标记不同、空入口不能访问、WAN 不能绕过网关直连后端。仅给临时 Controller 授予 Read、Write，PF 观察通道独立只读。设备不健康、保护未知、发现旧映射或检查失败时停止写入。
4. 按 [M2.2](m2.md#m22-真实网关接入)准备独立 envtest 1.37.0。原文编译示例针对 arm64，lab-host 内的隔离运行环境使用下方 amd64 构建。进入隔离环境的 `internal/controller` 目录按 [M3.2](m3.md#m32-隔离网关实验入口)设置 `ENAT_M2=recovery`，只运行 `^TestM2$`。这是实际设备写入入口，`full` 不包含 recovery。仅移除实验 NAT 控制面信任的网关 CA，保留数据面和独立观测。本次故障模型不覆盖物理断网。
5. [M3.3](m3.md#m33-真实-lb-与同址复用)另用独立 K3s、真实 OVN、LB 和带消费者 RBAC 的 NAT Manager 与 webhook。历史 VIP 为 10.90.0.42/32，不在常驻池内。上次的临时 Go 入口未随实验环境保留。复跑前应先补齐该入口、隔离身份和专用 VIP 范围，不能把 M3.2 的固定 IP 回填当作真实分配。保留两个后端进程，分别记录旧流、新流和合法 B 直连标记。

在本仓根目录仅编译测试二进制：

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go test -mod=readonly \
  -tags=integration,m2 -c -o bin/controller.test ./internal/controller
```

不要直接在 lab-host 默认网络运行这个二进制。[网络预检](../internal/controller/m2_test.go)要求独立网络内只有 lo 和已启用的 wan0，wan0 持有 10.40.0.1/24，无默认路由，`/run/m2` 权限为 0700。双栈 LB 冒烟使用另一套网络。

外层 `/srv/lab/m3-20261227/` 保留 UTC 记录。先读 README.md，按需核对 `m32.txt`、`joint*.txt`、`claim.log`、`svc.log`、`pfwatch*`、`probe*.log` 和 `a.log`、`b.log`。客户端 queued 仅表示提交发送，实收以服务端记录为准。收尾状态见 `pf-final.txt` 和 `lb-final.json`。不要上传原始日志、密钥、Secret 或来宾配置。

## 复建双栈 LB 冒烟环境

后续 NAT 联测优先使用 [M4A.2f 独立项目和新 VM](m4a2-lab.md)，保持常驻实验室在线。涉及直连时按 [M4A.3g 与 3h](m4a3-lab.md) 核实隔离的 IPv6 VIP 和经 OPNsense 的精确往返路由，不能直接套用 M4A.2 的 ULA。以下为早期单独验证 LB 时复用节点的历史方法。

外层目录 `/srv/lab/dual040/` 保存了 `README.md`、`controller.tar`、`echo.tar`、`echo.go`、`probe`、`probe.go`、`claims.yaml`、`lb.yaml`、`pod-a.yaml`、`pod-b.yaml`、`svc-a.yaml` 和 `svc-b.yaml`。这些文件配套使用，不要直接应用到常驻集群。

| 项目 | IPv4 | IPv6 |
| --- | --- | --- |
| lab0 和 LABUP 网关 | 10.88.0.1/24 | fd88:88::1/64 |
| labdual 上联下一跳（上次分配） | 10.88.0.3 | fd88:88::2 |
| OVN 节点网 | 10.91.0.0/24 | fd88:91::/64 |
| VIP 路由和测试地址 | 10.92.0.0/24，10.92.0.40 | fd88:92::/64，fd88:92::40 |
| K3s Pod CIDR | 10.44.0.0/16 | fd88:44::/56 |
| K3s Service CIDR | 10.45.0.0/16 | fd88:45::/112 |

1. 本方法会暂时中断常驻演示。先核实可独占内层 VM，保存 LABUP 配置、路由、网卡和 K3s 启动状态。停机并创建可恢复快照，确认快照可见后才切换网卡。不要改写原 K3s 数据库。
2. 保留原 IPv4 网段和路由，在 LABUP 增加表中节点网及 VIP 网的路由授权、IPv6 网关和独立的 IPv6 上联分配范围。上次使用 `fd88:88::2-fd88:88::20`。创建无 NAT 的双栈 OVN 网络 `labdual`，两族网关取各自节点网的首个地址。读取实际分配的上联地址，在 lab0 上分别添加节点和 VIP 静态路由，避免硬编码历史下一跳。
3. 复用内层 VM，临时将 eth0 接入 labdual，IPv4 为 10.91.0.10，IPv6 取实际全局地址。确认 IPv6 默认路由和 RA 可用。K3s 使用独立数据目录、表中两组 CIDR、双栈 node-ip 和 enp5s0，禁用内置 servicelb，节点标记 `incus-lb.clemon.icu/ingress=true`。离线导入 K3s airgap 包及两个 tar，检查 Node 的两个 InternalIP。
4. 依次准备 incus-lb-system、lb-test、仅实验项目可用的 TLS Secret，安装 claims.yaml 并等 CRD Established，再安装 lb.yaml。确认选主、Claim 同步、准入和运行镜像。正式 v0.4.0 的 amd64 摘要为 `sha256:65947cb1d77a387eee65f8c744ab7af19e012a47c8fb3be152fbce544a3bc05e`。
5. 在临时集群创建两个 Pod 并保留至结束。按下表分步操作。每次都在外层 `/srv/lab/dual040` 执行 probe。Service 名均为 `lb-test/dual`，直接请求两个 VIP，使用 RequireDualStack、Local 及 56301/TCP、UDP。

| 临时集群操作 | 外层检查 | 2026-12-28 的实测 |
| --- | --- | --- |
| 创建 svc-a.yaml，等待两族发布 | `./probe a` | 四组各 3/3，随机 48 字节和 A 标记，NodePort 31687 |
| 正常删除 Service，保留 A、B | 先核对 labdual 无 LB，再运行 `./probe off` | 四组各一次均无回包 |
| 创建 svc-b.yaml，核实新 UID 和两族归属 | `./probe b` | 四组各 3/3，仅 B 标记，NodePort 31548 |
| 删除 B 的 Service | 核实 LB 列表为空 | 无残留，未使用 Claim |

这轮只验证 LB，不能将上述 24 次回显计入 NAT 联验。后续 [M4A.1d](m4a1.md) 使用独立内层项目和临时 K3s 复验 IPv4 TCP、UDP 的 PF、Claim 与独立撤销。临时项目使用上述 IPv4 网段，复测前确认无重叠实验。

## 收尾与交接

先核清实验映射、端点、风险、PF 规则以及保护释放结果。观测失败时隔离 WAN，保留可恢复现场，禁止强拆 Finalizer。确认正常退出后销毁一次性网关、临时授权、信任和网络。复用 VM 时恢复原快照、网卡、LABUP 和路由，检查 K3s 已启用并启动。重跑开头的检查，确认原 Claim、LB 和 `lab-A` 恢复后才清理本轮快照。保留 lab-host、常驻 K3s 和脱敏记录。

上次已完成上述恢复，临时网关、labdual 与快照均不存在。后续每轮记录实际提交、包或镜像摘要、网络范围、通过项、失败项和收尾状态。单节点内部静态路由结果不能替代多节点、真实 BGP、公网或生产接管验收。
