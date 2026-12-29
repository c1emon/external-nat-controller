# M5A 单网关联合验收

2026-12-29，**最低方案限定通过**。使用本地候选制品，一次性隔离网络内运行，未连接生产。结论限下列组合。未运行远程工作流、创建草稿或发布。发布前须核对最终制品及配对源码，有差异时复验受影响路径。

**复审后变更**　后续的退役收尾、恢复保护、清理轮状态、Claim 消费契约、CLI、指标和发布检查仅做本地验证。下列摘要和实测结果只对应原候选。再次获得授权后，须用配对的新制品复验受影响路径。

## 候选与环境

- Controller v1.0.0 在 ca693bc 基础上修复正常退役后重新打包，运行代码对应 8c9bd07。最终测试重构只改测试文件。核对 Controller 清单中 12 项摘要及插件包摘要，实际运行 Linux amd64 镜像、VM 二进制与 CLI。OCI 归档 SHA256 为 `5e43b586c0ffefbe46c54aafc403c95fa9334fa14f6cb8cb1c8b2a8a7a64c09b`，Controller Linux amd64 归档为 `65d4258a866cfb12865683b28338bd935e7362fd6df2944f37ac56bc038154fc`。
- [插件 49b1a8d 与 pkg 记录](../../opnsense-external-nat/docs/m5a.md)。OPNsense 26.7 CE Nano amd64 KVM，真实 HTTPS、SQLite v11、PF 和 VNET 回显后端。采用 1.0.0 原始资格表。仅调整隔离测试夹具的版本门槛和后端布线。
- K3s v1.37.4 单节点、独立 Linux VM。集群为 IPv4，独立模式手动提供双地址 LoadBalancer 状态。双栈结果指网关和后端流量。端口 56301，单网关额度显式设为 4 条声明、4 个入口。每批最多 8 项、16384 字节，读写超时 10 秒和 30 秒，实验检查间隔 3 秒。沿用 [P8B](../../opnsense-external-nat/docs/p8b-device.md) 的默认参数与容量边界。

## 实测结果

| 场景 | 观察 |
| --- | --- |
| 安装与权限 | Helm 双副本，独立 ServiceAccount。集群外改用 VM kubeconfig、systemd 和 HTTPS URL，停旧部署后再启动新部署。两端就绪、准入 dry-run、Lease 和设备调谐均成功。集群内身份无权读取 default 命名空间 Secret |
| 证书与凭据 | 核对设备叶证书指纹和 CA。替换自备 Webhook TLS Secret 后两个原 Pod 均提供新序列号，准入成功。设备更换只具 Gateway Read/Write 的账号，更新同一绑定 Secret，撤销旧账号后业务继续 |
| 主备与监控 | 业务中滚动更新，持有者变化，曾短暂 GatewayUnknown，随后四项 Ready。无未决轮次时暂停主进程 11 秒，备实例接管，恢复旧进程后其容器重启，指标为一主一备。检查了两个 Pod、指标 Service 和事件。无默认路由的临时节点为指标 ClusterIP 添加了单地址本机路由。未测 cert-manager 或 Prometheus 长期采集 |
| 独立模式 | CLI 非交互确认许可。创建前 TCP/UDP 各三条路径均阻断。双栈 DNAT 只开放四条授权路径。IPv6 切为 Firewall 再切回，分别验证新路径回显、旧路径阻断、IPv4 保持可达。VM 接管后再次切换。紧急停用、隔离恢复与撤单见插件记录 |
| 协作模式 | 安装 LB v0.4.0（9094364）CRD、消费者补丁、Deny 绑定和权限，启用 claimAccess。临时测试程序运行该版 Manager 和 Reconciler，用 watchLB 内存 Store 替代 Incus。真实 K3s 上 TCP、UDP 分别 Reserved / Confirmed / Protected，两项 Ready。断开管理回程并删除原 Service，同址后继保持 Pending，原入口仍到原后端。撤单并恢复管理链路，两项分别观察到 ReleaseComplete，Claim 清零，后继获得 VIP，旧入口新流均阻断 |
| 正常退役 | 重建两条协作映射。伪终端输入 yes 全局冻结，CLI 等待 1ms 超时，按返回名称查询原 Action 已成功。设备永久退役后六条路径阻断，仍有引用时删除 Gateway 的 dry-run 被拒。删除 Mapping 后 Claim、映射记录清零，设备退役锁保留，Controller 自动置 Retired。正常删除 Gateway 和 Service，移除协作策略后 claimRequester 回到 none。未强拆 Finalizer |

## 修复与证据边界

正常退役没有暂停事件，原流程无法发起事件专用 Retire。现在仅在全局冻结、设备 status 和 observe 同版且完整证明退役、无引用、无残留责任及未决风险时确认完成。异常暂停仍须显式 Retire。见[退役流程](operations.md#停机与退役)。两轮独立复审后通过 Go 全仓测试、竞态测试、vet，以及接入、暂停退役、设备退役、证据边界和冻结定向回归。另有本地 envtest 的准入、失租、恢复、Claim 与证书测试。

本轮未重跑真实 OVN 转发或跨主机旧连接交接，历史证据见 [M3](m3.md)。未重跑 [M4A](m4a-acceptance.md) 全部 Dynamic、共享、容量矩阵。未证明任意网络分区的恢复时限、跨正式版本迁移、其他架构原生运行或生产容量。

临时虚机、项目、网络、后端、账号与远端工作目录清理完毕。复核常驻 K3s Ready、LB 1/1、lab-hold 仍为 10.90.0.40 Confirmed Protected、单监听回显 lab-A、双族转发均为 0。
