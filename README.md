# external-nat-controller

让 Kubernetes 应用通过 `NATMapping` 自定义资源引用已有的 `LoadBalancer` Service，申请公网入口。多个服务可以共用一个公网 IPv4 地址，各自申请需要的 TCP 或 UDP 端口。平台管理员在 `NATGateway` 上按目标 VIP 网段配置 IPv6 防火墙放行或 DNAT。目标 IPv6 地址未匹配任何规则时，控制器报错并拒绝该项申请。

**当前首版需求采用网关原生 API、持久化规则和持续调谐。** 首批范围为 OPNsense 和 OpenWrt，VyOS 用作对照。尚无可部署的控制器，隔离 VM 结果不代表真实网关接入通过。见[正式需求基线](docs/requirements.md)及[相对 PCP 版的变化](docs/gateway-baseline-changes.md)。

## 阅读入口

| 想了解的内容 | 文档 |
| --- | --- |
| 如何申请映射、配置授权和限制规模 | [资源与策略契约](docs/api.md) |
| 如何选择公网地址、配置多地址与动态组的 Native 或 Exact 匹配 | [公网地址组](docs/external-addresses.md) |
| 创建、冲突、恢复与清理 | [映射生命周期](docs/lifecycle.md) |
| 如何确认设备提交、读取状态和处理共享网关 | [网关适配与入口状态](docs/gateway-adapter-design.md) |
| 共享 VIP 时如何防止端口被提前接管 | [VIP 保留协议](docs/vip-reservation.md) |
| PCP 的限制及已有实验结果 | [协议约束](docs/pcp.md) · [Debian 实验](docs/pcp-lab.md) · [OPNsense 实验](docs/pcp-opnsense-validation.md) · [复现步骤](experiments/pcp/README.md) |
| 安装、主备、准入、CLI 与监控 | [部署与运维](docs/operations.md) |
| 如何选择验收场景 | [验收分层与场景索引](docs/acceptance.md) |
| 持久化、重试和接管的候选实现 | [技术设计参考](docs/implementation-notes.md) |

## 一个例子

集群中有两个已分配内网虚拟 IP（VIP）的 Service。平台管理员用集群级 `NATGateway` 自定义资源配置边界网关。每个 `NATMapping` 引用一个网关和一个目标 Service，声明要公开的端口。DNAT 可按地址族指定管理员配置的地址组，省略时使用默认组。组内所有合规地址逐项申请，下例使用仅含一个 IPv4 地址的默认组。同一 Service 需要通过多个网关发布时，应用为每个网关各创建一份 `NATMapping`。控制器分别在 `NATGateway.status` 和 `NATMapping.status` 中报告网关状态和映射结果。

| 公网入口 | 边界网关的 DNAT 目标 | 用途 |
| --- | --- | --- |
| `203.0.113.10:8443/TCP` | `192.0.2.10:443/TCP` | Web 服务 |
| `203.0.113.10:51820/UDP` | `192.0.2.11:51820/UDP` | VPN 服务 |

以上均为文档示例地址。DNAT 默认要求公网地址，管理员可按网关[显式允许私网及共享地址](docs/api.md#dnat-公网地址)。删除 Web 服务的映射声明时，应只撤销第一条映射。内网访问和第二条映射应保持可用。

## 与其他控制器的分工

| 组件 | 管理的资源 |
| --- | --- |
| 内网负载均衡控制器，例如 incus-lb-controller | 分配或绑定 VIP，维护监听器和后端，向 Service 发布地址 |
| external-nat-controller | 核对资格、管理自有规则、报告配置、提交及运行证据，协调端点保护 |
| 下游消费者，例如 Portolan | 选择所需证据与时效，按自身策略使用或撤回结果。DNS 为可选集成 |

不同 Service 可以共享内网 VIP。协作模式下，负载均衡控制器按 **VIP、协议和 Service 端口** 确认保留与释放。独立模式由管理员提供同等保护。两种模式都允许 Service 先删除。详见[保留单位](docs/vip-reservation.md#保留单位)。

网关自行管理连接状态。管理员在 `NATGateway` 声明功能和匹配方式，负责接入验证、维护隔离和环境变化后的复验。CLI 负责查询及许可、冻结、恢复等运维操作。控制器只处理受管范围内的映射，单条故障默认只影响该条及其依赖的端点。详见[故障处理](docs/requirements.md#故障处理)。

## 首版交付计划

默认在集群内以 Deployment 运行，也支持集群外 VM。默认单副本，按需用 Kubernetes Lease 选主。计划提供 Helm Chart、原生 YAML、独立 CRD 清单、Linux 控制器、Linux 和 macOS 的 `kubectl ext-nat` 插件、状态查询及监控指标。安装方式、架构和管理命令见[部署与运维](docs/operations.md)。

## 验证与历史资料

- [多厂商隔离实验](docs/gateway-api-validation.md) · [OPNsense 专项](docs/opnsense-api-validation.md) · [复现步骤](experiments/gateway-api/README.md)。
- [PCP](docs/pcp.md) 保留为租约型协议参考。可用 `git show requirements-v1:docs/requirements.md` 查看原冻结基线。首版没有 PCP 自动回退。
