# M5A 单网关联合验收

## Controller 1.1.0

2026-12-30，[构建 52709810014](https://github.com/c1emon/external-nat-controller/actions/runs/52709810014) 的草稿 503637431（`e136c76`）在隔离环境定向验收通过。[正式版](release.md#controller-110)沿用这批制品。复用 OPNsense 插件 1.0.0 正式包（`a038648`）及 LB v0.4.0（`9094364`）。

| 验收文件 | SHA256 |
| --- | --- |
| Controller 1.1.0 `SHA256SUMS` | `5cde4fdd91dd2933c209c52911b81e455ac6bb80fe7b075dbdc59ce0ed499988` |
| `controller-image.oci.tar` | `1b0b6358e1fd96c2358dcb164a2666ae12932c3d5d55acabcbf2e16e3b098e2d` |
| `external-nat-controller-1.1.0.tgz` | `66d3e1049ec5e011ff4cf9b43a4a8b9f953982d3f7b98329231fc2c3b8104550` |
| `os-external-nat-1.0.0.pkg` | `173daf946069875a358e38a9202a0eb529e909ab739b70d9520675273a7e3bb8` |

环境为单节点 K3s v1.37.4+k3s1、独立 Debian 13 VM 和 OPNsense 26.7 Nano，均为 amd64。使用 Helm v4.3.3、自备 Webhook TLS、真实 HTTPS、PF 和 VNET 后端。另在 macOS arm64 上核对手动安装和离线 Krew 安装的 CLI，二进制一致。

1. **滚动升级**。在 1.0.0 上确认 IPv4、IPv6 的 TCP 和 UDP 四条映射均 Ready。更新三个 CRD 并用 Helm 原地升级双副本。Lease 换主后指标为一主一备，交接期间的未决轮次和调谐警告随后消退。网关、映射、SA、凭据、策略快照和责任 Secret 的 UID 均未变化。升级中和升级后抽测四条路径的新连接均收到回显。
2. **VM 接管**。停用集群内副本后，独立 VM 使用原专用 SA、短期 kubeconfig 和 systemd 接管。Webhook 改用 HTTPS URL，准入 dry-run 成功，四条路径均能回显。撤单后设备用量归零，PF 锚点验空，四条路径的新流均阻断。
3. **Claim 退出**。启用 LB 两项 Deny 绑定，确认协作映射的 TCP、UDP 两项 Ready。无 Secret 读取权限的 CLI 查到两项阻塞，指定错误 requester 时数量未知，缺少必要读取权限时报错。断开设备管理链路后撤单，Mapping 的 Finalizer 与两个 Claim 均保留。恢复后两项都取得对应代次的 Released 回执并删除。Claim 清零时 requester 仍绑定。撤销协作策略后，Controller 自动写回 `none`。核清未决轮次、端点风险和责任记录后才关闭访问、撤销消费者授权。
4. **身份与清理**。Controller 拒绝名为 `default` 的 SA。保留原 Helm SA，另用 Chart 渲染并应用预建专用 SA 配置。两个 Pod 就绪，预建 SA 的 UID 未变，网关读取和准入正常。停写后清除实验账号和授权，核实 PF 为空，销毁临时环境。

**范围限制。** 独立模式手工提供双栈 VIP。LB Manager 和 Reconciler 使用真实 K3s，Incus 使用内存 Store。未验证真实 OVN、多节点故障、原生 arm64 Controller、Helm 所有权移交或完整回滚。连接抽测不能证明全程零中断。

## Controller 1.0.0

**[1.0.0 正式版](release.md)沿用定向补验限定通过的制品。见[最终制品定向补验](#最终制品定向补验)。** 2026-12-29 使用本地 v1.0.0 候选，Controller 运行代码对应 `8c9bd07`，配对[插件 `49b1a8d`](https://github.com/c1emon/opnsense-external-nat/blob/main/docs/m5a.md)。12 月 29 日仅核对原制品摘要，未运行远程工作流，原结论不自动延伸至新制品。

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

## 最终制品定向补验

2026-12-30，使用 [Controller 构建 52635476214](https://github.com/c1emon/external-nat-controller/actions/runs/52635476214) 的草稿 503184479（`5fb8a39`），配对[插件构建 52635485295](https://github.com/c1emon/opnsense-external-nat/actions/runs/52635485295) 的草稿 503164404（`a038648`）。两仓附件与各自 Actions 产物一致，复验前再次校验。以下均为 SHA256。

| 对象 | 摘要 |
| --- | --- |
| Controller SHA256SUMS | `ebaba58459ddb1f3f209920c7047e7d1d1b19c9767799323ac30348a24575dce` |
| OCI 归档 | `07d14ee91a61a7acc993d40cb721dfb0db360b225dbeddab56eace6437ec9edf` |
| Linux amd64 Controller 归档 | `6b58fd8e44c4ff3a176d6d458075661ed1d4918fa218e4dfbc3d07299e7cfd49` |
| 插件 pkg | `173daf946069875a358e38a9202a0eb529e909ab739b70d9520675273a7e3bb8` |

在临时 K3s v1.37.4+k3s1 和独立 Linux VM 上使用 amd64 制品。网关、后端和额度同原验收。按以下顺序检查真实 HTTPS、PF、新流与后端标记。

1. Helm 双副本启动，越权读取 default Secret 被拒。接入前六条路径阻断。确认许可后双栈 TCP/UDP DNAT 四项 Ready，IPv6 切换 Firewall 并切回，每次旧路径均阻断。滚动换主后指标一主一备。macOS arm64 上手动与离线 Krew 安装所得 CLI 相同，版本和帮助一致。
2. 通过隔离夹具注入端口事件，受影响入口停止，设备拒绝退役。设备提交 Resume（41 → 42）后丢弃排队回包并断开管理回程。原 Action 保持 PendingVerification，重连后读回完成。同一时间独立的 ViolationEvidence 仍阻止恢复，核实后单独解除，四项 Ready。
3. 撤销 IPv4 UDP 资格仅停止该入口，另三项可达。清理后改测 Dynamic UDP，换址后旧入口撤净，稳定期内两址阻断，后续巡检开放新址。逻辑 ID 和版本 52 不变。
4. 停旧副本后，VM 以独立 ServiceAccount、kubeconfig、systemd 和 HTTPS 准入接管。LB v0.4.0 两项 Deny 绑定生效，消费者可 update、不可 patch。两项 Claim 受保护时断管理回程并删原 Service，同址后继等待，撤单保留 Finalizer。恢复后 TCP、UDP 均观察到 ReleaseComplete，保护清零后后继获址，原入口阻断。
5. 重建双协议业务，按[插件记录](https://github.com/c1emon/opnsense-external-nat/blob/main/docs/m5a.md)换包和隔离恢复。先见 0/2 且两个 Claim 受保护，解除停用并复核后恢复 2/2。冻结整机并中断管理回程，撤单时删除网关被拒。停写并核清轮次后在设备退役。VM 新任期先记录设备退役，再将用量从 2 清至 0，Claim 清零，指标从 retiring 转为 retired，Ready 保持 0。正常删除 Gateway 和 Service，停写并撤销凭据。

隔离资源已清理。常驻 K3s Ready、LB 1/1、原 Claim Confirmed Protected、单监听及回显正常，主机双族转发关闭。

**范围限制。** LB Manager 和 Reconciler 使用真实 K3s，Incus 为内存 Store，转发由独立 VNET 后端验证。独立模式手工提供双栈 VIP。设备退役状态回退、Resume 丢回执后紧接退役等交错由本地替身和 envtest 覆盖，13 项定向测试通过。实机分开验证回执丢失和清理中退役，未回滚已退役设备。未重测真实 OVN、完整共享矩阵、其他架构的 Controller 原生运行、跨版本迁移、生产容量及分区恢复时限。
