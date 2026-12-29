# C7.1 单网关联合交付设计

本阶段核对 Controller `96acc42`、插件 `e1b4e77` 和 LB `ac1a564`。以下是首版要求和待验收工作。现有证据见[分层验收](acceptance.md)和[插件兼容策略](../../opnsense-external-nat/docs/c7-compatibility.md)。

## 交付边界

两仓首版目标均为 **1.0.0**，按需先出 RC。继续使用 Gateway API v1-d2、NAT CRD v1alpha1 和现有 VIPReservationClaim。正式发布后承担协议、CRD 和插件数据库升级责任。两端可独立发布补丁，在发行说明中维护配对版本、实际测试环境和升级限制。版本目标不改动当前包号。

| 项目 | 集群内 | 集群外 |
| --- | --- | --- |
| 运行方式 | Deployment 默认两副本，可设一副本 | 独立 VM 默认单实例，可部署主备 |
| 安装 | Helm OCI Chart 或同版默认渲染 YAML | 同一程序的 Linux 二进制、配置示例、systemd 单元及集群侧资源，不创建 Deployment |
| 身份与准入 | ServiceAccount、专用 HTTPS Service | kubeconfig、控制面可达的固定 HTTPS URL，主备共享入口 |
| 共同约束 | 单台 OPNsense、显式指定受管网关、目标集群内持久化 | 与集群内相同，迁移保留命名空间、快照、设备身份及已绑定的 Claim 请求者身份 |

