# external-nat-controller

让 Kubernetes 应用通过 `NATMapping` 自定义资源引用已有的 `LoadBalancer` Service，申请公网入口。多个服务可以共用一个公网 IPv4 地址，各自申请需要的 TCP 或 UDP 端口。平台管理员在 `NATGateway` 上按目标 VIP 网段配置 IPv6 防火墙放行或 DNAT。目标 IPv6 地址未匹配任何规则时，控制器报错并拒绝该项申请。

**首版联合交付 Controller 和单网关 OPNsense 插件。** Controller 使用[统一 Gateway API](docs/gateway-api.md)提交逻辑映射，插件在持续授权下自主跟随接口地址，核对实际转发。三种 NAT 自有资源使用 `external-nat.clemon.icu/v1alpha1`。协作模式消费 LB 提供的 [VIPReservationClaim](docs/claim-design.md)，纯独立模式无需安装 Claim。已完成 [C1 本地验证](docs/acceptance.md#c1-本地结果与-p1-对照)，以及 [C2 隔离业务决策验证](docs/acceptance.md#c2-本地验证结果)。已用[隔离环境验证 C3 静态闭环](docs/acceptance.md#c3-本地验证结果)，并通过了[M2 静态 IPv4 联验](docs/m2.md)。[C4、C5 的恢复和共享端点保护](docs/c4-c5-design.md)已在本地隔离环境验证。[M3 单网关恢复和真实 LB 同址交接](docs/m3.md)已通过 IPv4 TCP 隔离联测，[M5A 最低方案](docs/m5a.md)限定通过，1.0.0 尚未发布。见[首版需求](docs/requirements.md)。

[M4A 整体验收](docs/m4a-acceptance.md)在单网关 OPNsense 隔离场景限定通过，覆盖双栈、多入口和动态地址。[1.0.0 候选源码](docs/acceptance.md#100-候选本地准备)已按限定矩阵配置构建资格，新库默认不授权。M5A 后的修复仍需用新制品复验。OpenWrt、多网关及跨网关交接后置。

## 阅读入口

| 想了解的内容 | 文档 |
| --- | --- |
| 候选制品、草稿与人工批准 | [发布手册](docs/release.md) |
| 当前进度、下一步开发任务和各阶段验收条件 | [首版开发路线图](ROADMAP.md) |
| IPv4 TCP 和 UDP 同号联测、重启与独立撤销 | [M4A.1d 结果](docs/m4a1.md) · [M4A 开发交接](docs/m4a-handoff.md) |
| 双栈 VIP 与 IPv6 静态 DNAT | [M4A.2a 至 2e 本地结果](docs/m4a2.md) · [2f 隔离联测](docs/m4a2-lab.md) |
| IPv6 Firewall 直连及双向切换 | [M4A.3 契约、升级与本地验证](docs/m4a3.md) · [3g 与 3h 隔离联测](docs/m4a3-lab.md) |
| 静态多地址、多端口、范围与额度 | [M4A.4a 至 4g 本地开发与跨仓验证](docs/m4a4.md) · [4h 固定设备与 4i 正式 LB 联测](docs/m4a4-lab.md) |
| 动态地址发现、断联首次开放和逐址保护 | [M4A.5 本地与跨仓验证](docs/m4a5.md) · [5g 初测](docs/m4a5-lab.md) · [5g 固定后端通过](docs/m4a5-r5.md) · [5h 正式 LB 通过](docs/m4a5-h.md) |
| 复用 lab-host、找联测记录、重建临时网关与双栈环境 | [隔离实验室手册](docs/lab-host.md) |
| C2 如何计算静态映射、处理竞争并交给 C3 | [业务调谐工程设计](docs/c2-design.md) |
| C3 如何保护端点、核实写入和移交释放责任 | [端点保护与静态映射闭环设计](docs/c3-design.md) |
| C4、C5 如何恢复操作、切主和交接共享端点 | [恢复、接管与端点保护](docs/c4-c5-design.md) |
| 如何申请映射、配置授权和限制规模 | [资源与策略契约](docs/api.md) |
| 如何选择公网地址、配置静态成员与动态跟随 | [公网地址组](docs/external-addresses.md) |
| 创建、冲突、恢复与清理 | [映射生命周期](docs/lifecycle.md) |
| 如何确认设备提交、读取状态和处理共享网关 | [网关适配与入口状态](docs/gateway-adapter-design.md) |
| OPNsense 的安装条件、双层授权、独立提交和恢复 | [Controller 接入契约](docs/opnsense.md) · [共用样例](contracts/gateway/v1/examples/README.md) |
| 共享 VIP 时如何防止端口被提前接管 | [VIP 保留协议](docs/vip-reservation.md) |
| PCP 的限制及已有实验结果 | [协议约束](docs/pcp.md) · [Debian 实验](docs/pcp-lab.md) · [OPNsense 实验](docs/pcp-opnsense-validation.md) · [复现步骤](experiments/pcp/README.md) |
| 安装、主备、准入、CLI 与监控 | [部署与运维](docs/operations.md) |
| 如何选择验收场景 | [验收分层与场景索引](docs/acceptance.md) |
| 持久化、重试和接管的候选实现 | [技术设计参考](docs/implementation-notes.md) |

## 一个例子

集群中有两个已分配内网虚拟 IP（VIP）的 Service。平台管理员用集群级 `NATGateway` 自定义资源配置边界网关。每个 `NATMapping` 引用一个网关和一个目标 Service，声明要公开的端口。DNAT 可按地址族指定管理员配置的地址组，省略时使用默认组。静态成员逐项申请，动态组提交一次持续授权，下例使用仅含一个 IPv4 地址的默认组。同一 Service 需要通过多个网关发布时，应用为每个网关各创建一份 `NATMapping`。控制器分别在 `NATGateway.status` 和 `NATMapping.status` 中报告网关状态和映射结果。

| 公网入口 | 边界网关的 DNAT 目标 | 用途 |
| --- | --- | --- |
| `203.0.113.10:8443/TCP` | `192.0.2.10:443/TCP` | Web 服务 |
| `203.0.113.10:51820/UDP` | `192.0.2.11:51820/UDP` | VPN 服务 |

以上均为文档示例地址。DNAT 默认要求公网地址，设备管理员可在插件中[显式允许私网及共享地址](docs/api.md#dnat-公网地址)。删除 Web 服务的映射声明时，应只撤销第一条映射。内网访问和第二条映射应保持可用。

## 与其他控制器的分工

| 组件 | 管理的资源 |
| --- | --- |
| 内网负载均衡控制器，例如 incus-lb-controller | 分配或绑定 VIP，维护监听器和后端，向 Service 发布地址 |
| external-nat-controller | 选择目标、仲裁与授权，提交入口差异，核实设备结果并协调端点保护 |
| 网关插件 | 持久化声明，检查本地授权、容量及共享能力，管理实际入口，执行本地保护并提供规范化结果 |
| 下游消费者，例如 Portolan | 选择所需证据与时效，按自身策略使用或撤回结果。DNS 为可选集成 |

不同 Service 可以共享内网 VIP。协作模式下，负载均衡控制器按 **VIP、协议和 Service 端口** 确认保留与释放。独立模式由管理员提供同等保护。两种模式都允许 Service 先删除。详见[保留单位](docs/vip-reservation.md#保留单位)。

网关自行管理连接状态。管理员在 `NATGateway` 配置业务授权，在插件配置地址策略和设备能力，负责接入验证、维护隔离和环境变化后的复验。CLI 负责查询及许可、冻结、恢复等运维操作。控制器只处理受管范围内的映射，单条故障默认只影响该条及其依赖的端点。详见[故障处理](docs/requirements.md#故障处理)。

## 首版交付计划

[C7.1 设计](docs/c7-design.md)确定两端首版目标为 1.0.0。集群内 Deployment 和集群外 VM 均支持单实例与主备。计划交付 Helm Chart、原生 YAML、独立 CRD 清单、Linux 控制器、Linux 和 macOS 的 `kubectl ext-nat` 插件、状态查询及监控指标。安装方式、架构和管理命令见[部署与运维](docs/operations.md)。

OPNsense 首版面向经验证的 26.7 Community Edition 补丁版本。网关插件由管理员[单独安装和升级](docs/operations.md#opnsense-插件安装与维护)，与控制器运维 CLI 分开管理。OPNsense 仅使用精确地址匹配，不自动回退到普通防火墙 API。

## 验证与历史资料

- [相对 PCP 版的变化](docs/gateway-baseline-changes.md) · [OPNsense 插件接入变更记录](docs/opnsense-controller-changes-draft.md)。
- [防火墙挂载实验](docs/opnsense-firewall-hooks.md) · [地址诊断](docs/opnsense-ipv6-discovery.md) · [补充验证](docs/gateway-followup-validation.md)。已有隔离 VM 结果不证明完整插件、控制器联动或真实网关已验收。
- [多厂商隔离实验](docs/gateway-api-validation.md) · [OPNsense 专项](docs/opnsense-api-validation.md) · [复现步骤](experiments/gateway-api/README.md)。
- [PCP](docs/pcp.md) 保留为租约型协议参考。可用 `git show requirements-v1:docs/requirements.md` 查看原冻结基线。首版没有 PCP 自动回退。

## 本地开发

使用 Go 1.27.5。运行 `make build` 构建 Manager 入口，`make cli` 构建[运维插件](docs/operations.md#管理员操作入口)，`make generate` 生成 API 代码和 CRD，`make test` 运行单元测试，`make integration` 用 setup-envtest 获取 Kubernetes 1.37.0 并启动隔离测试。首次运行需要下载依赖。协作集成测试默认从同级 incus-lb-controller 仓库读取配置，其他布局可设 `LB_CLAIMS_DIR` 为该仓库 `config/claims` 的绝对路径，并保留相邻的 `config/examples`。单仓构建、单元测试与纯独立用例不需要这些材料。测试不使用现有集群。

如已安装 1.37.0 的 envtest 程序，将 `KUBEBUILDER_ASSETS` 设为包含 kube-apiserver、etcd 和 kubectl 的目录，`make integration` 会直接使用该目录。测试在隔离 API Server 注册 `/validate` Webhook，并使用合成凭据和本地 TLS 替身。

**C7.2 的正式入口具备真实设备写入能力。** 不要直接在已有集群试运行。必须显式提供 `--gateway`、`--controller-user` 和 `--cert-dir`，见[启动与主备](docs/operations.md#c72-启动参数)。C7.3 [准入与权限](docs/operations.md#准入状态和故障处置)测试还需本机 Helm。C7.4 已提供[本地构建与安装流程](docs/install.md)和 [VM 服务示例](deploy/vm/README.md)。镜像标签 dev 仅作占位，尚未发布正式制品。C7.6 已提供[监控指标、事件及告警示例](docs/monitoring.md)。
