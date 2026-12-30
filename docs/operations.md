# 部署与运维

[需求总览](requirements.md) · [验收场景](acceptance.md)

首版由 Controller 和单台 OPNsense 网关配合运行。首次部署请从[安装指南](install.md)开始，日常操作使用[运维 CLI](#管理员操作入口)。两种部署在原候选上的验证范围及后续修复待验项见 [M5A](m5a.md)。

## 控制器部署方式

**首版支持集群内 Deployment 和集群外独立 VM。** 两种方式共用同一控制器程序和映射管理逻辑。

控制器镜像和 VM 二进制的目标架构均为 `linux/amd64` 和 `linux/arm64`。集群内提供同一版本标签的多架构镜像。VM 部署按架构分别提供二进制。

| 部署位置 | 连接 Kubernetes 的方式 | 控制器命名空间 |
| --- | --- | --- |
| 集群内 Deployment（默认） | 使用 Pod 的 ServiceAccount | Deployment 所在命名空间 |
| 集群外 VM | 使用管理员提供的 kubeconfig | 显式指定目标集群中的命名空间 |

两种部署方式都在目标集群的控制器命名空间读取策略 ConfigMap，维护生效快照和[每份申请唯一的映射 Secret](lifecycle.md#设备状态持久化)。切换部署时沿用原命名空间。面向运维人员时分别授权设备认证 Secret 与映射 Secret。控制器自身的权限范围见[权限边界](#controller-权限边界)。业务用户无需访问两者。仅控制器维护映射 Secret，恢复管理员仅按需取得指定记录的读取权限，不能借此读取网关凭据。两种部署均验证实际管理路径、最小权限、证书信任、来源绑定和设备身份。

### C7.2 启动参数

在已完成 CRD、策略快照、授权、证书与准入注册的环境中，所有副本使用同一组参数。以下为集群内示例，启动后可向选定设备发送真实业务请求。

```sh
controller --namespace=external-nat-system --gateway=edge \
  --controller-user=system:serviceaccount:external-nat-system:external-nat-controller \
  --cert-dir=/etc/external-nat/tls
```

VM 通过 `KUBECONFIG` 指向目标集群配置，按实际认证用户名设置 `--controller-user`。证书目录包含 `tls.crt` 和 `tls.key`。默认命名空间为 `external-nat-system`，就绪监听地址 `--health-address` 默认为 `:8081`。仅按需启用 [Claim 访问](#claim-访问与初始化)。

`--gateway` 必须给出一次，值为 NATGateway 的完整资源名。未创建该对象时等待，未选中的对象不触发设备读取、写入或管理操作。选择名称不代替网关 UID、接入许可和引用核验。若旧网关还有保护 Finalizer、未决轮次、隔离、退避等锁定状态或未清映射责任，改名后会阻止调谐。恢复原选择，在原配置下核清责任、引用并完成正常删除，再切换。不要手工移除保护标记或清空日志。

即使旧映射已撤净，仍须处理带保护 Finalizer 的 NATMapping。准入拒绝为未选网关创建操作。对于准入生效前已存在的误投操作，主实例核实没有旧责任后，将尚未启动的操作标为 `Failed / UnmanagedGateway`，不代替旧主确认已启动操作。

## 集群内安装与发布

**集群内部署方案包含 Helm Chart 和原生 Kubernetes YAML。** 仓库只维护一套 Chart 模板。每次发布从同版本 Chart 按显式选择的网关和同版默认值渲染原生 YAML，供 `kubectl apply` 或 GitOps 使用。需要自定义配置时，可通过 Helm values 调整。

按[新版接入设计](claim-design.md)，主 Chart 的 `crds/` 目录统一维护 `NATGateway`、`NATMapping` 和 `NATGatewayAction` 三个自有 CRD。每次发布从该目录生成独立的 `crds.yaml`。源策略 ConfigMap 由管理员独立维护，快照仅在全新环境创建一次。RBAC、Deployment、准入 Service 和 `ValidatingWebhookConfiguration` 由 Chart 模板渲染。协作所需的 Claim CRD、准入策略和 Binding 由 LB 提供，集群管理员统一维护。先完成[切换核查](claim-design.md#切换与待协调)，NAT 不覆盖或卸载共享资源。

- **Helm 首次安装**时，由主 Chart [自动安装缺失的 CRD](https://helm.sh/docs/chart_best_practices/custom_resource_definitions/)，跳过已有的 CRD。
- **原生 YAML 首次安装**时，使用含 CRD 的完整清单，按 CRD、等待 Established、其余资源的顺序应用。也可先用同版 `crds.yaml` 单独安装 CRD。
- **后续升级**时，两种部署方式均由管理员先手动应用目标版本的 `crds.yaml`，再升级控制器。执行 `helm upgrade` 不会自动升级已有 CRD。

## 集群外 VM 安装与运行

按[集群侧步骤](install.md)和 [VM 安装说明](../deploy/vm/README.md)配置以下内容。

- 控制器二进制。
- 配置示例，演示如何指定 kubeconfig 文件路径和目标集群中的控制器命名空间。实际凭据由管理员提供。
- Kubernetes 资源清单，复用同版本的 `crds.yaml`，从主 Chart 渲染必要的 RBAC 资源及指向 VM 的准入配置。权限绑定应与 kubeconfig 使用的身份匹配。VM 部署清单不创建 Deployment。
- systemd 服务示例，演示如何加载配置、启用开机自启和异常退出后自动重启。

## 网关准入校验

CRD Schema 处理类型、必填项、枚举、数值和长度约束。简单 CEL 规则处理 `families` 与 `ips` 互斥、`NATMapping.spec.serviceRef` 和 `spec.gateway` 不可变、`NATGatewayAction.spec` 不可变。端口表达式、IP 规范化、CIDR 重叠、容量与跨资源保护等复杂校验由 Webhook 和调谐共用 Go 逻辑。合法端口表达式展开数量不等时按[端口配对规则](api.md#端口一一对应)只报组错误。

[Finalizer](https://kubernetes.io/docs/concepts/overview/working-with-objects/finalizers/) 可以延迟删除完成，但请求已被 API 接受。为保证被引用的网关可继续正常使用，首版通过 [Validating Admission Webhook](https://kubernetes.io/docs/reference/access-authn-authz/extensible-admission-controllers/) 在 API 接受请求前拒绝不允许的删除和变更。

| 部署方式 | API Server 访问入口 | 安装要求 |
| --- | --- | --- |
| 集群内 | `clientConfig.service` 指向控制器的 HTTPS Service | TLS 证书覆盖 Service DNS 名，配置可信 CA |
| 集群外 | `clientConfig.url` 指向控制平面可达的稳定 HTTPS 地址 | VM 进程提供同一校验端点，证书匹配该地址，多副本使用可用的统一入口 |

两种方式都先按[证书配置与轮换](webhook-tls.md)准备证书和信任链。Webhook 独立于主身份提供只读校验，备用副本也可响应。专用 Service 使用 `publishNotReadyAddresses: true`，使 API Server 能在就绪检查通过前连接 TLS 端点。仅向该 Service 路由准入流量。

### 准入状态和故障处置

分别检查 `/readyz/cache`、`/readyz/tls` 和 `/readyz/admission`。前两项检查缓存同步和本机握手，第三项从当前客户端向 API Server dry-run 创建一份带保护标记的临时 Mapping。对象通过原生校验，只有名称匹配且包含预期结构化拒绝原因的响应才能证明准入往返成功。请求被接受时先检查注册和匹配规则，其他失败检查权限、可达性及证书链。

首次确认前不启动设备调谐。已经确认的进程遇到失联时保留旧责任，仅允许在原 UID、连接、任期及设备证据仍可核实时执行撤权和清理。禁止新增、恢复、新申请或续订 Claim 及消费管理操作。路由恢复后重新读取声明与设备事实。若全部实例同时重启而准入仍不可用，先修复准入。删除申请可以被受理，保护标记仍可能等待核清。

[注册模板](../charts/external-nat-controller/templates/webhook.yaml)对三类资源的创建和更新以及网关和操作的删除使用 `Fail`，超时 3 秒。Mapping 删除、状态子资源不匹配规则。仅允许认证身份相符的 Controller 对 Gateway 或 Mapping 单独增删一个保护标记时跳过 Webhook。夹带声明、标签、注解、属主或其他标记变更仍须校验。

### Controller 权限边界

[RBAC 模板](../charts/external-nat-controller/templates/rbac.yaml)默认绑定发布命名空间内的专用 ServiceAccount。VM 用 `controllerUser` 指定与启动参数相同的用户名。配置 `claimAccess=true` 时另行渲染 Claim 消费者权限，需使用 ServiceAccount 身份。

- 集群范围读取 Service 和三种 NAT 资源，更新三种状态及 Gateway、Mapping 主资源，创建 SelfSubjectReview，并可在各命名空间创建和补丁更新 events.k8s.io/v1 Event。主资源更新权限不能仅用 RBAC 限定到 Finalizer。
- 在控制器专用命名空间读取 Secret、ConfigMap，更新策略快照，创建、更新和删除映射 Secret。原生 RBAC 无法按动态名称前缀限制 Secret 写权限，因此同命名空间内的设备凭据及 TLS Secret 也在权限范围内。不要混放其他业务材料。
- Lease 的读取、更新和删除限制到 `external-nat-writer`。Lease 创建和探针所需 Mapping 创建仅限本命名空间，RBAC 无法把创建限制到固定名称或仅 dry-run。限制控制器身份的使用和模拟权限。

两种部署均按[状态写入权限](api.md#资源与策略契约)分别授予主资源和状态子资源权限。只允许控制器维护 `NATGateway/status`，包括验证、冻结、暂停、退避和退役结果。管理网关声明或创建操作资源的身份不因此获得状态写权限。

- 对 `NATGateway` 的 `CREATE` 和修改接入点的 `UPDATE` 检查[接入点唯一性](api.md#网关接入方案)，排除自身，拒绝与其他注册重复的规范化管理主机及端口组合。并发准入可能同时通过，调谐时和写入前再次核对。发现重复时标记相关网关冲突，暂停新建、重建和有争议的写入，仅允许归属明确的清理。消除重复后重新核对，不自动解除已有异常暂停。
- 对 NATGateway 删除、改接或组身份和接口变更，按[引用保护](api.md#有效引用与地址组保护)核对业务、未决、退避、暂停及退役。准入不连接设备。检查整份地址组、授权、默认组、模式及冻结限制，覆盖隐式变化。业务授权、检查周期和静态成员可以独立调整。拒绝设备侧策略、能力开关和原生参数。删除地址组后，Controller 尚未确认旧组退出时拒绝同名重建。排除 status 子资源。
- 对 `NATMapping` 的 `CREATE` 和修改 `spec` 的 `UPDATE` 校验静态格式、字段互斥、不可变引用、[展开上限及容量](api.md#展开数量与存储容量)。对仅增加元数据体积的更新也保护后续状态及清理余量。仅写回状态、仅缩减元数据或由控制器移除专用 Finalizer 不受容量检查阻塞。修改 `spec` 时按展开规模和所需空间判断，输入字节减少不能豁免。业务用户不得写 `status`。依赖未创建不拒绝申请。新建时读取最新网关状态，区分不存在与查询失败，退役中或已退役拒绝。[冻结](#冻结和解除冻结)按业务映射逐项阻塞，不单凭冻结拒绝声明。
- 创建或变更 `NATMapping`、`NATGateway`、`NATGatewayAction` 的 `spec` 时，服务端拒绝其中的未知字段，包括嵌套对象和列表项中的拼写错误及设备参数。不得先裁剪再按省略处理。此规则不限制网关 API 响应的可选扩展字段。
- 创建、更新及 Patch 后仍存在的显式 null 不得触发地址、端口、协议、地址组或冻结范围的默认值。真正删除字段时按省略处理。见[准入实现参考](implementation-notes.md#准入与状态保护)。
- Webhook 启用前可能已有存量对象。调谐首次使用上述资源的每版 `spec` 前，复用原始字段校验。校验失败时报告错误，不据此新增、扩大开放或执行管理操作。保留既有清理责任，独立确认的撤权和删除仍须处理。
- 保护 `NATMapping` 和 `NATGateway` 上的控制器专用 Finalizer。按 API Server 认证身份只允许控制器维护自己的标记，拒绝其他身份预置、单独修改或随 `spec` 一起改动。保护申请启动标记和控制器内部元数据。NAT 的 Webhook 不处理 `VIPReservationClaim`，共享准入按申请者和当前回执约束 Claim 的创建、更新及删除。
- `NATGatewayAction.spec` 创建后不可变。仅允许控制器写入操作状态。对 `DELETE` 核对持久化终态和结束时间，未完成或无法核实时拒绝。已完成的记录允许获授权者手动删除，也可按保留期清理。此检查不阻止状态写回。对 `CREATE` 强制执行[操作容量预检](api.md#管理员操作资源)，按受支持的存储限制和最坏结果大小保留余量。未终态时对增加体积的元数据更新复算剩余写回空间，超限时拒绝更新。仅写入状态不再进行创建准入。
- 校验无外部副作用，支持 dry-run。受保护请求采用 `failurePolicy: Fail`。校验端点不可达、查询失败或无法确认清理状态时拒绝相应请求并说明原因。准入不执行网关操作。
- 跨对象检查存在并发窗口。核对网关 UID 及当前组身份或 Firewall 范围。新建、修改或重建前再次核对网关未进入删除、接入配置未变、冻结边界未被绕过且引用仍有效。并发删除或替换时停止新增并保留旧身份用于清理。首次操作前须在网关上持久化清理用的 Finalizer，确保并发删除时未决操作仍有清理依据。只有旧操作已核清、自有入口清理完成且实际网关退避已结束后才移除。该保护与拒绝删除的准入检查各自生效。

## 多副本与故障接管

**集群内默认双副本，VM 默认单实例，两种方式均可配置单实例或主备。** 所有实例（包括单实例）使用目标集群控制器命名空间中的同一个 Kubernetes Lease 选主。该 Lease 只协调控制器主身份，不决定设备规则的寿命。

只有主实例可以向网关发起映射创建、修改、撤销等操作或执行 `NATGatewayAction`。失去主身份的实例必须停止发起这些操作。备用实例当选后，先同步资源和持久化状态，核对原映射身份、在途请求、待清理入口、[网关退避](#网关暂停与退避)、接入许可、业务映射冻结、暂停及退役状态。结果未知的操作按原身份核对，不能因切主重复创建映射或重复执行恢复请求。

普通未决操作只限制相关入口、端点及可能连带提交的范围。切主后核实已登记的业务失效，优先同步失效结果，不得重放旧的资格或成功状态。只有具体证据表明固定端口或隔离能力可能失效时，才按[网关暂停与退避](#网关暂停与退避)处理。

同一命名空间内的 `external-nat-writer` 每秒续租，发送前核实所有权和 5 秒新鲜度。备用在 Lease 不存在时竞争创建，或在本地观察同一资源版本满 8 秒后条件更新。该窗口不保证业务恢复时间。

单次选主尝试共用 2 秒预算。权限拒绝、旧锁格式、超时和其他异常分别记录 AccessDenied、IncompatibleLease、Timeout 和 LeaseUnavailable，同类连续失败只警告一次。正常备用等待和条件竞争不告警。若一直未选主，核实目标集群、命名空间与 Lease 权限。遇到旧锁先确认旧进程已隔离，不能按 8 秒强制接管。就绪检查成功不证明已经选主。

备用首次确认准入后，排队的业务事件等待接管，不再逐项重复探测。就绪检查继续验证路由。接管后调谐和写入前均重新检查，首次确认记录只能用于故障期间的受限清理。

收到 SIGTERM 或 SIGINT 后，主实例拒绝新轮次并继续续租，最多等待 45 秒让已接纳的调谐完成并保存结果。排空后按 UID 和资源版本条件删除 Lease，删除请求限时 3 秒。建议进程管理器至少预留 60 秒。失租立即取消任期，排空超时不会主动释放 Lease。若未能保存收尾结果，接管者仍须核实 `PendingRound`，即使 Lease 已正常释放。检查进程退出状态及网关记录，按下节处理。

### 旧主隔离与未决操作

[client-go 选主机制](https://pkg.go.dev/k8s.io/client-go/tools/leaderelection) 无法保证旧主已停止向外部设备发送请求。

- 实例失去主身份、无法确认持有权或与 API 分区时停止发送并取消待执行重试。接管时新主先核对原身份、未决操作和[待释放的保留](vip-reservation.md#释放请求跨任期恢复)，旧任期不得覆盖新结果。
- 若有具体迹象表明旧主仍可写入，阻塞受影响入口的重建、接管和释放。由部署环境停止旧进程或切断访问，管理员按网关和旧任期提交 [ConfirmIsolation](#确认旧主隔离)。控制器不管理虚拟机或网络隔离设施。
- 隔离后核对最后可能发出的操作，再核清实际规则。新风险使旧确认失效。无争议的正常切换无需人工确认。即使仅遗留只读轮次，缺少结束证据时也须按[未决轮次恢复](c4-c5-design.md)核实在途请求与退避。候选步骤见[接管与恢复](implementation-notes.md#接管与恢复)。

## 管理员操作入口

**首版运维入口为 `kubectl ext-nat`。** 按 [kubectl 插件命名规则](https://kubernetes.io/docs/tasks/extend-kubectl/kubectl-plugins/#names-with-dashes-and-underscores)，可执行文件名为 `kubectl-ext_nat`。插件使用当前 kubeconfig 和调用者的 Kubernetes 权限。

在仓库根目录构建并验证插件发现，无需连接集群。

```sh
make cli
export PATH="$PWD/bin:$PATH"
kubectl ext-nat --help
```

可使用 `--kubeconfig FILE` 和 `--context NAME` 指定目标。调用者需要有效的 kubeconfig 上下文。运行变更命令前核对当前集群。标准输入和标准错误均为终端时，可阅读目标、事件和影响后输入 `yes` 并回车。其他输入或中断取消确认。多事件时可用 `--incident-id` 选定事件后交互确认。CLI 在交互确认后重读目标并核对展示内容和操作参数。非交互脚本必须显式传入 ID 和 `--yes`。每次提交只创建一份操作，不直接写业务对象或调用网关。

**所需权限**

- 单资源查询只需对应资源的 `get` 或 `list`。`claim list` 和 `claim describe` 默认按 `system:serviceaccount:external-nat-system:external-nat-controller` 及控制器的归属规则过滤。自定义部署用 `--requester system:serviceaccount:<命名空间>:<名称>` 指定实际请求者。过滤不改变调用者权限。列表一次读取匹配范围，映射较多时优先使用命名空间或名称限定范围。
- [协作退出诊断](#协作退出诊断)需要对控制器命名空间的 `external-nat-policy` 和 `external-nat-policy-snapshot` 两份 ConfigMap 有 `get` 权限，对集群级 VIPReservationClaim 和 NATGateway 有 `list` 权限。仅授权给负责协作的运维人员，无需 Secret 权限。
- 提交前通过 `SelfSubjectAccessReview` 检查集群级 `natgatewayactions` 的 `create`，默认等待还检查 `get`。实际权限和准入仍由 API Server 执行。网关操作需要读取指定网关，退役还需列出所有命名空间的映射和集群级操作。
- 清理确认需要读取指定映射和网关。仅在选定入口的公开证据不足或动态地址为空时，按申请 UID 读取单份受限日志，默认控制器命名空间为 `external-nat-system`，可用 `--controller-namespace` 指定。只授权对应 Secret 的 `get`，无需列出 Secret 或读取设备凭据。

[候选制品流程](release.md)为 Linux 和 macOS 分别提供 amd64、arm64 预编译的 `kubectl ext-nat` 插件。四个目标平台为 `linux/amd64`、`linux/arm64`、`darwin/amd64` 和 `darwin/arm64`。

- **手动安装**时，按[附件校验步骤](install.md#从发布附件安装)核验对应平台的压缩包，将解压出的 `kubectl-ext_nat` 放入 `PATH` 中的目录并赋予执行权限。
- **通过 Krew 安装**时，下载随版本发布的 [Krew 插件清单](https://krew.sigs.k8s.io/docs/developer-guide/plugin-manifest/) `ext-nat.yaml`，执行 [`kubectl krew install --manifest=ext-nat.yaml`](https://krew.sigs.k8s.io/docs/developer-guide/testing-locally/)。清单按平台指定同版本插件压缩包的下载地址、SHA-256 校验值和可执行文件路径。首版无需提交到 Krew 官方索引。

使用 Krew 前同样核验清单。候选包尚未公开或主机离线时，核验本地压缩包并按[离线安装示例](release.md#本地制品)指定 `--no-update-index` 和 `--archive`。安装后运行 `kubectl ext-nat --version` 核对实际加载的版本。

CLI 运维功能包括许可网关接入、冻结和解冻新增业务映射、网关恢复、显式退役、旧主隔离确认、[旧映射清理确认](lifecycle.md#设备状态持久化)和以下基础状态查询。提供基于已有状态的诊断和恢复建议。业务申请和网关配置通过清单或 GitOps 管理。

```sh
kubectl ext-nat gateway list
kubectl ext-nat gateway describe edge
kubectl ext-nat mapping list -A
kubectl ext-nat mapping list -A --expand
kubectl ext-nat mapping list -n network-system -o json
kubectl ext-nat mapping list -n network-system --expand -o yaml
kubectl ext-nat mapping describe web-public -n network-system
kubectl ext-nat claim list
kubectl ext-nat claim describe example-claim
kubectl ext-nat action list
kubectl ext-nat action describe resume-edge-abc12
```

`gateway`、`claim` 和 `action` 查询集群级资源。`mapping` 默认查询当前命名空间，可用 `-n` 指定 `NATMapping` 所在的命名空间，`mapping list -A` 列出所有命名空间的映射。示例中的 `web-public` 位于 `network-system`，其引用的 Service 位于 `production`。

`gateway list` 和 `gateway describe` 的 `retiring` 表示任一侧正在退役。控制器确认 `retired` 后，`retiring` 变为 false。详情的 `deviceRetiring` 单独保留设备侧标记。控制器侧退役完成不证明设备可卸载。

### 网关读取诊断

管理员可对照 `NATGateway.status.reason`、`Ready` 条件和 Controller 日志中的 `Gateway probe incomplete`。以下情况均限制扩张，清理及 Claim 交接仍分别依赖完整证据。

| 原因 | 如何判断 |
| --- | --- |
| `GatewayUnknown` | 按 `stage` 和 `failure` 区分请求失败、协议问题、版本不一致或候选依赖的接口信息未知。先对照 `expectedRevision`、`receivedRevision` 和 `invalidatedRead`，跨版读取不能拼成一轮 |
| `ProtectionUnknown` | 同版 status 或 observe 的保护不满足条件、观察覆盖不完整，或存在网关级风险。核对两次保护摘要、三项覆盖和风险数量 |
| `GatewayHealthUnknown`、`GatewayHealthDegraded` | 前述保护检查通过，status 仍报告 Unknown 或 Degraded。运行提示未刷新可能短暂出现 Unknown，单凭原因码无法判断持续时间或根因 |

同一网关首次失败及失败类别变化时记录，单纯版本或数量变化不重复记录。正常读取后再次出错会重新记录。日志只包含网关资源名、受限的版本和状态字段及聚合计数。缺失字段不能当作零风险，运行计数不能证明真实新流已送达。

`stage=observe`、`httpStatus=503`、`failure=EvidenceIncomplete` 表示插件未能提供观察证据。过滤器锁忙是可能原因之一。结合插件同期记录判断，不能仅凭该码认定锁忙。`confirmed` 包含仍可保留的历史确认，遇到 `Degraded` 即使数量等于 `attempted`，也要核对逐址 `previouslyConfirmed` 和 `runtimeVerified`，等待新一轮完整证据。

### 地址组与映射查询

**M4A.5e 当前入口**　管理员读取 `NATGateway.status.interfaces`。与 Controller 同版安装更新后的 NATGateway CRD。接口诊断按逻辑接口和地址族列出状态、地址、类别、原因和观察时间。观测不完整时旧值标为 `stale`，不参与计算。完整枚举中消失的组合不再展示。诊断列表序列化超过 256 KiB 时整份省略，条件 `InterfaceStatusComplete=False`，原因 `StatusCapacityExceeded`。业务侧只使用本声明的 observe 结果。下列查询只使用已有状态。

**网关管理员**通过 gateway describe 查看获准接口及各族当前可用地址、等待稳定的候选、类别、原因和观察时间，未申请时亦可查看。展示地址组配置、能力、接入确认、网关额度、冻结范围、退避与未决轮次。当前网关 API 未单列每组实际占用、有效引用、全部未清责任、本地紧急停用状态或最近完整核对时间。请按需结合映射、操作和插件状态核实，不能从条件变化时间推断最近核对时间。

**业务用户**只读 `NATMapping`。控制器仅向其 `status` 同步当前申请获准查看的组名、地址族、静态或动态模式、实际入口、相关等待或失败原因（含稳定、冻结及能力状态）、[四项条件](gateway-adapter-design.md#逐入口分层状态)和逐入口时间。不披露其他组、其他申请、管理端点、设备对象、内部规则或映射 Secret 内容。逐项遵守[授权与披露限制](api.md#授权规则)。

`mapping list` 默认每份申请一行，带网关、目标 Service 和[申请汇总](api.md#映射结果与汇总)。`--expand` 展开 `status.mappings[].endpoints[]`，按实际地址、协议、端口和目标展示，区分申请组名称或当前下标、网关地址组或 Firewall，并列出核对依据、四项条件及时间。`mapping describe` 另列[阻塞原因及清理进度](lifecycle.md#逐入口生命周期)。旧目标清理记录不重复计作当前请求。原申请结束后，管理员在保留资源上跟进释放。

```text
NAME         GATEWAY   SERVICE   CONFIRMED   WAITING   STATUS           LAST-CHECKED
web-public   edge      web       5/6         0         PartialSuccess   10:30
api-public   edge      api       6/6         0         Degraded         10:30
vpn-public   edge      vpn       0/0         1         Pending          -
```

- 先检查当前申请 UID、`observedGeneration` 和删除标记。代次落后或申请已进入删除时，汇总标明“待核对”或“删除中”，当前计数和时间显示 `-`。详情可按权限标注历史代次及清理进度，不能沿用旧版 `Ready`。以下汇总只用于当前代次。
- `CONFIRMED` 按已确认数 / 当前已尝试的实际入口数汇总，逐项以 observe 为准。只有[满足确认条件](gateway-adapter-design.md#下游消费边界)才计入。同一 observe 中已知的 waiting 按地址另计 `WAITING` 并列明原因。没有实际项也无逐址明细时，只按等待中的逻辑项计一次。仅 interfaces 可见的候选不拼成业务项或向业务用户披露。不能用 0/0 隐藏错误。
- 当前可见项因必要证据不足而无法核实是否正常时，汇总优先显示 `Degraded`，例如依赖读取失败、网关不可达、配置或运行核对不完整、提交结果未明。同时列出已知失败和等待原因。
- 降级期间只沿用同一入口版本仍有依据的历史确认数，不能据此认定当前资格已核实。明确撤权、目标失效、已知规则偏差或影响提交结论的未决操作须移出确认数。资格未知时不得新增确认。
- 其余情况，全部确认且正常为 `Ready`，仅等待为 `Pending`，有确认且另有失败或等待为 `PartialSuccess`，无确认且有明确失败为 `Failed`。缺 VIP、等待首次保留或动态地址就绪等已知等待不因某个逐项条件为 Unknown 就算作降级。汇总与[资源级 Ready 条件](api.md#映射结果与汇总)均不替代逐项证据。
- `LAST-CHECKED` 始终取所有可见当前入口 `lastCheckedAt` 的最大值，无记录显示 `-`。不按状态挑时间，不按时间改变状态。展开、详情及结构化逐项输出保留各项独立时间。

列出详情前先遵守[引用拒绝时的披露限制](api.md#授权规则)，不得通过计数或展开推测被拒绝的目标。遇到[容量超限](api.md#展开数量与存储容量)，汇总、`--expand`、JSON 和 YAML 都须标明结果不完整、已列出数量及未展开数量或下界。只展示已保存条目和超限摘要，不生成虚构的失败项。

**`claim list` 按本消费者的 `VIPReservationClaim` 每份申请一行**，展示资源名称、目标 Service UID、VIP、协议、Service 端口和当前保留状态。`claim describe` 展示指定资源的保留或释放请求、负载均衡控制器的确认结果及等待或失败原因。

**External NAT Controller 仅在引用获准时按 VIP、协议和 Service 端口将关联的保留状态同步到 `NATMapping.status`。** 协作模式下记录关联的 `VIPReservationClaim` 名称、当前保留状态及与本申请相关的等待或失败原因，区分等待确认、已保留和等待释放。共享保留状态变化时，更新各关联映射，不披露其他申请的详情。独立模式下的条目标明无需协作保留。

`mapping describe` 直接读取目标 `NATMapping` 及其 `status`，不请求集群级 `VIPReservationClaim` 或 `NATGateway`。业务用户只需有权读取对应命名空间内的该映射，无需集群级权限。`claim list` 和 `claim describe` 分别要求对集群级 `VIPReservationClaim` 的 `list` 和 `get` 权限。

基础查询支持 `-o json` 和 `-o yaml`。两种格式均可与 `mapping list --expand` 组合，保留相应视图的数据粒度。结构化结果写入标准输出，诊断信息写入标准错误，便于脚本解析。

查询直接读取已有资源及其 `status`，不创建操作资源，不要求调用者具备提交恢复请求的权限，也不读取设备凭据或映射 Secret。详情应能查看网关暂停原因、映射逐项结果和操作执行结果。

`gateway describe` 按已有条件和事件提供排障建议。状态过期时查询不能作为操作许可。业务查询只展示相关入口的脱敏结果。状态可能因控制器失联而滞后，最后访问时间不触发清理。

## OPNsense 插件安装与维护

1. 首版按实际测试环境公布覆盖范围，当前隔离基线为 OPNsense 26.7 CE Nano amd64。Status 页面单独提示未测试版本，运维人员自行评估，无需额外确认。版本提示不授予设备资格。网关管理员核验独立 pkg 安装包及校验信息，手动安装和升级。插件与控制器独立发布，既不随 Chart 安装，也不由 CLI 远程安装。现有 amd64 隔离实验证据不等于版本或架构支持承诺。
2. 首次安装按配对插件仓库 `opnsense-external-nat/docs/p8c.md` 的「首次安装」完成建库、注册、加载和核验。已有部署先备份并核查原有授权，禁止重新初始化。管理员预留受管范围和标签，确认 rdr、过滤两个固定尾部调用点，配置本地允许规则和容量限制。一个实际网关只交由一个管理实例写入。使用原生 API 认证与专用 ACL 分离读取、受管写入和本地管理。不得把紧急停用或孤儿强制清理权限交给控制器。
3. 控制器在运行时核实 API 版本、ACL 和能力，按[兼容等级](gateway-api.md#兼容性与操作范围)限制读取与写入。CleanupOnly 可查健康和接口，只可按 ID 纯删除。Unsupported 只复查 capabilities，告警并保留原责任，旧视图标记过期。插件缺失或状态不明时也不得假定设备已停转或本地保护有效。正常升级保留声明和限制，能力或接入条件变化时复验。
4. 恢复历史备份前隔离网络与旧写入方，防止配置版本回退和旧声明恢复。控制器先全量核对。归属无法还原时，按[历史恢复与孤儿处置](opnsense.md#历史恢复与孤儿处置)逐项核清。管理员复验后才解除隔离。

## 接入验证

管理员在首次接入、设备能力或网络接入条件发生变化时验证实际使用路径。无需按普通端口、授权网段或地址组名称逐一复验。

1. 验证部署来源到 HTTPS 接口的路由、TLS 身份、专用凭据权限和 VIP 路由。核实受管范围独占、管理服务和预留占用、管理员拒绝顺序、共享提交及其他写入方的协调。记录只读接口能看到的范围及权限风险。
2. 对启用的地址族、模式、协议和端口组合进行代表性验证。比较保存、提交、持久化和运行效果，覆盖固定端口冲突、撤销、重载和迟到执行。确认 IPv6 转换没有额外开放直连。分别验证新流关闭及旧 TCP、UDP 会话在端点复用时的风险。网关自行管理连接状态，管理员无法接受残留风险时不开放该范围。
3. 在本地验证 OPNsense 独立 Anchor 的应用、恢复与运行核对。按启用范围核实同端口不同地址隔离、共享入口独立撤销、动态空集预建、换址及未批准地址无提前曝光。设备管理员只在本地启用已验证组合。

## 网关暂停与退避

- 管理地址或指定源 IP 不可用、认证失败或信任不符时，该网关报错并按设备约束退避重查，不回退到另一来源、身份或网关。收到有效 `Retry-After` 时按[错误体中的 retryScope](gateway-api.md#错误与退避)持久化退避范围和最早可重试时间。`Write` 暂停全部受管写入，`All` 或范围不明时暂停该网关所有管理请求。重启和切主不绕过。退避不阻止本地失效和记录。
- 普通端口占用逐项处理。已证实违反固定端口或隔离前提时，立即持久化绑定网关 UID 和范围的暂停事件，阻止该网关新建、重建。已有合法项继续核对，安全的清理仍执行。共享提交争议按[提交边界](gateway-adapter-design.md#提交前复核)单独阻塞，不借其他提交绕过。
- 怀疑违规结果未落盘时先暂停新增与重建，自动核实。明确排除后解除临时限制，确认违规或无法判定时转人工并保留事件 ID。无法持久化时禁止依赖该记录的写入，接管后从未决风险恢复。管理员完成隔离、纠正或复验后提交 [Resume](#恢复网关)。已知未决风险仍须单独解决。
- 网关插件证实固定端口或隔离违规后须立即在设备侧持久暂停新增及所有恢复，包括启动重放和缺失修复。撤销违规规则，其他合法运行项和安全清理继续。事件须独立于入口保留，记录失败且无法保证重启保护时告警并要求管理员隔离。控制器接管或重连时先同步事件，按[双侧恢复](opnsense.md#严重违规的协调恢复)处理。
- 只有网关管理员能操作紧急停用。停用时禁止新增、修改和恢复，撤销并核实全部受管转发，保留声明和清理通道。解除后须由控制器全量复核并逐项明确恢复。集群依赖异常、冻结或仅控制器侧的限制不能保证阻止插件在持续授权内首次开放或恢复，必要时由管理员隔离或紧急停用。

## 提交管理操作

七种操作使用同一个 [NATGatewayAction 契约](api.md#管理员操作资源)。

### 确认网关能力

保留 ConfirmCapabilities 操作名用于首次接入或维护复验。确认范围限于网关 UID、管理端点、认证绑定、隔离、预留和实际转发路径。Controller 与插件使用[统一协议](gateway-api.md)。原生诊断由设备管理员核实，插件管理可用能力，不重复审批共享组合、地址类别和匹配实现。

管理员用 `kubectl ext-nat gateway describe edge` 查看接入条件、确认 ID 和插件公布的能力，通过[接入验证](#接入验证)后执行确认。操作不修改设备、不创建测试规则、不授予业务权限。普通端口、同一路径的授权、组成员及可用 IP 变化无需复验。固件、路径或隔离变化由管理员先隔离再复验，未通过保持隔离。确认不解除冻结、暂停或退避。

```sh
kubectl ext-nat gateway confirm-capabilities edge --confirmation-id verify-001 --yes
```

```yaml
apiVersion: external-nat.clemon.icu/v1alpha1
kind: NATGatewayAction
metadata:
  generateName: confirm-capabilities-edge-
spec:
  gateway: edge
  action: ConfirmCapabilities
  confirmationID: verify-001
```

执行前复核网关 UID、接入条件和确认 ID。条件变化、ID 已用、网关删除或退役时拒绝。持久记录确认与操作 UID，成功后更新确认 ID，清理历史操作不影响结果。

### 冻结和解除冻结

管理员可在网关有引用或已暂停时执行冻结，交互时展示网关、范围、当前状态和影响。`Freeze`、`Unfreeze` 复用同一操作资源，默认针对整台网关。`--group NAME` 与 `--firewall` 互斥，分别对应候选字段 `spec.group`、`spec.firewall: true`。每次操作均使用对应范围当前的确认 ID。

```sh
kubectl ext-nat gateway freeze edge --confirmation-id freeze-002 --yes
kubectl ext-nat gateway unfreeze edge --confirmation-id unfreeze-003 --yes
kubectl ext-nat gateway freeze edge --group production
kubectl ext-nat gateway unfreeze edge --group production
kubectl ext-nat gateway freeze edge --firewall
kubectl ext-nat gateway unfreeze edge --firewall
```

```yaml
apiVersion: external-nat.clemon.icu/v1alpha1
kind: NATGatewayAction
metadata:
  generateName: freeze-edge-
spec:
  gateway: edge
  action: Freeze
  confirmationID: freeze-002
---
apiVersion: external-nat.clemon.icu/v1alpha1
kind: NATGatewayAction
metadata:
  generateName: unfreeze-edge-
spec:
  gateway: edge
  action: Unfreeze
  confirmationID: unfreeze-003
```

**冻结只阻止范围内的新增业务映射。** 网关整体覆盖所有模式，单个组只覆盖该组的 DNAT，Firewall 只覆盖 IPv6 直连。可以提交符合准入要求的声明，控制器逐项报告等待解冻。多级冻结独立，任一适用限制仍在时都不得新增。正常删除、撤权和清理继续。

**以插件已接纳的逻辑映射为准。** 按映射 Secret 中原业务身份、意图和插件逻辑声明核对，包含动态零地址声明和丢响应后重查确认的接纳。仅有引用或排队记录不能认定已接纳。冻结阻止 Controller 新增业务，不撤回已提交的持续授权。

| 变化 | 冻结范围内的处理 |
| --- | --- |
| 已有合法业务核对、修复原规则 | 允许。须能确认归属，无未决风险且仍满足授权、端点保护和其他写入条件 |
| 已接纳业务的首次开放、动态地址新增、换址、重连和普通重试 | 插件在原授权内自主执行，仍须通过本地检查。停止项不能自动恢复 |
| 新申请、增加端口或协议、新增静态成员、使用其他组 | 新增部分等待解冻，不能借已有引用扩展。与其他组或模式无关的原业务照常运行 |
| 更换目标 VIP、Service 同名重建、替换静态地址、撤销后再申请 | 必须失效的旧项先清理，替代项按新增处理。普通设备漂移修复与已撤回的业务重新申请分别判断 |

**配置变更。** 禁止将冻结组新设为默认组，网关整体冻结时禁止切换默认组及 DNAT 与 Firewall 相互转换。局部冻结时禁止切换到冻结目标，可迁往未冻结范围。删除规则和撤权照常执行。实际目标随后才确定时仍按上表判断。

已确认原业务仅因安全保护停止时，冻结本身不阻止重新核实后显式 Restore，其他暂停条件仍优先。原声明已撤回的重新申请按新增处理。

**生效与恢复。** 冻结以 NATGateway.status 条件写入为准。新写前复核。在途请求先查接纳结果，不比较两端时钟，不根据响应到达顺序判定。无法确认时禁止新增，保留保护与清理。切主沿用持久状态，不另存冻结清单。解冻自动重算。立即断流用设备紧急停用或隔离。

**上述三种操作使用 `spec.confirmationID`。** 控制器在网关状态中为每种当前可执行的操作提供独立确认 ID，绑定网关 UID 和操作类型。接入许可另绑定本次许可或复验范围与接入条件，冻结和解冻另绑定具体范围、组身份及冻结状态版本。相关条件变化即更换，恢复旧配置也不能复用。交互模式展示当前内容后确认。非交互模式必须同时指定 `--confirmation-id` 和 `--yes`，不得自动补齐。CLI 提交前与控制器执行前都须检查。与下述异常处理操作的 ID 不可混用。

### 恢复网关

交互执行 `kubectl ext-nat gateway resume edge` 时，CLI 先展示目标网关、当前异常 ID、暂停原因和非预期入口的清理状态，经管理员确认后创建一份操作请求。

`Resume` 适用于已确认的固定端口或隔离违规和自动核实无结论后转人工的事件。后者须由管理员在网关侧核实，明确确认可恢复新建。控制器只解除对应事件的限制，其他未解除事件、旧主隔离和入口占用检查仍然有效。若发现新的违规，须使用新事件 ID。单独恢复网关不能确认旧映射已清理。

网关插件已暂停时，控制器将当前设备事件及规范化违规原因绑定到网关 UID 和暂停事件。管理员核实并复验后提交同一 `Resume`。控制器先在[网关暂停事件](opnsense.md#严重违规的协调恢复)中持久化解除意图和操作 UID，再按匹配的插件事件及当前网关版本请求解除。该操作不依赖映射 Secret，也不改变其回收条件。仍有违规时拒绝。响应丢失或切主时按原操作重查，确认该事件在插件侧解除后才完成控制器侧解除并回写。新事件不受旧操作影响。该操作不解除紧急停用，也不代替明确停止项的重新授权。

**四种异常处理操作非交互提交时必须同时提供 `--incident-id` 和 `--yes`。** 缺少任一参数或异常 ID 为空时，CLI 以非零退出码返回，不创建操作资源。网关恢复、退役、旧主隔离确认均须显式提供对应类型的当前事件 ID，不匹配时拒绝提交。批量清理确认须明确关联每个入口及其异常 ID，按上述规则逐项判断是否过期。CLI 不得自动代入当前异常 ID。等待选项只影响提交后的行为，不能代替确认。

```sh
kubectl ext-nat gateway resume edge --incident-id incident-001 --yes
```

以下为对应的操作资源示例。

```yaml
apiVersion: external-nat.clemon.icu/v1alpha1
kind: NATGatewayAction
metadata:
  generateName: resume-edge-
spec:
  gateway: edge
  action: Resume
  incidentID: incident-001
```

### 退役暂停中的网关

管理员可先[冻结新增业务映射](#冻结和解除冻结)，再停止申请来源，解除全部有效引用并核清入口。交互执行 `kubectl ext-nat gateway retire edge` 时，CLI 展示网关 UID、接入点、暂停事件、残留引用及不可恢复使用的后果。非交互示例及对应候选资源如下。

```sh
kubectl ext-nat gateway retire edge --incident-id incident-001 --yes
```

```yaml
apiVersion: external-nat.clemon.icu/v1alpha1
kind: NATGatewayAction
metadata:
  generateName: retire-edge-
spec:
  gateway: edge
  action: Retire
  incidentID: incident-001
```

1. 仅接受当前已确认违规或已转人工的暂停事件。核清所有命名空间的有效引用、未决请求、旧主风险、残留入口、待写回操作和释放责任。存在阻塞或证据不足时拒绝退役并保留暂停。退役不能强制删除申请或豁免清理。
2. 以网关 UID、事件和资源版本为条件锁定退役意图，阻止新引用和恢复，重新核对并发有效引用。若出现阻塞则保持暂停、报告原因，解除本次退役意图，核清后重新提交。切主后按原操作 UID 接续核对，不能开放新建。
3. 若已观察到设备永久退役，还须同版核实设备无事件、无残留及零用量。核对通过后写入 `Retired` 并持久化本次操作结果。管理员等待所有网关退避结束后可删除网关资源。退役不恢复使用，也不修改 Git。重新注册须[重新验证能力](api.md#网关接入方案)，不得将退役当作故障修复证明。

### 确认旧主隔离

`kubectl ext-nat gateway describe edge` 显示当前隔离事件、旧主身份及任期、涉及的网关和未决操作。管理员在部署环境中核实旧进程已停止或已切断其对目标网关的访问，再交互执行 `kubectl ext-nat gateway confirm-isolation edge`，逐项核对展示的范围。CLI 和控制器均不调用虚拟化平台。非交互示例如下。

```sh
kubectl ext-nat gateway confirm-isolation edge --incident-id isolation-002 --yes
```

```yaml
apiVersion: external-nat.clemon.icu/v1alpha1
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

### 映射记录恢复

[自动核实](lifecycle.md#映射-secret-缺失或损坏)不足时，管理员在受控维护环境将指定申请的备份或盘点清单作为临时只读输入交给控制器，例如仅向维护中的主实例挂载一份文件。限定申请 UID、原网关和涉及的端点，不含认证材料。使用后移除。普通业务、查询和清理确认操作没有写入映射 Secret 的权限。

控制器核对输入与设备、保留及未决风险，只有控制器能写回该申请的映射 Secret。盘点结果仅供核实，不能直接恢复归属、授予写权限或充当清理完成证明。范围未核全时保留阻塞和已知项，切主后继续。已能定位的旧项方可按下节逐项确认。

### 确认旧映射已清理

完成必要的[旧主隔离](#旧主隔离与未决操作)后，管理员用 `kubectl ext-nat mapping describe web-public -n network-system` 查看旧入口、网关、申请 UID、入口 ID 和当前异常 ID，在网关侧逐项核实运行规则、持久化配置、未决提交、回滚及迟到写入，确认满足[清理判据](lifecycle.md#清理完成判据)。旧项因撤权不可见，或需要核实[空地址组的原生规则](api.md#管理员操作资源)时，有权限的管理员按申请 UID 读取控制器命名空间的[映射 Secret](lifecycle.md#设备状态持久化)。仅在执行清理确认需要补齐受限详情时，CLI 使用调用者权限读取指定记录，无法核实时拒绝提交。普通状态查询不读该记录。若 Secret 已丢失，先[核实并恢复能定位的旧责任](lifecycle.md#映射-secret-缺失或损坏)，禁止仅凭当前声明提交确认。交互模式用 `--entry` 指定单条入口，CLI 展示完整目标和异常供确认。

```sh
kubectl ext-nat mapping confirm-cleanup web-public -n network-system --entry entry-01
```

非交互模式每个 `--incident-id` 都用 `入口ID=异常ID` 显式配对，单条传一次，批量重复传入。每次最多确认 256 项，拆批时重新核实剩余入口的当前异常 ID。缺少确认、配对不完整或入口重复时不提交。CLI 从指定的申请读取网关和 UID，不能补填未指定的入口或异常 ID。

```sh
kubectl ext-nat mapping confirm-cleanup web-public -n network-system \
  --incident-id entry-01=incident-101 --incident-id entry-02=incident-102 --yes
```

```yaml
apiVersion: external-nat.clemon.icu/v1alpha1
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

已生效但结果尚未写回的操作，接管后按原依据补写，不重复执行。执行结果未知时保持 `Running` 并报告原因。全部条目都有结果后，按[操作状态](api.md#操作状态)持久化 `phase: Completed`、最终 `result` 和 `finishedAt`。详见[操作结果回写](implementation-notes.md#操作结果回写)。

**CLI 默认同步等待执行结果。** 提交成功后向标准错误输出 `NATGatewayAction` 名称，等待控制器回写最终结果。操作全部成功时以零退出码返回，失败或部分成功时显示失败项及原因并以非零退出码返回。

- `--wait=false` 提交成功后标准输出只返回操作名称，JSON 和 YAML 返回仅含 `name` 的对象。此时退出码为零只表示提交成功，执行结果以对应 `NATGatewayAction.status` 为准。
- `--timeout` 限制提交后等待结果的时长，默认 `2m`。创建请求回复不明时也会给出预先生成的唯一操作名，先使用相同集群上下文执行 `kubectl ext-nat action describe <名称>` 核实。超时后 CLI 以非零退出码退出，说明结果尚未确认并显示操作名称。超时或 CLI 断开都不会取消已提交的操作。管理员可以用 `kubectl get natgatewayaction <名称> -o yaml` 查询原操作，无需重新提交。

**已结束的 `NATGatewayAction` 默认保留 7 天，保留时长由管理员通过 ConfigMap 配置。** 成功、部分成功和失败的操作均从控制器记录的执行结束时间起算，保留期满后由控制器自动删除操作资源。等待中、执行中或无法确认结束时间的操作不参与自动清理。清理历史记录不改变网关和映射的当前状态。

## 清理期间的网关状态

发送撤销请求的轮次仍会记录新发现的暂停、退役与健康异常，并撤销过期的 Ready=True。只有重新取得当前代次的完整证据后才恢复就绪。网关未就绪时仍可按独立核验结果清理，不能据此推断先前请求未生效。若网关探测期间修改了配置，请核对条件的 observedGeneration。

## 停机与退役

- **暂时停机**时停止新操作，按[旧主隔离](#旧主隔离与未决操作)处理发送队列。保留控制器命名空间、CRD、快照、映射 Secret、认证 Secret 和各资源状态。停机不会撤销规则，全部副本离线时最后写回的状态可能长期陈旧，公网入口也可能持续开放。准入端点不可达时受保护请求会被拒绝。 两种插件仍执行本地保护，原授权可继续首次开放、跟随地址、重试和恢复。
- **切换部署方式**时沿用目标集群、命名空间和选主 Lease。核实新实例的权限、准入端点和设备管理路径，若实际出口或隔离条件改变，执行[维护复验](#确认网关能力)。切换准入配置后再撤下旧端点。新主按接管流程恢复，不并行启用独立的主实例，不删除持久化状态。

**完整退役**按以下顺序执行。保留控制器、负载均衡控制器、准入端点及原身份清理通道，直到交接完成。

1. 停止申请来源与 GitOps 自动重建，冻结整台网关。核清旧主隔离、在途请求及历史回退。冻结只限制新增，不能阻止设备按已有声明自主恢复。
2. **先处理设备暂停事件，再启动永久退役。** 在隔离条件下复核设备、修复违规，按[恢复网关](#恢复网关)逐项处理插件事件。确认设备事件已清空且原操作已结束。无法安全恢复或证据不全时保持隔离，不要为了卸载解除保护。仅控制器侧保留的暂停事件按第 4 步处理。
3. 管理员按配对插件仓库 `opnsense-external-nat/docs/p8c.md` 的「永久退役与卸载」确认本地永久退役。此操作不可逆。保留查询与显式清理通道，删除各命名空间的申请，核实规则撤销、VIP 释放、操作结束以及无残留责任。退役后若出现新设备事件，保留现场和数据库，禁止强制卸载。
4. 正常网关在整机冻结、同一 revision 的 status 与 observe 完整证明设备退役、用量归零、引用与未决风险核清后自动写入 `Retired=True`。仍有控制器侧暂停时，须按[退役暂停中的网关](#退役暂停中的网关)显式提交 `Retire`。控制器按网关身份保留已观察到的永久退役标记。退役后再次读到未退役状态时保持隔离并排查设备回退。不能用 `Resume` 解除永久退役，也不能用旧退役标记替代当前核验。
5. 确认控制器退役、退避结束后删除网关，核实清理记录、Claim 和旧请求全部核清。完成交接后才撤销写权限、移除调用点并卸载插件。不得强删 Finalizer。

- 业务资源已清空后，先移除本控制器的 Webhook 注册，再停止实例、移除准入端点和运行权限。核对操作历史及快照的保留需求后清理专属数据。卸载前排除其他使用者，不能连带删除共享命名空间或仍存有资源的 CRD。只有明确不再使用并已处理所有实例时才单独移除 CRD。
- **集群永久丢失**时，由管理员隔离设备及旧写入方，核实遗留规则、在途变更和端点分配，逐项处理后再允许复用。不得仅按描述、地址或时间批量删除或接管规则。

## 运行监控

[采集、指标口径与告警排障](monitoring.md)适用于两种部署方式。集群内和 VM 部署均提供结构化日志、Kubernetes Events、自定义资源 `status` 和 Prometheus `/metrics` 端点。首版提供可选 ServiceMonitor 和告警示例，不交付 Grafana 面板或 OpenTelemetry 追踪。

| 指标 | 统计口径 |
| --- | --- |
| 网关状态 | 按网关报告当前可用性和是否暂停新建映射，并区分待验证、各级冻结、退役及待隔离确认 |
| OPNsense 插件 | 监测兼容性、授权读取失败、控制器最近完整观察、紧急停用、严重违规、容量及待清理风险。区分两侧暂停。实际入口提交失败不能直接归因于插件自主恢复 |
| 映射数量 | 按网关和状态统计当前映射条目，部分成功的申请按各条实际结果分别计数 |
| 调谐与恢复 | 按网关分别累计核对失败和提交失败，统计未决操作数与清理阻塞数。恢复后保留累计值 |
| 请求与连接 | 按操作和有限结果类别统计网关请求延迟、连接失败与重试 |
| 主备与接管 | 按实例展示主身份、续租失败及未核实轮次 |
| 端口冲突 | 按网关统计当前因公网入口冲突而受阻的映射条目，冲突解除后移出统计 |

同一条目重复调谐时，当前数量不重复累加。逐条排查使用资源状态、事件和日志，指标标签不包含映射名称、VIP、端口或原始错误文本。所有输出均不得泄露凭据、会话、设备对象详情或完整响应。

## Claim 访问与初始化

启用时先由 LB 管理方授权实际消费者，确认 Claim CRD、准入策略与 Deny Binding 已生效。再启用 Controller 的 Claim 访问，核对所有实例的实际认证身份和监听，最后配置 Cooperative 策略并开放申请。

退出时先停新增协作申请，撤回旧业务并核清设备与 VIP 责任，移除 Cooperative 授权。保留原身份、访问和监听，等待主实例自动写回并回读 `claimRequester=none`。确认当前策略已同步、无残留协作责任或阻塞风险后，才关闭 Claim 访问并撤销专属权限和 LB 消费者授权。Helm 升级关闭 `claimAccess` 会移除其管理的专属 RBAC，应在升级前完成核验。仅重新 apply 原生清单会保留旧授权，须另行核对并撤销。正常退出禁止手改快照。

全新部署且确认无历史责任时，在控制器命名空间仅首次创建配置快照，例如 `kubectl -n external-nat-system create configmap external-nat-policy-snapshot --from-literal=claimRequester=none`。该快照后续由控制器独占更新。已有环境先按[切换要求](claim-design.md#切换与待协调)核清旧责任，保留原快照和撤权依据，仅在核清后按原版本初始化字段。禁止用这一命令修复丢失的历史。

纯独立部署默认关闭 Claim 访问。需要协作时先按 LB 同版说明验证消费者补丁、策略及 Deny Binding，再启用 Chart 的 `claimAccess` 或按实际身份单独应用[消费者授权示例](../config/examples/claim-consumer.yaml)，启用 `--claim-access --controller-user=system:serviceaccount:external-nat-system:external-nat-controller`。所有副本共用同一身份和[策略](api.md#策略-configmap)。保持访问直至旧申请、风险和交接全部核清，确认快照 claimRequester 已回到 none 后再关闭开关并撤销专用授权。授权不包含 LB 的状态、CRD、准入和批量删除。

两种模式下，每个实例启动前均通过 `authentication.k8s.io/v1` 的 `SelfSubjectReview` 核实当前客户端用户名，限时 10 秒。部署前以实际身份执行 `kubectl auth whoami`，核对用户名与配置，确保允许创建 `selfsubjectreviews`。独立模式支持非匿名用户，启用 Claim 访问要求专用 ServiceAccount。两种模式均拒绝名为 `default` 的 ServiceAccount，已有部署见[升级前身份检查](install.md#升级和重装)。核验失败时进程退出，修复权限或配置后重启。首次绑定协作身份时还会重新核实。

**仅限身份异常恢复**。已绑定的快照不会随参数变更自动换人。旧快照中的身份若有误，先停止新增并隔离旧写入者。能恢复原身份时，用原身份和权限清理至标记回到 `none`。

原身份无法恢复时，管理员须核对所有历史身份、Claim、映射 Secret、未决操作与设备风险。只有已证明无遗留责任，且**当前源策略和已提交快照中的策略均有效、均不含 Cooperative 授权**，才可按快照原 UID 和 resourceVersion 条件修复 `claimRequester` 为 `none`，保留其他字段。发生冲突须重新核查。

即使源策略已改为全独立，只要快照仍含 Cooperative，就禁止单独修改 requester。Controller 会先校验快照绑定，`none` 与协作策略冲突会阻止新策略同步。任一条件无法确认时保持阻塞，按[历史责任与身份交接要求](claim-design.md#切换与待协调)核查，禁止删除或重建快照。

### 协作退出诊断

以下命令适用于 1.1.0 CLI，1.0.0 不含此子命令。

```sh
kubectl ext-nat claim status
kubectl ext-nat claim status --controller-namespace nat-system \
  --requester system:serviceaccount:nat-system:nat-writer -o json
```

默认在 `external-nat-system` 查询。未传 `--requester` 时按所选命名空间的 `external-nat-controller` 推导，自定义 SA 或 VM 请指定完整实际身份。

| 输出 | 解释 |
|---|---|
| `policySynced` | 仅比较源策略 UID、资源版本与快照来源，以及两份正文。身份匹配和主实例运行情况须另外核实。 |
| `policyCooperative`、`snapshotCooperative` | 分别反映源策略和已保存策略是否包含协作授权。仅初始化标记时后者为 null。 |
| `claimRequester` | 快照标记为 `none`，或与指定身份 `matched`、`mismatch`。初装也可出现 `none`。 |
| `liveBlockingClaims` | 实时统计名称以 `ext-nat-` 开头或 requester 匹配的对象，包含未完整归属的记录。`claim list` 为空仍可能阻塞。身份不符时返回 null，表格显示短横线。 |
| `gatewayCount`、`staleGateways`、`claimDrainBlockedGateways`、`pendingRoundGateways`、`unsafeEndpointCount` | 全部网关的公开状态汇总。状态可能滞后，明确归属独立责任的端点风险未必阻塞协作退出。 |

各项分别读取，权限不足、对象缺失或查询失败时停止并核查。命令不查责任 Secret、监听状态或写入任期，无法证明主实例已完成全局核验。不要把计数为零、标记为 `none` 或命令成功作为自动撤权条件。

升级本版本前先更新 NATGateway CRD，确认 status.claimDrainBlocked 字段可持久化。该字段记录没有目标明细等无法归属的网关风险，阻止撤销 Claim 权限和删除或迁移网关。旧版运行期间没有记录的风险需在撤权前逐网关完成有效的完整观察。不要手工清空风险标记。

### 首次 Claim 创建结果不明

`ClaimCreateUnknown` 表示已登记创建，但尚未绑定原 Claim。即使请求从未抵达，重启后也无法凭空列表区分它和迟到请求。控制器保留责任及原请求 ID，定期直读；原请求出现后按身份绑定，撤单中的记录继续清理。删除期间可按日志中的 Claim 名称查找，不能通过重复创建、清除 Finalizer 或删除 Secret 解卡。

如确认需要人工恢复，先停止并隔离全部写入副本，核对快照身份、原 NATMapping 与 Secret 的 UID 和启动绑定、Service、端点、请求 ID。检查 API Server 及代理的请求记录，须有独立证据证明原提交未发生或已最终拒绝，所有在途写入和重试都已终止。再以原身份核对 Claim 路由正常、对象不存在，且原条目从未绑定、无设备操作或风险。证据不足、对象冲突或有其他关联责任时保持隔离。

仅在上述条件全部成立时，由管理员离线使用本版本日志编解码规则，按原 Secret UID 和 resourceVersion 条件更新该条目的 Creating 为 false，保留原请求 ID、清理状态和其他字段，按 encode 规则同步更新校验值。回读核实后恢复控制器，由正常调谐重新检查授权、需求、负责方或完成撤单。任何冲突均须重新核查。本步骤不提供自动超时解锁。

### Claim 访问诊断

全局收尾遇到确认未到、设备风险未清或探测未结束时保留责任，按 30 秒周期复核，事件也可提前唤醒。撤权时的快照版本冲突触发短期重排，全局扫描返回的 API 异常按队列退避。交接前及交接中的 Claim 更新异常日志按 takeover、mark-release、release、renew 标明操作。收到 Released 后的更新和删除失败由调谐队列重试。上述分操作日志及监听失败按 access-denied、conflict、invalid、not-found、unavailable 分类，不记录原始响应。监听无法建立时核对 list、watch 阶段和身份授权，流错误查看 stream。恢复后仍以直读的当前身份及正式回执为准。
