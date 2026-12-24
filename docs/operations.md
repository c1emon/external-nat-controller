# 部署与运维

[需求总览](requirements.md) · [验收场景](acceptance.md)

## 控制器部署方式

**默认在集群内以 Deployment 运行，也支持在集群外的独立 VM 上运行。** 两种方式共用同一控制器程序和映射管理逻辑。

首版控制器镜像和 VM 二进制均支持 `linux/amd64` 和 `linux/arm64`。每次发布为这两种架构提供同一版本标签的多架构镜像，并按架构分别提供 VM 二进制。

| 部署位置 | 连接 Kubernetes 的方式 | 控制器命名空间 |
| --- | --- | --- |
| 集群内 Deployment（默认） | 使用 Pod 的 ServiceAccount | Deployment 所在命名空间 |
| 集群外 VM | 使用管理员提供的 kubeconfig | 显式指定目标集群中的命名空间 |

两种方式都在目标集群的控制器命名空间中读取策略 ConfigMap、维护映射 Secret 和[独立恢复记录](lifecycle.md#独立恢复记录)。切换部署方式时，应沿用原命名空间以恢复已有映射身份。两种方式均需按 [PCP 请求源地址](pcp.md#pcp-请求源地址)验证报文客户端地址与实际来源一致，并单独核实出口隔离。只验证 UDP 可达或来源在允许列表内并不充分。两种部署清单均须限制恢复 ConfigMap 的读写权限。控制器命名空间不得向业务身份授予可读这类记录的通用 ConfigMap 权限。

## 集群内安装与发布

**首版同时提供 Helm Chart 和原生 Kubernetes YAML。** 仓库只维护一套 Chart 模板。每次发布从同版本 Chart 按默认配置渲染原生 YAML，供 `kubectl apply` 或 GitOps 使用。需要自定义配置时，可通过 Helm values 调整。

主 Chart 的 `crds/` 目录统一维护 `NATGateway`、`NATMapping`、`NATGatewayAction` 和 `VIPReservation` 四个 CRD。每次发布从该目录生成独立的 `crds.yaml`。RBAC、策略 ConfigMap、Deployment、准入 Service 和 `ValidatingWebhookConfiguration` 由 Chart 模板渲染。

- **Helm 首次安装**时，由主 Chart [自动安装缺失的 CRD](https://helm.sh/docs/chart_best_practices/custom_resource_definitions/)，跳过已有的 CRD。
- **原生 YAML 首次安装**时，先执行 `kubectl apply -f crds.yaml`，再应用同版本的控制器清单。
- **后续升级**时，两种部署方式均由管理员先手动应用目标版本的 `crds.yaml`，再升级控制器。执行 `helm upgrade` 不会自动升级已有 CRD。

## 集群外 VM 安装与运行

首版为集群外 VM 提供以下内容。

- 控制器二进制。
- 配置示例，演示如何指定 kubeconfig 文件路径和目标集群中的控制器命名空间。实际凭据由管理员提供。
- Kubernetes 资源清单，复用同版本的 `crds.yaml`，从主 Chart 渲染策略 ConfigMap、必要的 RBAC 资源及指向 VM 的准入配置。权限绑定应与 kubeconfig 使用的身份匹配。VM 部署清单不创建 Deployment。
- systemd 服务示例，演示如何加载配置、启用开机自启和异常退出后自动重启。

## 网关准入校验

[Finalizer](https://kubernetes.io/docs/concepts/overview/working-with-objects/finalizers/) 可以延迟删除完成，但请求已被 API 接受。为保证被引用的网关可继续正常使用，首版通过 [Validating Admission Webhook](https://kubernetes.io/docs/reference/access-authn-authz/extensible-admission-controllers/) 在 API 接受请求前拒绝不允许的删除和变更。

| 部署方式 | API Server 访问入口 | 安装要求 |
| --- | --- | --- |
| 集群内 | `clientConfig.service` 指向控制器的 HTTPS Service | TLS 证书覆盖 Service DNS 名，配置可信 CA |
| 集群外 | `clientConfig.url` 指向控制平面可达的稳定 HTTPS 地址 | VM 进程提供同一校验端点，证书匹配该地址，多副本使用可用的统一入口 |

两种方式均先准备证书、信任链和可达端点，配置 `caBundle` 或受信任的系统根。检查准入已生效后才启用映射调谐。证书由部署环境提供并维护，私钥不得进入发布清单。Webhook 独立于主身份提供只读校验，所有就绪副本均可响应。

两种部署均按[状态写入权限](api.md#资源与策略契约)分别授予主资源和状态子资源权限。只允许控制器维护 `NATGateway/status`，包括验证、冻结、暂停、退避和退役结果。管理网关声明或创建操作资源的身份不因此获得状态写权限。

- 对 `NATGateway` 的 `CREATE` 和修改接入点的 `UPDATE` 检查[接入点唯一性](api.md#网关接入方案)，排除自身，拒绝与其他注册重复的地址、协议和端口组合。并发准入可能同时通过，调谐时和发包前再次核对。发现重复时标记相关网关冲突，暂停新建和续租，仅允许归属明确的清理。消除重复后重新核对，不自动解除已有异常暂停。
- 对 `NATGateway` 的 `DELETE` 和涉及[受保护接入配置](api.md#natgateway-删除与变更保护)的 `UPDATE` 核对退避期限、暂停、退役、跨命名空间引用、未决操作和清理状态，按[网关删除与变更保护](api.md#natgateway-删除与变更保护)裁决。变更比较覆盖字段省略、显式设置和清空。只修改授权、租期、DNAT 地址策略等动态字段时无需跨资源检查。排除 `status` 子资源。
- 对 `NATMapping` 的 `CREATE`、修改 `spec` 的 `UPDATE` 校验可静态确定的[展开上限](api.md#展开数量与存储容量)。不可变引用同时通过 CRD 校验。不得因目标 Service 或网关尚未出现而拒绝原本可等待的申请。仅修改 Finalizer 或状态的请求不进入容量校验。静态字段互斥、数值范围和支持协议在 API 写入时校验。业务用户不得写入 `NATMapping.status`，包括删除完成记录。新建时读取网关最新状态，若已冻结新增引用、进入退役流程或已退役则拒绝。区分明确不存在和查询失败。冻结前已通过准入的并发请求按[冻结规则](#冻结和解除冻结)处理。并发删除、改接或退役时须重核网关身份，不能向失效的目标发包。
- 创建、更新及 Patch 后仍存在的显式 null 不得触发地址、端口或协议默认值。真正删除字段时按省略处理。见[准入实现参考](implementation-notes.md#准入与状态保护)。
- 独立保护 `NATMapping`、`NATGateway` 和 `VIPReservation` 上的控制器专用 Finalizer。按 API Server 认证的控制器身份放行其仅维护自身 Finalizer 的更新，无需调用外部 Webhook。其他身份增删该标记须被准入拒绝，覆盖创建时预置、单独修改元数据及随 `spec` 一并提交的变更。控制器创建带该标记的保留资源时仍须核对身份。普通删除请求按各资源的删除规则处理。仅允许控制器管理保留资源的写入任期、待释放标记和申请启动标记。
- `NATGatewayAction.spec` 创建后不可变。仅允许控制器写入操作状态。对 `DELETE` 核对持久化终态和结束时间，未完成或无法核实时拒绝。已完成的记录允许获授权者手动删除，也可按保留期清理。此检查不阻止状态写回。对 `CREATE` 强制执行[操作容量预检](api.md#管理员操作资源)，按受支持的存储限制和最坏结果大小保留余量。未终态时对增加体积的元数据更新复算剩余写回空间，超限时拒绝更新。仅写入状态不再进行创建准入。
- 校验无外部副作用，支持 dry-run。受保护请求采用 `failurePolicy: Fail`。校验端点不可达、查询失败或无法确认清理状态时拒绝相应请求并说明原因。准入不执行网关操作。
- 跨对象检查存在并发窗口。网关绑定以 UID 为准。发出创建和续租请求前再次核对网关未进入删除、接入配置未变且引用仍有效。并发删除或替换时停止新增并保留旧身份用于清理。首次操作前须在网关上持久化清理用的 Finalizer，确保并发删除时未决操作仍有清理依据。只有旧操作已核清、自有入口清理完成且实际网关退避已结束后才移除。该保护与拒绝删除的准入检查各自生效。

## 多副本与故障接管

**默认单副本，按需增加副本组成主备。** 管理同一组网关的实例使用目标集群控制器命名空间中的同一个 Kubernetes Lease 选主。选主 Lease 与网关授予的 PCP 映射租约分别管理。

只有主实例可以向网关发起映射创建、续租、撤销等操作或执行 `NATGatewayAction`。失去主身份的实例必须停止发起这些操作。备用实例当选后，先同步资源和持久化状态，核对原映射身份、在途请求、待清理入口、[网关退避](pcp.md#网关级错误退避)、能力确认范围、引用冻结、暂停及退役状态。结果未知的操作按原身份核对，不能因切主重复创建映射或重复执行恢复请求。

普通未决请求只限制相关入口和端点。只有存在可能漏记固定端口违规的具体证据时，才按[暂停状态的持久化与恢复](pcp.md#暂停状态的持久化与恢复)暂停该网关的新建和重建。仅有[主动通知可能丢失](pcp.md#主动更新和公网换址)的普遍风险不触发暂停。已有暂停、退避等限制继续生效，其他网关照常调谐。

### 旧主隔离与未决操作

[client-go 选主机制](https://pkg.go.dev/k8s.io/client-go/tools/leaderelection) 无法保证旧主已停止向外部设备发送请求。

- 实例失去主身份、无法确认持有权或与 API 分区时停止发送并取消待执行重试。接管时新主先核对原身份、未决操作和[待释放的保留](vip-reservation.md#释放请求跨任期恢复)，旧任期不得覆盖新结果。
- 若有具体迹象表明旧主仍可写入，阻塞受影响入口的重建、接管和释放。由部署环境停止旧进程或切断访问，管理员按网关和旧任期提交 [ConfirmIsolation](#确认旧主隔离)。控制器不管理虚拟机或网络隔离设施。
- 隔离后核对最后可能发出的操作，再核清实际规则。新风险使旧确认失效。无争议的正常切换无需人工确认。候选步骤见[接管与恢复](implementation-notes.md#接管与恢复)。

## 管理员操作入口

**首版运维入口为 `kubectl ext-nat`。** 按 [kubectl 插件命名规则](https://kubernetes.io/docs/tasks/extend-kubectl/kubectl-plugins/#names-with-dashes-and-underscores)，可执行文件名为 `kubectl-ext_nat`。插件使用当前 kubeconfig 和调用者的 Kubernetes 权限。

每次发布为 Linux 和 macOS 分别提供 amd64、arm64 预编译插件。四个目标平台为 `linux/amd64`、`linux/arm64`、`darwin/amd64` 和 `darwin/arm64`。

- **手动安装**时，将对应平台的 `kubectl-ext_nat` 放入 `PATH` 中的目录并赋予执行权限。
- **通过 Krew 安装**时，下载随版本发布的 [Krew 插件清单](https://krew.sigs.k8s.io/docs/developer-guide/plugin-manifest/) `ext-nat.yaml`，执行 [`kubectl krew install --manifest=ext-nat.yaml`](https://krew.sigs.k8s.io/docs/developer-guide/testing-locally/)。清单按平台指定同版本插件压缩包的下载地址、SHA-256 校验值和可执行文件路径。首版无需提交到 Krew 官方索引。

首版支持确认网关能力、冻结和解冻新增引用、网关恢复、显式退役、旧主隔离确认、[旧映射清理确认](lifecycle.md#pcp-状态持久化)和以下基础状态查询。主动探测、配置诊断等功能留待后续评估。

```sh
kubectl ext-nat gateway list
kubectl ext-nat gateway describe edge
kubectl ext-nat mapping list -A
kubectl ext-nat mapping list -A --expand
kubectl ext-nat mapping list -n network-system -o json
kubectl ext-nat mapping list -n network-system --expand -o yaml
kubectl ext-nat mapping describe web-public -n network-system
kubectl ext-nat reservation list
kubectl ext-nat reservation describe example-reservation
kubectl ext-nat action list
kubectl ext-nat action describe resume-edge-abc12
```

`gateway`、`reservation` 和 `action` 查询集群级资源。`mapping` 默认查询当前命名空间，可用 `-n` 指定 `NATMapping` 所在的命名空间，`mapping list -A` 列出所有命名空间的映射。示例中的 `web-public` 位于 `network-system`，其引用的 Service 位于 `production`。

**`mapping list` 默认按 `NATMapping` 汇总，每个资源一行。** 汇总展示网关、目标 Service、就绪项数、总项数和整体状态。加 `--expand` 后按映射项逐条展示所属资源、地址族、协议、公网入口、内部目标及状态。失败和等待中的项也要列出，尚未获得公网地址时保留请求信息和具体原因。

列出详情前先遵守[引用拒绝时的披露限制](api.md#授权规则)，不得通过计数或展开推测被拒绝的目标。遇到[容量超限](api.md#展开数量与存储容量)，汇总、`--expand`、JSON 和 YAML 都须标明结果不完整、已列出数量及未展开数量或下界。只展示已保存条目和超限摘要，不生成虚构的失败项。

**`reservation list` 按 `VIPReservation` 每个资源一行**，展示资源名称、目标 Service UID、VIP、协议、Service 端口和当前保留状态。`reservation describe` 展示指定资源的保留或释放请求、负载均衡控制器的确认结果及等待或失败原因。

**External NAT Controller 仅在引用获准时按 VIP、协议和 Service 端口将关联的保留状态同步到 `NATMapping.status`。** 协作模式下记录关联的 `VIPReservation` 名称、当前保留状态及与本申请相关的等待或失败原因，区分等待确认、已保留和等待释放。共享保留状态变化时，更新各关联映射，不披露其他申请的详情。独立模式下的条目标明无需协作保留。

`mapping describe` 直接读取目标 `NATMapping` 及其 `status`，不再请求集群级 `VIPReservation`。业务用户只需有权读取对应命名空间内的该映射，无需集群级权限。`reservation list` 和 `reservation describe` 分别要求对集群级 `VIPReservation` 的 `list` 和 `get` 权限。

基础查询支持 `-o json` 和 `-o yaml`。两种格式均可与 `mapping list --expand` 组合，保留相应视图的数据粒度。结构化结果写入标准输出，诊断信息写入标准错误，便于脚本解析。

查询直接读取已有资源及其 `status`，不创建操作资源，不要求调用者具备提交恢复请求的权限，也不读取存放 PCP 协议状态的 Secret。详情应能查看网关暂停原因、映射逐项结果和操作执行结果。

## 提交管理操作

七种操作使用同一个 [NATGatewayAction 契约](api.md#管理员操作资源)。

### 确认网关能力

管理员通过 `kubectl ext-nat gateway describe edge` 查看网关 UID、接入配置、已确认范围、本次确认范围及确认 ID。按[接入要求](pcp.md#接入协议与验证)完成验证后执行 `kubectl ext-nat gateway confirm-capabilities edge`。交互时展示目标和范围，管理员确认已评估残留连接风险。CLI 和控制器均不主动创建测试入口或访问设备状态表。

- 首次接入确认当前受管范围。扩展时确认未覆盖部分，不能认可全部待验证项时先缩小配置。
- **外部环境变化而声明未变**时，管理员先隔离受影响路径并复验。无新增范围时，同一命令重新确认当前范围。若同时扩大范围，先核对 CLI 展示的范围，确保受影响部分都已复验并重新确认后再恢复使用。复验失败时保持隔离。
- `Freeze` 不能替代维护隔离。控制器不会自动识别外部变更，重新确认也不会恢复旧租约或自动解除暂停。

```sh
kubectl ext-nat gateway confirm-capabilities edge --confirmation-id verify-001 --yes
```

```yaml
apiVersion: external-nat.io/v1alpha1
kind: NATGatewayAction
metadata:
  generateName: confirm-capabilities-edge-
spec:
  gateway: edge
  action: ConfirmCapabilities
  confirmationID: verify-001
```

执行前重新核对网关 UID、接入配置、确认范围和确认 ID。条件变化、ID 已用、网关正在删除或退役时拒绝。控制器持久化确认结果和操作 UID，每次成功后更新确认 ID。清理历史操作不影响网关状态。确认不授予业务权限，也不解除冻结、异常暂停或退避。

### 冻结和解除冻结

管理员可在仍有引用时执行 `kubectl ext-nat gateway freeze edge`，包括网关已暂停的情形。交互时展示网关 UID、冻结状态和受影响的操作。撤销维护计划时可执行 `kubectl ext-nat gateway unfreeze edge`。两条命令分别使用执行当时的确认 ID。

```sh
kubectl ext-nat gateway freeze edge --confirmation-id freeze-002 --yes
kubectl ext-nat gateway unfreeze edge --confirmation-id unfreeze-003 --yes
```

```yaml
apiVersion: external-nat.io/v1alpha1
kind: NATGatewayAction
metadata:
  generateName: freeze-edge-
spec:
  gateway: edge
  action: Freeze
  confirmationID: freeze-002
---
apiVersion: external-nat.io/v1alpha1
kind: NATGatewayAction
metadata:
  generateName: unfreeze-edge-
spec:
  gateway: edge
  action: Unfreeze
  confirmationID: unfreeze-003
```

- 以 `NATGateway.status` 中冻结状态及操作 UID 的条件写入为生效点。冻结后准入拒绝新的引用，包括未授权申请、GitOps 重建和带不同名称的重试。已存在的 `NATMapping` 仍可修改映射组、续租、清理及删除。冻结不等同于暂停新建公网映射。
- 冻结前已通过准入、冻结后才写入的申请按已有引用处理，其他条件满足时仍可发包。冻结后重新列出所有命名空间的引用，计入这些迟到写入。删除、改接和退役前再次核对。网关进入删除或退役后不得据此发出新建和续租请求。
- `gateway list` 和 `gateway describe` 展示当前冻结状态。切主、改接、解除异常暂停和清理操作历史都不自动解冻。解冻仅重开新引用准入，之前被拒绝的申请需要重新提交。删除中、退役中或已退役时拒绝冻结和解冻。同名重建使用新 UID，不能复用旧操作。

**上述三种操作使用 `spec.confirmationID`。** 控制器在网关状态中为每种当前可执行的操作提供独立确认 ID，绑定网关 UID、操作类型和待确认的范围或冻结状态版本。相关条件变化即更换，恢复旧配置也不能复用。交互模式展示当前内容后确认。非交互模式必须同时指定 `--confirmation-id` 和 `--yes`，不得自动补齐。CLI 提交前与控制器执行前都须检查。与下述异常处理操作的 ID 不可混用。

### 恢复网关

交互执行 `kubectl ext-nat gateway resume edge` 时，插件先展示目标网关、当前异常 ID、暂停原因和非预期入口的清理状态，经管理员确认后创建一份操作请求。

`Resume` 适用于已确认的固定端口违规和自动核实无结论后转人工的事件。后者须由管理员在网关侧核实，明确确认可恢复新建。控制器只解除对应事件的限制，其他未解除事件、旧主隔离和入口占用检查仍然有效。若发现新的违规，须使用新事件 ID。单独恢复网关不能确认旧映射已清理。

**四种异常处理操作非交互提交时必须同时提供 `--incident-id` 和 `--yes`。** 缺少任一参数或异常 ID 为空时，CLI 以非零退出码返回，不创建操作资源。网关恢复、退役、旧主隔离确认均须显式提供对应类型的当前事件 ID，不匹配时拒绝提交。批量清理确认须明确关联每个入口及其异常 ID，按上述规则逐项判断是否过期。CLI 不得自动代入当前异常 ID。等待选项只影响提交后的行为，不能代替确认。

```sh
kubectl ext-nat gateway resume edge --incident-id incident-001 --yes
```

以下为对应的操作资源示例，字段尚未定版。

```yaml
apiVersion: external-nat.io/v1alpha1
kind: NATGatewayAction
metadata:
  generateName: resume-edge-
spec:
  gateway: edge
  action: Resume
  incidentID: incident-001
```

### 退役暂停中的网关

管理员可先[冻结新增引用](#冻结和解除冻结)，再停止申请来源，迁移或删除全部引用并核清入口。交互执行 `kubectl ext-nat gateway retire edge` 时，CLI 展示网关 UID、接入点、暂停事件、残留引用及不可恢复使用的后果。非交互示例及对应候选资源如下。

```sh
kubectl ext-nat gateway retire edge --incident-id incident-001 --yes
```

```yaml
apiVersion: external-nat.io/v1alpha1
kind: NATGatewayAction
metadata:
  generateName: retire-edge-
spec:
  gateway: edge
  action: Retire
  incidentID: incident-001
```

1. 仅接受当前已确认违规或已转人工的暂停事件。核清所有命名空间的引用、未决请求、旧主风险、残留入口、待写回操作和释放责任。存在阻塞或证据不足时拒绝退役并保留暂停。退役不能强制删除申请或豁免清理。
2. 以网关 UID、事件和资源版本为条件锁定退役意图，阻止新引用和恢复，重新核对并发引用。若出现阻塞则保持暂停、报告原因，解除本次退役意图，核清后重新提交。切主后按原操作 UID 接续核对，不能开放新建。
3. 核对通过后写入 `Retired` 并持久化本次操作结果。管理员等待所有网关退避结束后可删除网关资源。退役不恢复使用，也不修改 Git。重新注册须[重新验证能力](api.md#网关接入方案)，不得将退役当作故障修复证明。

### 确认旧主隔离

`kubectl ext-nat gateway describe edge` 显示当前隔离事件、旧主身份及任期、涉及的网关和未决操作。管理员在部署环境中核实旧进程已停止或已切断其对目标网关的访问，再交互执行 `kubectl ext-nat gateway confirm-isolation edge`，逐项核对展示的范围。CLI 和控制器均不调用虚拟化平台。非交互示例如下。

```sh
kubectl ext-nat gateway confirm-isolation edge --incident-id isolation-002 --yes
```

```yaml
apiVersion: external-nat.io/v1alpha1
kind: NATGatewayAction
metadata:
  generateName: isolate-edge-
spec:
  gateway: edge
  action: ConfirmIsolation
  incidentID: isolation-002
```

隔离事件 ID 在生成时绑定网关 UID、旧主身份及任期、受影响操作集合和最后可能写入的操作。控制器按该记录验证管理员声明。新增风险或任期、目标、操作范围不匹配时，拒绝旧确认并为新风险生成新事件。多个网关或旧任期分别确认。

采纳后将操作 UID 和隔离结果按受影响入口持久化。确认仅表示管理员已完成隔离，不能证明在途请求无效。先核实最后可能生效的操作，再重新检查实际映射。若仍需人工清理确认，使用隔离后生成的新异常 ID。确认本身不释放 VIP、移除 Finalizer、解除网关退避或恢复新建。

### 确认旧映射已清理

完成必要的[旧主隔离](#旧主隔离与未决操作)后，管理员用 `kubectl ext-nat mapping describe web-public -n network-system` 查看旧入口、网关、申请 UID、入口 ID 和当前异常 ID，在网关侧逐项核实清理结果。若因跨命名空间撤权只返回拒绝信息，有权限的管理员按申请 UID 读取控制器命名空间的[受限恢复记录](lifecycle.md#独立恢复记录)。仅在执行清理确认需要补齐受限详情时，CLI 使用调用者权限读取指定记录，无法核实时拒绝提交。普通状态查询不读该记录。以下命令和字段为候选约定。交互模式用 `--entry` 指定单条入口，CLI 展示完整目标和异常供确认。

```sh
kubectl ext-nat mapping confirm-cleanup web-public -n network-system --entry entry-01
```

非交互模式每个 `--incident-id` 都用 `入口ID=异常ID` 显式配对，单条传一次，批量重复传入。缺少确认、配对不完整或入口重复时不提交。CLI 从指定的申请读取网关和 UID，不能补填未指定的入口或异常 ID。

```sh
kubectl ext-nat mapping confirm-cleanup web-public -n network-system \
  --incident-id entry-01=incident-101 --incident-id entry-02=incident-102 --yes
```

```yaml
apiVersion: external-nat.io/v1alpha1
kind: NATGatewayAction
metadata:
  generateName: confirm-cleanup-edge-
spec:
  gateway: edge
  action: ConfirmMappingCleanup
  mappingRef:
    namespace: network-system
    name: web-public
    uid: 6bdbd243-d0da-4b86-9871-99e79b4b4953
  entries:
    - entryID: entry-01
      incidentID: incident-101
    - entryID: entry-02
      incidentID: incident-102
```

第二条异常在提交后已过期时，同步等待可得到以下结果。CLI 以非零退出码结束。

```text
confirm-cleanup-edge-abc12  部分成功
entry-01  incident-101  已采纳，等待按当前声明重新调谐
entry-02  incident-102  已拒绝，异常已过期
```

### 操作结果与等待

七种操作均由控制器按操作类型核对，执行后将结果及原因写入该操作资源的 `status`。重复处理同一请求不得重复执行操作，历史请求不得覆盖新的验证或冻结状态、解除新的暂停或确认新的清理异常。

按操作 UID 和当前确认 ID 或异常 ID 幂等处理。批量清理确认还要逐项绑定原申请 UID 和入口 ID。一个确认只能成功转换一次，并发请求中已由其他操作处理的项返回拒绝。确认清理前先核实必要的隔离和已知在途风险。

已生效但结果尚未写回的操作，接管后按原依据补写，不重复执行。无法判定时保持未完成并报告原因，全部条目都有结果才写入终态和结束时间。详见[操作结果回写](implementation-notes.md#操作结果回写)。

**CLI 默认同步等待执行结果。** 提交成功后输出 `NATGatewayAction` 名称，等待控制器回写最终结果。操作全部成功时以零退出码返回，失败或部分成功时显示失败项及原因并以非零退出码返回。

- `--wait=false` 仅提交请求并返回操作名称。此时退出码为零只表示提交成功，执行结果以对应 `NATGatewayAction.status` 为准。
- `--timeout` 限制 CLI 等待执行结果的时长。超时后 CLI 以非零退出码退出，说明结果尚未确认并显示操作名称。超时或 CLI 断开都不会取消已提交的操作。管理员可以用 `kubectl get natgatewayaction <名称> -o yaml` 查询原操作，无需重新提交。

**已结束的 `NATGatewayAction` 默认保留 7 天，保留时长由管理员通过 ConfigMap 配置。** 成功、部分成功和失败的操作均从控制器记录的执行结束时间起算，保留期满后由控制器自动删除操作资源。等待中、执行中或无法确认结束时间的操作不参与自动清理。清理历史记录不改变网关和映射的当前状态。

## 停机与退役

- **暂时停机**时停止新操作，按[旧主隔离](#旧主隔离与未决操作)处理发送队列。保留控制器命名空间、CRD、快照、恢复记录、Secret 和各资源状态。停机不会撤销规则，所有副本停机时续租中断，发布期限仍生效。准入端点不可达时受保护请求会被拒绝。
- **切换部署方式**时沿用目标集群、命名空间和选主 Lease。核实新实例的权限、准入端点和 PCP 路径，若实际出口或隔离条件改变，执行[维护复验](#确认网关能力)。切换准入配置后再撤下旧端点。新主按接管流程恢复，不并行启用独立的主实例，不删除持久化状态。
- **完整退役**时先停止申请来源及 GitOps 自动重建，保持控制器、负载均衡控制器和准入端点可用。删除各命名空间的申请，等待入口清理、VIP 释放和未完成操作处理完毕。核实无残留规则、保留请求和未决操作，暂停中的网关先完成显式 `Retire`，再删除各网关。无法确认时保留控制器和恢复数据，先核清阻塞原因，不能强删 Finalizer。
- 业务资源已清空后，先移除本控制器的 Webhook 注册，再停止实例、移除准入端点和运行权限。核对操作历史及快照的保留需求后清理专属数据。卸载前排除其他使用者，不能连带删除共享命名空间或仍存有资源的 CRD。只有明确不再使用并已处理所有实例时才单独移除 CRD。

## 运行监控

集群内和 VM 部署均提供结构化日志、Kubernetes Events、自定义资源 `status` 和 Prometheus `/metrics` 端点。首版不随控制器发布 ServiceMonitor、Grafana 仪表盘或告警规则。

| 指标 | 统计口径 |
| --- | --- |
| 网关状态 | 按网关报告当前可用性和是否暂停新建映射，并区分待验证、冻结新增引用、退役及待隔离确认 |
| 映射数量 | 按网关和状态统计当前映射条目，部分成功的申请按各条实际结果分别计数 |
| 续租失败 | 按网关累计失败的续租尝试次数，续租恢复后保留累计值 |
| 端口冲突 | 按网关统计当前因公网入口冲突而受阻的映射条目，冲突解除后移出统计 |

同一条目重复调谐时，当前数量不重复累加。逐条排查使用资源状态、事件和日志，指标标签不包含映射名称、VIP、端口或原始错误文本。所有输出均不得泄露凭据或映射随机数。
