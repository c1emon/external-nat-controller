# OPNsense 插件接入变更记录

2026-12-24 · 已纳入 [Controller 首版基线](requirements.md)。本页保留原调整清单的文档索引。后续以[正式接入契约](opnsense.md)及相关基线条款为准。[插件侧需求](opnsense-plugin-draft.md)仍为独立交付的草案。

| 现有位置 | 本次调整 | 保持不变 |
| --- | --- | --- |
| [README](../README.md)、[首版范围](requirements.md#首版需求)和职责表 | 区分网关原生扩展与 Controller 动态加载插件。增加独立安装、兼容范围、管理员单写保证、离线恢复风险和本地安全边界 | OpenWrt 独立适配，VyOS 为对照。PCP 和原生 API 实验、既有变更记录原地保留 |
| [资源契约](api.md#网关接入方案)、[公网策略](api.md#dnat-公网地址) | 删除 OPNsense 示例的 `filterSequence`，将 `tagPrefix` 的标签预留约定移到网关本地，保留逻辑接口选择。两个调用点固定尾部，按插件契约复核准入及接入条件。补充插件认证、兼容性与本地二次校验 | 四个 CRD、单网关引用、凭据保护、按 VIP 网段选模式及授权披露 |
| [地址组](external-addresses.md#匹配方式与换址) | OPNsense 动态组显式 Exact，拒绝 Native。静态地址同样精确匹配。分清暂时断线与明确失效，补充无关联申请时跨任期复用稳定结果的条件 | 给现有 Native 示例标明适用平台，保留通用组、默认组、静态成员及其他平台的 Native 规则 |
| [网关适配](gateway-adapter-design.md#两个内部操作) | 改用插件声明、逐项结果及提交时间、PF 证据，移除普通规则 UUID 与全局 Apply 假设。补入同 ID 网络参数不可变、授权不可读时的安全撤销和暂停事件读写 | Observe / Apply 两个内部操作、四项条件、按实际入口仲裁与多入口许可 |
| [映射生命周期](lifecycle.md#逐入口生命周期)、[清理判据](lifecycle.md#清理完成判据) | 替换 OPNsense 仅凭成功 Apply 加配置回读的例外。增加本地暂停、停止、拒绝恢复、残留声明和失联接管的处理 | 每申请一份操作 Secret、先登记、差量处理、Finalizer、同名重建不继承 |
| [端点保留](vip-reservation.md#旧入口清理与释放) | 明示可恢复声明仍占用端点，插件停止或释放额度不等于 Controller 可释放 VIP | 合并跨网关责任、协作及独立保留、最后一份责任交接、已有连接由网关管理 |
| [部署与运维](operations.md#接入验证)、[管理操作](api.md#管理员操作资源)、[退役](operations.md#停机与退役) | 更新安装、接入、权限、轮询、维护及监控。补充 Resume 的两侧确认、结果回写与切主恢复。区分紧急停用下的本地强制清理和集群侧清理确认 | Lease、旧主隔离、操作类型、部署方式及已有 CLI，不增加 Controller 代管网关安装或强制清理的命令 |
| [验收](acceptance.md#核心场景)、[实现参考](implementation-notes.md#接管与恢复) | 替换 OPNsense 平台判据及代表用例，核查共用示例中的 Apply、Native 和管理权限措辞。参考文档只补恢复顺序 | 不把历史报告改写为新路径已验收，不扩大为逐设备全量回归 |

接入与恢复顺序、逐入口证据、管理与退役见 [Controller 与 OPNsense 插件接入契约](opnsense.md)。补充场景已并入[正式验收索引](acceptance.md#核心场景)。

继续保留[原生 API 对照](gateway-api-validation.md#原生-api)、[地址诊断](gateway-api-validation.md#地址与防火墙)、[Anchor 实验](gateway-api-validation.md#地址与防火墙)及[多厂商记录](gateway-api-validation.md)。现有 VM 未证明整套插件、生产接入或 Controller 联动通过。
