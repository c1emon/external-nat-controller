# External NAT Controller 路线图

2026-12-30，[External NAT Controller 1.1.0](https://github.com/c1emon/external-nat-controller/releases/tag/v1.1.0) 正式发布，继续配对 [OPNsense 插件 1.0.0](https://github.com/c1emon/opnsense-external-nat/releases/tag/v1.0.0)，无需重装插件。集群内和 VM 部署共用同一程序和 Lease，每套部署管理单台 [OPNsense 网关](docs/opnsense.md)。

[Gateway API v1](docs/gateway-api.md) 已定版，沿用两端 1.0.0 的线上协议。Controller 与插件独立发版，Kubernetes NAT 资源仍为 `v1alpha1`。

1.1.0 的 Chart 增加[调度、更新策略与外管身份](docs/install.md#集群内调度与身份)，CLI 增加[Claim 退出诊断](docs/operations.md#协作退出诊断)。旧 VM 使用默认 SA 时须先完成[身份交接](docs/install.md#升级和重装)。

## Controller 开发阶段

| 阶段 | 已实现的主流程 | 设计与操作 |
| --- | --- | --- |
| C1 | 注册 CRD，校验策略和网关声明 | [资源契约](docs/api.md) |
| C2 | 选择 Service VIP，展开端口，按授权仲裁冲突 | [业务调谐](docs/c2-design.md) |
| C3 | 保护目标端点，提交静态映射，核清后释放 | [端点保护](docs/c3-design.md) |
| C4、C5 | 持久化未决操作，接管时核验旧主和迟到请求 | [恢复设计](docs/c4-c5-design.md) · [Claim 协作](docs/claim-design.md) |
| C6 | 协调双栈、多入口和动态地址，逐项回写结果 | [地址组](docs/external-addresses.md) · [映射生命周期](docs/lifecycle.md) |
| C7 | 集群内与 VM 部署、准入、主备、CLI、监控和制品 | [交付设计](docs/c7-design.md) · [安装](docs/install.md) · [运维](docs/operations.md) |

## 联合验收节点

[验收说明](docs/acceptance.md)列出本地回归方法和核心判据。下表各阶段使用的版本和环境不同，结论限于对应记录。

| 阶段 | 核心流程 | 结论 |
| --- | --- | --- |
| [M1 契约](contracts/gateway/v1/examples/README.md) | 对照两端样例，核实创建、拒绝、丢响应和删除 | 两端契约对照完成 |
| [M2 静态入口](docs/m2.md) | 从 Service 到 IPv4 TCP DNAT，验证竞争、撤销和再申请 | 隔离通过 |
| [M3 故障恢复](docs/m3.md) | 中断、重启、旧主隔离、清理及真实 LB 同址交接 | 单网关 IPv4 TCP 隔离通过 |
| [M4A 双栈与动态地址](docs/m4a-acceptance.md) | UDP、IPv6、直连切换、共享、额度及换址 | 单网关限定通过 |
| [M5A 首版联合验收](docs/m5a.md#最终制品定向补验) | 用配对制品验证部署、真实业务、故障恢复、维护和退役 | 1.0.0 定向补验限定通过 |
| [1.1.0 定向验收](docs/m5a.md#controller-110) | 带映射滚动升级、VM 接管、预建身份和 Claim 退出 | 单节点 K3s 与 amd64 网关限定通过 |

## 正式发布与后续工作

已发布双架构镜像、Helm OCI Chart 和 GitHub Release 附件。详见[发布记录](docs/release.md)和[安装指南](docs/install.md)。M5A 结论限于实测范围，部署时仍需完成[接入验证](docs/operations.md#接入验证)。发布流程已移除旧提交例外，后续版本须在发布前保持草稿目标与默认分支 HEAD 一致。

多网关、跨网关交接和 OpenWrt 后置。[网关选型](docs/gateway-api-validation.md)与 [PCP 实验](docs/pcp-lab.md)只保留研究结论，首版没有协议自动回退。
