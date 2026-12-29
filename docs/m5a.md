# M5A 单网关联合验收

**原候选最低方案限定通过，复审修复待联验。** 2026-12-29 使用本地 v1.0.0 候选，Controller 运行代码对应 `8c9bd07`，配对[插件 `49b1a8d`](../../opnsense-external-nat/docs/m5a.md)。已核对原制品摘要。未运行远程工作流或发布，结论不自动延伸至新制品。

## 环境与流程

一次性隔离网络内使用 OPNsense 26.7 CE Nano amd64、真实 HTTPS、SQLite v11、PF 和 VNET 后端。单节点 IPv4 K3s 与独立 Linux VM 分别运行 amd64 制品。独立模式手工提供双地址 LoadBalancer 状态，双栈仅指网关与后端流量。实验额度为 4 条声明、4 个入口。

| 步骤 | 核心操作与实测结果 |
| --- | --- |
| 安装和权限 | Helm 双副本用独立 ServiceAccount，无法读取 default 命名空间 Secret。停旧部署后由 VM 通过 kubeconfig、systemd 和 HTTPS URL 接管。两种部署的准入 dry-run、Lease 和调谐均成功。 |
| 证书和账号 | 核对设备叶证书与 CA。轮换自备 Webhook TLS Secret，两个原 Pod 均提供新证书。更换设备 Read/Write 账号并更新同一绑定 Secret，撤销旧账号后业务继续。 |
| 转发和接管 | CLI 确认许可，先验六条路径阻断，再验证四条双栈 TCP、UDP DNAT。IPv6 切换 Firewall 并切回，旧路径阻断、IPv4 不受影响。滚动更新及无未决轮次时暂停主进程均发生接管，核对恢复后四项 Ready、指标一主一备及事件。 |
| 协作交接 | 安装 LB v0.4.0 的 Claim 资源、准入与权限，开启 claimAccess。核实双协议保护，断开管理回程并删原 Service，同址后继等待。撤单并恢复，观察两项 ReleaseComplete、Claim 清零、后继获址，旧入口新流均阻断。 |
| 正常退役 | 重建协作映射，全局冻结。CLI 等待超时时按名称查询原 Action。设备永久退役后验六条路径阻断，仍有引用时删除 Gateway 的 dry-run 被拒。撤 Mapping、核清 Claim 和日志，保留设备退役锁，确认 Retired 后正常删除 Gateway 与 Service，撤销协作权限。 |

[正常退役](operations.md#停机与退役)须全局冻结，status 和 observe 同版且完整证明退役，无引用、残留责任及未决风险。异常暂停仍须显式 Retire。不得强拆 Finalizer。

原验收结束时已清理临时资源，复核常驻 K3s、LB、Claim、监听回显和双族转发与基线一致。原制品摘要可在 `git show bd13ab7:docs/m5a.md` 查阅。

## 复审修复待验

退役收尾、恢复保护、清理轮状态、Claim 消费契约、CLI、指标和发布检查的后续修改仅做了本地回归。再次获准后，核对配对源码和新制品摘要，复验受影响路径，重点覆盖清理中进入退役、退役状态回退、Resume 回执丢失和 Claim 交接。证据不完整时继续保护。

协作试验在真实 K3s 上运行 LB 协调逻辑，Incus 用内存 Store 替代。真实 OVN 同址交接见 [M3](m3.md)，动态地址和共享见 [M4A](m4a-acceptance.md)。本轮未验证跨正式版本迁移、任意网络分区恢复时限、其他架构原生运行或生产容量。
