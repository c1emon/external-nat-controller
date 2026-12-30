# External NAT Controller 路线图

首版目标为 **1.0.0**，配对单台 [OPNsense 网关](docs/opnsense.md)。两种部署方式共用同一程序和 Lease。两仓 1.0.0 发布草稿已在隔离环境完成定向补验，结论限定于实测范围，未正式发布。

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
| [M5A 首版联合验收](docs/m5a.md) | 用配对制品验证部署、真实业务、故障恢复、维护和退役 | 1.0.0 草稿定向补验限定通过 |

## 发布前

1. 按[发布手册](docs/release.md)核对配对提交、LB v0.4.0 依赖、安装清单、镜像、二进制、插件包和校验信息。
2. 对照 [M5A](docs/m5a.md) 确定变更影响，制品有变化时另行授权隔离复验，记录限制及清理结果。
3. 确认验收结论与实际制品一致，经人工批准后发布。实际部署仍需现场[接入验证](docs/operations.md#接入验证)。

多网关、跨网关交接和 OpenWrt 后置。[网关选型](docs/gateway-api-validation.md)与 [PCP 实验](docs/pcp-lab.md)只保留研究结论，首版没有协议自动回退。