两种方式都支持独立运行及按需启用 Claim。LB 提供 Claim CRD 和共享准入。切换部署需要更换请求者时，先按[协作退出流程](operations.md#claim-访问与初始化)核清旧责任，确认快照 claimRequester 回到 none 后撤销旧授权，再绑定新身份。首版不交付多网关、跨网关交接、OpenWrt 或进一步 PF 性能优化。Controller 只获得插件业务 API 权限。插件保留 SQLite 权威状态、本地授权、停用和退役职责。

## 代码审查与实施顺序

### C7.2 正式入口和主备

- [启动命令](../cmd/controller/main.go)通过 [Options](../internal/controller/engine.go) 的 `ManagedGateway` 明确选择一个网关，校验配置身份与 API Server 认证身份一致。禁止按列表首项、通配或发现结果自动接管。未选中的对象不能产生设备操作，配置变化不能遗忘旧责任或绕过 UID、接入许可及引用保护。见[运行参数](operations.md#c72-启动参数)及[本地验收](acceptance.md#c72-本地验证结果)。
- 复用 [writer](../internal/controller/writer.go) 的 `external-nat-writer` Lease。所有实例，包括单实例，使用同一集群和控制器命名空间。备用实例同步缓存、提供准入，不执行设备轮次。保留每次发送前的任期检查。当前观察窗口 8 秒、每秒续租、5 秒新鲜度限制均不代表业务恢复时限。
- 计划退出先停止接收新轮次，保持续租，限时排空并持久化结果，再按 UID 和资源版本释放。失租立即取消，排空超时或落盘失败保留未决记录。Lease 无法撤回已送达的请求。按[接管设计](c4-c5-design.md)先隔离可能仍可发送的旧主，按当前事件确认。确认隔离不能证明在途操作已结束。遗留轮次（包括只读轮次）缺少收尾证据时保留 UnverifiedRound，核实请求结束及退避后再按原身份查实结果，禁止盲重发和提前释放 VIP。
- 验收使用正式入口和替身，覆盖单实例、双实例竞争、正常排空、失租后迟到写入、只读轮次中断、过期确认和恢复。检查未选网关零写入、未决保护及退避不缩短。

### C7.3 准入、身份和证书

[准入探针](../internal/controller/admission_probe.go)使用通过原生校验的 Mapping 和结构化拒绝原因。[运行循环](../internal/controller/runtime.go)区分首次确认与运行中失联，保留有证据的清理通道。见[运维说明](operations.md#准入状态和故障处置)和[本地验收](acceptance.md#c73-本地验证结果)。测试使用直连地址，不能证明 Service 冷启动成功。

| 请求 | 目标行为 |
| --- | --- |
| 三种主资源创建、普通更新，Gateway 和 Action 删除 | 优先用 Schema 和 CEL 校验本对象约束。跨对象、身份、容量和引用保护由 Webhook 执行，依赖失败时 Fail |
| Mapping 删除 | 排除出 Webhook，删除请求可受理，保留 Finalizer 至责任核清 |
| status 子资源 | 排除出 Webhook，RBAC 限制写入 |
| 控制器维护专用 Finalizer | 仅在身份和字段差异均可严格证明时豁免。夹带 spec、其他标记或业务元数据变更仍须校验 |

独立检查本机 TLS、缓存、API Server 到准入端点的实际往返与调谐许可。专用 Service 可发布未就绪地址，避免依赖自身就绪。探测请求须通过原生校验，区分预期拒绝、路由缺失和依赖错误，避免匹配人类可读文案。首次确认前不开始设备调谐。运行中失联禁止新增、扩权、恢复和管理动作，仅继续有独立可信证据且协议允许的撤权与清理。写前重新检查声明、身份、归属和设备能力。恢复后重新核实。

按[运维方案](operations.md)拆分集群只读、主资源、状态和命名空间权限。限制 Secret、ConfigMap、Lease 的访问范围，单列探测所需的本命名空间 Mapping 创建权和可选 Claim 权限。不得照搬 envtest 的全局写权。支持 cert-manager 和自备证书，覆盖 DNS 或 URL 主机名、CA 重叠轮换、目录挂载和 VM 文件热更新，无自建签发服务。

用渲染的注册规则和最小权限身份验证冷启动、断连时删除至清理完成、伪造标记拒绝、错误证书对、无重启轮换及恢复。实际 Service 路由和 VM 网络留给 M5A。

### C7.4 安装与升级

维护单一 Chart 源，生成含三个自有 CRD 的完整 YAML 和独立 `crds.yaml`。明确首次初始化与手动 CRD 升级顺序。升级及重装不得覆盖生效快照、历史映射或未决记录。参考 LB 的非 root 镜像和只读挂载，分别验证默认渲染一致性、可选依赖关闭、VM 单元及两种部署的身份配置。见[安装与升级](install.md)和[本地验证](acceptance.md#c74-本地验证结果)。源策略和生效快照独立于 Chart，避免重装间接撤销旧授权。

### C7.5 运维 CLI

`kubectl ext-nat` 使用调用者 kubeconfig。提供网关、映射、Claim 和操作的列表、详情、诊断及恢复建议，支持表格、JSON 和 YAML。按[操作契约](operations.md)提供接入许可、冻结与解冻、事件处置、恢复、隔离和清理确认、显式退役。交互和非交互均绑定当前对象身份和必要事件，检查权限，超时返回可追踪标识并先查原操作。验证权限不足、陈旧确认、输出脱敏和超时后继续执行。业务声明及网关配置交给 Kubernetes 清单或 GitOps。无本地维护权限。实现见[运维入口](operations.md#管理员操作入口)和[本地验证](acceptance.md#c75-本地验证结果)。

### C7.6 可观测性

使用独立注册表按实例导出[监控指标](monitoring.md)，保持 controller-runtime 通用指标监听关闭。交付结构化日志、健康与就绪端点、Prometheus 指标、可选 ServiceMonitor 和告警示例。覆盖连接、请求耗时、映射状态、异常、重试、主备角色及未决轮次。限定标签集合，禁止映射 ID、地址、凭据和原始错误作标签。验证切主后旧值清理、恢复后告警消退及无监控 CRD 时可安装。见[本地验收](acceptance.md#c76-本地验证结果)。不交付 Grafana 面板或 OpenTelemetry 追踪。

### C7.7 制品与发布准备

[制品与发布手册](release.md)记录本地构建、两次手动触发、批准条件和失败处理。

- GitHub Release 提供 Controller linux/amd64、linux/arm64 和 CLI Linux、macOS 各 amd64、arm64 归档，附清单、Krew 本地 manifest 和 SHA256。验证手工安装与 Krew 安装。无 Windows 原生包或官方索引承诺。GHCR 承载多架构镜像及 Helm OCI Chart。插件仓在兼容 FreeBSD 环境构建独立 pkg 并提供校验值。
- 采用发布前触发，普通提交无需全量构建。固定 LB v0.4.0 Claim 输入，显式指定 LB_CLAIMS_DIR，运行单测和 integration，跨仓 PHP 联测另列。自动构建并核对平台、清单和摘要，两仓生成草稿。M5A 通过并经人工批准才发布正式镜像、Chart 和 Release。公开后复验下载链路。首版不要求自建签名或 SBOM 流程。

### C7.8 独立复审与交接

已完成[本地复审与回归](acceptance.md#c78-本地验证结果)。插件已将[平台提示和设备资格](../../opnsense-external-nat/docs/c7-compatibility.md)分离，原有版本与正式构建资格未改变。

**进入 M5A 前**

1. 已按 M4A 最终矩阵完成 [1.0.0 候选本地准备](acceptance.md#100-候选本地准备)。保留实际设备检查和独立本地授权。后续已在目标 FreeBSD ABI 构建真实 pkg 并核对资格，详见 [M5A](m5a.md)。
2. 固定两仓配对提交及 LB v0.4.0，核实依赖可读取。按两仓[Controller 制品](release.md)和[插件制品](../../opnsense-external-nat/docs/release.md)手册准备兼容 FreeBSD 构建环境、草稿和摘要。仓库推送、默认分支变更及远程工作流均须另行授权。
3. 授权后使用一次性隔离环境，先核实常驻资源，记录候选版本、测试边界和清理基线。结束后移除临时资源并复核常驻状态。

M5A 用最终候选制品联合验证两种部署、真实 HTTPS、主备与旧主隔离、证书轮换、Claim 协作、升级恢复、退役和卸载。P8B 的压力样本不定义生产容量，P8C 同版本换包不证明跨版本迁移。实际外部环境验证另行授权。
