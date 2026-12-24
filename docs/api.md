# 资源与策略契约

[需求总览](requirements.md) · [验收场景](acceptance.md)

字段和示例供首版设计使用，尚未生成可安装的 CRD。本页定义对外契约，通用失败行为见[故障处理](requirements.md#故障处理)。

| 资源 | 作用域 | 声明与结果 |
| --- | --- | --- |
| `NATMapping` | 应用命名空间 | 应用声明 `serviceRef`、`gateway` 和 `mappings`。控制器写入[逐项状态](lifecycle.md#发布结果与-dns-协作) |
| `NATGateway` | 集群 | 管理员指定接入点和授权。控制器报告能力、可用性、暂停事件和异常原因 |
| `VIPReservation` | 集群 | External NAT Controller 声明 Service UID、VIP、协议、Service 端口、类名和保留或释放意图。负载均衡控制器写入[保留结果](vip-reservation.md#共享保留与职责分工) |
| `NATGatewayAction` | 集群 | 管理员通过 CLI 提交一次操作，控制器记录执行结果、原因和结束时间 |

四种资源均启用独立的 [status 子资源](https://kubernetes.io/docs/tasks/extend-kubernetes/custom-resources/custom-resource-definitions/#status-subresource)。只有 External NAT Controller 能写 `NATMapping/status`、`NATGateway/status` 和 `NATGatewayAction/status`。仅获准的负载均衡控制器能写 `VIPReservation/status`。主资源写权限不包含状态写权限，普通更新或 GitOps 同步不能覆盖状态。

## 策略 ConfigMap

管理员在控制器命名空间维护一份策略配置。以下为候选结构，示例的跨命名空间规则允许后文的 `network-system/web-public` 引用 `production/web`。示例中未指定类名的 Service 由支持协作协议的默认负载均衡控制器负责。仅对由管理员保证端点不提前复用的 `example.org/reserved` 使用独立模式。

```yaml
apiVersion: v1
kind: ConfigMap
metadata:
  name: external-nat-policy
  namespace: external-nat-system
data:
  policy.yaml: |
    defaultFamilies: [IPv4, IPv6]
    crossNamespaceRefs:
      - from: ["network-system"]
        to: ["production"]
    vipReservation:
      byClass:
        example.org/reserved: Independent
      default: Cooperative
    maxMappingsPerResource: 256
    actionRetention: 168h
```

同命名空间引用无需跨命名空间规则。跨命名空间引用须由同一条规则同时允许来源和目标，任一侧可显式写 `["*"]`。默认地址选择仅在映射组未显式选址时使用。类名匹配优先于默认规则，缺少两者时不得自动进入独立模式。策略失效时见[快照恢复](lifecycle.md#策略-configmap-更新与恢复)。操作保留期默认 7 天。

## 应用如何申请公网入口

**首版唯一的申请入口是 `NATMapping` 自定义资源。** 应用直接创建和维护该资源，通过 `spec.serviceRef` 引用已有的 `LoadBalancer` Service。控制器不解析 Service 上的 NAT 注解，也不根据 Service 自动生成申请。仅当目标仍为 `LoadBalancer` 且未设置 `deletionTimestamp` 时才允许新建和续租。即使 UID 和 VIP 未变，类名变化也须按[目标身份变化](lifecycle.md#service-类型与类名变化)处理。

**支持跨命名空间引用，创建后禁止修改 `spec.serviceRef`。** `spec.serviceRef.namespace` 指定目标 Service 的命名空间，省略时使用 `NATMapping` 所在的命名空间。更换 Service 名称或命名空间时，必须新建 `NATMapping`。如果新旧申请争用同一公网入口，新申请须等旧入口释放后才能建立。

**多个 `NATMapping` 可以引用同一个 Service。** 每个资源独立声明映射、记录结果和管理租约。仍须检查[公网入口和 PCP 内部端点](pcp.md#映射身份与冲突)是否冲突。修改或删除其中一个资源时，只处理该资源拥有的映射。被引用的 Service 发生变化时，控制器重新核对所有引用它的资源。

多个 Service 可以共享内网 VIP。按 [VIP、协议、Service 端口](vip-reservation.md#保留单位)检查独占归属和保留确认。相同端点跨网关共享同一 Service 的保护，不同端点分别确认。

**每个 `NATMapping` 只引用一个 `NATGateway`，创建后禁止修改 `spec.gateway`。** 所有映射组共用该网关，组内不能覆盖。若同一 Service 需要通过多个网关发布，应用按网关分别创建 `NATMapping`。

迁移到其他网关时，用户创建引用目标网关的新 `NATMapping`，自行决定何时删除旧资源。两份申请独立调谐，新申请成功或失败都不会触发旧入口的撤销。删除旧资源时仍按 Finalizer 流程清理。

每个 `NATMapping` 可在 `spec.mappings` 中声明一个或多个映射组。各组共用 `spec.serviceRef` 引用的 Service，分别声明公网端口和 Service 端口的对应关系，可按地址族或具体 IP 选择目标 VIP。组内每对端口都应用到该组选中的每个 VIP。

**`spec.mappings` 支持动态增删映射组和修改全部组内字段。** 控制器展开地址、端口和协议后，按实际映射差异处理新增、移除和变更项。仍获授权且未变化的映射保留原身份和租约，按原计划续租。仅调整映射组顺序，或将端口范围改写为等价列表，不应触发网关规则重建。

**首版支持 IPv4/IPv6 双栈。** 默认地址选择策略由平台管理员通过 ConfigMap 配置，IPv6 入口模式由 `NATGateway` 配置。下面展示集群级网关、已有的 Service 和对应的映射申请。示例使用一个网关和明确指定的 TCP 端口，CRD 版本和字段为候选方案，不能直接用于部署。

```yaml
apiVersion: external-nat.io/v1alpha1
kind: NATGateway
metadata:
  name: edge
spec:
  protocol: PCP
  address: 192.0.2.1
  port: 5351
  pcp:
    leaseDuration: 3600
  policies:
    - allowedNamespaces: ["network-system"]
      allowedVIPCIDRs: ["192.0.2.0/24"]
      allowedProtocols: [TCP]
      allowedExternalPorts: ["443", "8443"]
      allowedServicePorts: ["443"]
    - allowedNamespaces: ["dev"]
      allowedVIPCIDRs: ["192.0.2.0/24"]
      allowedProtocols: [TCP]
      allowedExternalPorts: ["8000-8099"]
      allowedServicePorts: ["80", "443"]
---
apiVersion: v1
kind: Service
metadata:
  name: web
  namespace: production
spec:
  type: LoadBalancer
  selector:
    app: web
  ports:
    - name: https
      protocol: TCP
      port: 443
      targetPort: 8443
    - name: metrics
      protocol: TCP
      port: 9090
---
apiVersion: external-nat.io/v1alpha1
kind: NATMapping
metadata:
  name: web-public
  namespace: network-system
spec:
  serviceRef:
    namespace: production
    name: web
  gateway: edge
  mappings:
    - ips: ["192.0.2.10"]
      externalPorts: "8443"
      servicePorts: "443"
    - ips: ["192.0.2.11"]
      servicePorts: "443"
```

- `NATMapping.spec.gateway` 按名称引用集群级 `NATGateway`。示例中的 `192.0.2.1:5351` 是控制器访问 PCP 服务的地址。应用不能在映射申请中指定设备管理地址、凭据或任意转发目标。
- 假设示例中的两个 VIP 都已发布且符合策略，公网 TCP 8443 转发至 `192.0.2.10:443`，公网 TCP 443 转发至 `192.0.2.11:443`。两组都引用名为 `https` 的 Service 端口，目标端口和协议取自该项的 `port` 和 `protocol`。`metrics` 保持仅内网可用。

## 端口一一对应

只有被引用的 Service 在 `spec.ports` 中恰好有一项时，映射组才能省略 `servicePorts`。控制器取该项的 `port` 和 `protocol`。若 Service 后续新增端口，控制器重新校验并报告缺少明确的端口选择，不能自行选取第一项。已有入口按[选择出现歧义](lifecycle.md#选择出现歧义)处理。

**省略 `externalPorts` 时，公网端口逐项沿用解析后的 Service 端口号。** 单端口 Service 可以同时省略 `servicePorts` 和 `externalPorts`。默认得到的公网端口仍须通过网关授权和冲突检查。若被占用，报告冲突，不改用其他端口。

候选字段 `externalPorts` 和 `servicePorts` 支持单个端口、含首尾的连续范围和逗号分隔的列表。两侧按书写顺序分别展开，再按位置一一配对。申请和网关授权中的数字端口均为 1–65535 的十进制整数，范围起点不得大于终点。拒绝零值、负数、越界、空项和非法范围，不裁剪或回绕。仅授权列表允许单独的 `["*"]`，业务申请不得使用通配端口。显式非法字段在写入时拒绝，省略时才适用默认规则。`servicePorts`、`externalPorts` 和 `protocols` 显式为 null 时均拒绝写入，不得回落到默认值。

| 公网端口 | Service 端口 | 展开结果 |
| --- | --- | --- |
| 省略 | 省略，Service 仅声明 TCP 443 | `443 → 443` |
| 省略 | `80,8000-8001` | `80 → 80`、`8000 → 8000`、`8001 → 8001` |
| `8443` | 省略，Service 仅声明 TCP 443 | `8443 → 443` |
| `8000-8002` | `9000-9002` | `8000 → 9000`、`8001 → 9001`、`8002 → 9002` |
| `8443,8080` | `443,80` | `8443 → 443`、`8080 → 80` |

两侧可以混用范围和列表。展开后数量不等时，整组报错，不截断或补齐。配对后逐项核对 Service 实际声明的端口、协议和网关权限。某个端口缺失或未获授权时，只对该项报错，其他端口保持原来的对应关系。

## 协议选择

**省略 `protocols` 时，每对端口默认映射 Service 在该端口号上实际声明的所有匹配协议。** 先按位置配对端口号，再按各自的协议展开。同一端口号的 TCP 和 UDP 共用一个配对位置，分别检查授权、建立映射和报告结果。

首版只映射 TCP 和 UDP。显式 `protocols` 必须为非空列表，包含其他值时拒绝该声明。未指定协议而 Service 含 SCTP 等不支持的协议时，逐项报告不支持，不向网关发送该项请求。显式选择的受支持协议未在对应端口声明时报告缺失。其他可行项继续处理。授权中的 `*` 不扩大协议能力。

映射组可用 `protocols` 显式筛选协议。假设 DNS Service 同时声明 `53/TCP` 和 `53/UDP`，以下配置只申请 UDP。删除 `protocols` 一行则同时申请 TCP 和 UDP。此 Service 的 `spec.ports` 有两项，仍需填写 `servicePorts`。

```yaml
mappings:
  - servicePorts: "53"
    protocols: [UDP]
```

## 目标选择与可行性检查

**每组的 `families` 和 `ips` 互斥。** 两者同时出现或显式传空列表、空值时拒绝本次写入。只有两者都省略时才使用 ConfigMap 的 `defaultFamilies`。`families` 和 `defaultFamilies` 仅接受由 IPv4、IPv6 组成的非空列表，`ips` 仅接受具体 IP。用多个组组合固定 IPv4 和跟随 Service 变化的 IPv6，同一组内仍按端口和地址展开。

```yaml
mappings:
  - ips: ["192.0.2.10"]
    servicePorts: "443"
  - families: [IPv6]
    servicePorts: "443"
```

先校验[跨命名空间引用权限](#授权规则)。通过后只从当前 Service 的 `status.loadBalancer.ingress[].ip` 获取候选 VIP，忽略仅有 `hostname` 的项，不解析 DNS。若只有主机名或尚未分配 IP，逐项报告缺少可用 VIP 并等待状态更新。已发布的 IP 消失时仍按旧目标清理。对已声明的组按下表选址。

| 映射组的选择条件 | 如何筛选实际发布的 VIP |
| --- | --- |
| 未指定地址条件 | 使用 ConfigMap 中的默认选择策略 |
| `families: [IPv6]` | 只选择 IPv6 地址，允许跟随该地址族的 VIP 变化 |
| `ips: ["192.0.2.10"]` | 仅匹配该地址。即使同网段存在其他 VIP，也不自动替换 |

显式选择仍须满足平台授权。控制器结合网关允许的目标网段、地址族支持、Service 端口和协议、允许的公网端口及已知入口冲突，检查每个请求是否可行。显式列出的多个 IP 逐个匹配，不要求同族唯一。仅按地址族或默认策略选择时，若同一地址族仍有多个合规候选且无法唯一确定目标，报告歧义，提示通过 `ips` 选择。已有入口按[选择出现歧义](lifecycle.md#选择出现歧义)处理，不能因已有映射占用端口就认定原 VIP 为唯一候选。

**声明通过写入校验后，映射组允许部分成功。** 控制器逐条处理各地址族、目标 VIP 和端口的组合。某一项没有可行目标时，明确报错，不创建该项映射，也不回退到其他地址族或地址。其他仍符合策略的映射照常建立和续租。

### 负载均衡端口状态

选定目标后，按 VIP、`spec.ports[].port` 和协议匹配 Service 的 [`status.loadBalancer.ingress[].ports[]`](https://kubernetes.io/docs/reference/kubernetes-api/core/service-v1/#portstatus)。对应项的 `error` 非空时报告端口错误，暂停该项新建、重建和续租，取消尚未发送的续租重试。不得把错误当作 VIP 消失、改选另一地址或影响其他端口。

- 仅因该错误不主动撤销。已有入口继续发布至[发布期限](lifecycle.md#发布结果与-dns-协作)，迟到的成功不能在暂停期间延长发布。删除、明确撤权、目标消失等失效条件仍立即生效。
- 收到最新完整 Service 状态，错误已清除或不再提供该可选端口信息时，按原有声明和 VIP 规则自动核对。原租约有效且其他条件满足时恢复续租，已到期的项重新确认并持久化后才能发布。无法读取 Service 不构成错误已清除的证据。
- 从未提供端口状态时不要求额外确认。Pod 或 EndpointSlice 就绪情况不触发本规则。

### 重复声明

**同一 `NATMapping` 内拒绝重复项。** 在同一网关和 Service UID 下，展开后公网入口、协议、目标 VIP、Service 端口和入口模式均相同的项属于重复。自动选址尚未确认时按[入口预留规则](pcp.md#映射身份与冲突)比较。同组内和跨组都适用，重复项仍计入容量。

- 未建立时，所有重复项分别报错，不创建也不合并。纠正后只剩一份合法声明时自动申请。
- 已建立后新增重复项，保留原先仍合法的映射、发布资格和续租计划，新增项报错。用已持久化的映射身份和原声明核对，不以组下标决定归属。完全相同的副本无法区分时，展示一份原有结果，并报告多出的重复数量和涉及的组，不能因排序切换归属。
- 仍有一份合法声明时不得因删去副本而重建。全部移除时正常撤销。若旧映射已失效且重复未解除，不得按原有映射重建。其他独立项照常处理。

不同 `NATMapping` 即使内容完全相同也按[冲突规则](lifecycle.md#公网入口冲突)处理。同一资源内同一公网入口指向不同目标也属于冲突。

临时故障按项重试。目标 Service、引用的 `NATGateway` 或策略 ConfigMap 变化时，即使 `NATMapping.spec` 未变也要重新核对受影响的映射。指定地址消失时，撤销对应旧映射。

## 展开数量与存储容量

**每个 `NATMapping` 默认最多展开 256 条。** 管理员通过策略 ConfigMap 的 `maxMappingsPerResource` 调高或调低，值须为正整数。省略时使用默认值。限额适用于一个资源内的所有组之和。

1. 按位置配对端口后，对每一对累加选中的 VIP 数与该端口匹配协议数的乘积。显式请求但缺少地址、端口或协议的失败项及重复项也占用结果位置。双栈各一个 VIP、两个协议、64 对端口合计 256 条。用有上限的计数先检查范围和乘积，禁止为超大组合先构建完整列表。
2. 同时检查含状态的完整申请、Secret 及独立恢复记录的实际容量。计入旧条目、未决操作、保护和清理结果所需空间。调高条数不能突破字节限制。禁止截断恢复依据。不能可靠记录时停止受影响操作并报告原因，详见[容量与重传](implementation-notes.md#容量与重传)。
3. 已知超限时拒绝新建或扩大规模的变更并提示拆分资源。运行中因 Service 变化或管理员降低上限而超限时，报告限额与超限原因，停止新增，不按展开顺序截取前若干项。仍符合条件的原有项可继续续租，允许缩减规模，移除、撤权和清理照常处理。恢复到限额内后自动重新计算。单条业务失败仍按部分成功规则处理。

超限时优先保留全部存量、未决和清理记录。仅对无法安全展开或写入的新增部分使用资源级摘要，不按列表顺序挑选部分申请。摘要标明超限原因、限制、已列出数量、未展开数量及其是否仅为下界。例如 256 条原映射因新增协议变为 512 条，保留原 256 条，另报 256 条未展开。计数提前停止时只给可证明的下界，不能伪造精确总数。详见 [CLI 展示](operations.md#管理员操作入口)。

## 授权规则

平台管理员通过 ConfigMap 配置哪些来源命名空间（`NATMapping` 所在地）可以引用哪些目标命名空间（Service 所在地）。来源和目标均可指定范围或允许任意命名空间。例如，可以允许 `network-system` 引用任意命名空间的 Service，也可以允许任意来源引用任意目标。跨命名空间引用未获授权时，控制器报告错误，不建立映射。

**先判定引用权限，再查目标。** 对无权引用的跨命名空间申请，不按申请查询或展开目标。目标存在、不存在和端口不匹配均返回相同拒绝结果。面向申请人的状态、事件和 CLI 不得披露发现的 Service UID、实际端口、VIP、保留详情、入口数量或目标错误。该约束优先于逐项展示和策略同步报告。

撤权后立即取消发布和续租，删除可见的目标详情。既往已交付的信息无法追溯撤回。原配置暂不可用按[快照规则](lifecycle.md#策略-configmap-更新与恢复)处理。

| 信息 | 撤权后的存放与可见性 |
| --- | --- |
| 申请方结果 | 仅保留申请输入和统一拒绝原因。普通查询和事件不额外展开 |
| 恢复必需的最小标记 | `NATMapping.status` 可保留绑定本申请 UID 的启动标记及绑定本次删除的完成标记。不得包含目标、条数、内部记录 UID 或交接明细。清除业务结果不能清除这些标记 |
| 清理依据 | 原目标、内部记录身份、事件和交接明细仅留在控制器命名空间的[受限记录](lifecycle.md#独立恢复记录)中，按权限核实。按[删除流程](lifecycle.md#natmapping-删除与-finalizer)回收 |

**每个 `NATGateway` 通过 `spec.policies` 配置多条独立的授权规则。** 每条规则的 `allowedNamespaces` 只检查 `NATMapping.metadata.namespace`。示例中，只要 ConfigMap 授权 `network-system` 引用 `production` 中的 Service，网关的允许列表就无需再列出 `production`。

**网关使用权限默认拒绝。** 每条映射独立判断，完整匹配至少一条规则才获授权。单条规则内，申请方命名空间（`allowedNamespaces`）、目标 VIP 网段（`allowedVIPCIDRs`）、传输协议（`allowedProtocols`）、公网端口（`allowedExternalPorts`）和 Service 端口（`allowedServicePorts`）必须同时匹配。禁止从不同规则拼接权限。

控制器先解析映射引用的 Service 端口，再用实际的 `spec.ports[].port` 校验 `allowedServicePorts`。`targetPort` 和 `nodePort` 不参与该项校验。示例中，`dev` 可以将公网 TCP 8080 映射到 Service 的 TCP 80 或 443，但不能映射到 9090，也不能借用第一条规则申请公网 TCP 443。

未配置 `spec.policies` 或规则列表为空时，拒绝全部申请。单条规则缺少任一权限字段或任一允许列表为空时，该规则不授予权限，其他规则仍独立判断。没有完整匹配的规则时，报告拒绝原因。ConfigMap 不提供网关使用权限的默认值或覆盖规则。

五项均支持用 `["*"]` 显式允许该项的任意值。`allowedExternalPorts: ["*"]` 仅放开公网端口限制，`allowedServicePorts: ["*"]` 仅允许选择该 Service 已声明的任意端口。其余条件仍须匹配，跨命名空间引用授权和网关能力检查仍然生效。即使授权范围为任意，仍须检查[PCP 保留端口](pcp.md#映射身份与冲突)和网关实际可隔离的管理范围。

边界设备必须能够路由到 VIP，并具备与映射匹配的流量放行能力。若依赖网关自动放行，应在接入验证中确认其范围。禁止为方便转发而开放无关端口。

**首版由网关防火墙独立管理公网客户端的来源 IP 限制。** `NATMapping` 和 `NATGateway` 均不提供公网客户端来源网段配置。控制器管理 DNAT 和 IPv6 端口放行时，不得覆盖或绕过管理员配置的来源限制。对 PCP 请求方的访问控制仍须单独验证。

## 网关接入方案

**集群内每个实际网关只允许注册一个 `NATGateway`。** 实际网关按所控制的映射表划分。不同业务共用该资源，通过多组授权规则隔离。每个网关的 `spec` 声明接入协议、地址和端口。控制器在 `status` 中报告网关可用性、已验证的协议能力和最近错误。全局默认策略和跨命名空间引用授权仍由 ConfigMap 管理。

创建或变更网关时，按规范化后的 `spec.protocol`、`spec.address` 和实际使用的 `spec.port` 校验接入点唯一性。不同名称、源 IP 或授权策略不能区分同一接入点。若多个地址或端口共用一张映射表，管理员须选定其中一个注册。首版不自动发现这类别名。

新注册、同名重建或受保护接入配置变化后，由管理员按[首版接入要求](pcp.md#接入协议与验证)核实当前网关，并通过 [ConfirmCapabilities](operations.md#确认网关能力) 确认。结果绑定网关 UID、实际接入配置及受管范围。未确认的范围禁止新建和重建。改回原接入配置也须重新确认。

受管范围以网关实际管理的地址族、入口模式、目标网段、协议和内外端口等组合为准。扩大范围或新增模式只阻塞未覆盖部分。收紧授权立即生效，不能借能力确认绕过逐项授权。仅调整命名空间、租期或规则顺序且设备接入条件未变时无需复验。

固件、出口或网络隔离在声明之外发生变化时，由管理员负责维护隔离、复验和重新确认。控制器不持续发现这些变化，也不要求管理员提交逐设备行为参数。

引用的网关不存在或应用无权使用时，控制器在 `NATMapping.status` 中报告原因，不新建映射，也不自动切换到其他网关。

## NATGateway 删除与变更保护

**只要任一命名空间仍有 `NATMapping` 引用该网关，就拒绝本次删除请求。** 网关保持原有状态，已有映射继续按原策略处理，原有暂停和退避限制仍然生效。删除请求不得触发映射撤销或级联删除。管理员必须先删除或迁移相关申请，再重新提交网关删除请求。

删除检查涵盖尚未建立入口和正在等待 Finalizer 清理的申请。迁移期间，新申请的建立不会解除旧申请对原网关的引用。旧网关仍有待确认的映射或清理请求，或无法确认引用和清理状态时，拒绝删除并报告原因。

管理员可在清空引用前[冻结新增引用](operations.md#冻结和解除冻结)。冻结期间拒绝新建引用该网关的 `NATMapping`，包括未获授权的申请和删除后同名重建。原有申请的修改、调谐和删除仍遵守原规则，冻结不触发撤销。已有未授权、等待中或正在删除的引用仍阻止改接、删除和退役。

**网关仍被引用、仍有待清理入口或处于异常暂停状态时，禁止原地改变以下接入配置。** 保护 `spec.protocol`、`spec.address`、`spec.port`、`spec.pcp.sourceIP` 和 `spec.externalIPs` 的 IPv4、IPv6 字段。新增、修改或清空显式地址均属于变更。已有映射继续使用原配置。自动发现的公网地址变化按下节处理。迁往另一实际网关时可先注册目标网关再迁移申请。同一实际网关换接入点时，先解除异常暂停、移除或迁走引用并完成清理，再修改原资源，不能并行注册第二份。

**异常暂停期间，即使没有引用也禁止直接删除或修改受保护的接入配置。** 正常使用须先恢复，永久退役须显式提交 [Retire](operations.md#退役暂停中的网关)。临时核实尚无结论时也不得通过删除或改接绕过核实。将同一资源换接其他实际网关不能转移未解除的事件。

[网关级退避](pcp.md#网关级错误退避)任一截止时间未到或无法确认时，也拒绝删除网关或修改受保护的接入配置。退避不妨碍满足条件的暂停网关先进入 `Retired`，须等退避结束才能删除。

处于 `Retired` 的网关拒绝新引用、新建、重建、续租、恢复、能力确认、冻结、解冻和改接，仅在引用与未决事项均已清空、退役结果已写回且退避已结束后允许删除。退役不自动删除声明。已解除暂停的正常网关按引用、退避和清理条件允许删除或变更。上述限制在 [API 准入阶段](operations.md#网关准入校验)执行，无法核清时拒绝。网关状态写回和必要清理不受阻。单独修改 `spec.pcp.leaseDuration` 仍按[续租规则](pcp.md#pcp-租期)生效。

授权规则（`spec.policies`）和 IPv6 模式规则（`spec.ipv6.rules`）允许动态修改。新策略通过校验后，控制器重新核对受影响的映射，撤销失去授权的入口，按新规则处理符合条件的申请。IPv6 模式变更或失配按[旧模式清理顺序](lifecycle.md#ipv6-模式变更)处理。未受影响的入口继续续租。

## DNAT 公网地址

**默认从网关自动获取公网地址，管理员可以按地址族显式指定。** 创建、续租或恢复 DNAT 映射时，控制器核对网关实际返回的地址和端口。未指定地址的地址族采用该条映射经核对的实际地址。自动获取的地址变更时，更新对应的 `NATMapping.status`。IPv6 防火墙放行仍直接使用目标 VIP。

**管理员在 `NATGateway.spec.externalAddressPolicy` 配置 DNAT 外部地址范围。** 自动发现、显式指定、续租、主动更新和故障恢复均使用同一规则，`NATMapping` 无权覆盖。

| 策略 | 允许的 DNAT 外部地址 |
| --- | --- |
| `GlobalUnicast`（默认） | 仅符合公网可路由条件的同族单播地址 |
| `AllowPrivate` | 在默认范围外，额外允许 IPv4 私网、`100.64.0.0/10` 共享地址和 IPv6 ULA，适用于显式批准的多级 NAT 或实验网络 |

参照 IANA 的 [IPv4](https://www.iana.org/assignments/iana-ipv4-special-registry/iana-ipv4-special-registry.xhtml) 和 [IPv6](https://www.iana.org/assignments/iana-ipv6-special-registry/iana-ipv6-special-registry.xhtml) 特殊用途地址登记表按最具体前缀判断。两种策略都拒绝非法、未指定、环回、链路本地、组播、广播、文档示例和其他未放宽的不可公网路由地址。未知策略拒绝写入。示例中的文档地址仅作占位。

```yaml
spec:
  externalAddressPolicy: AllowPrivate
```

DNAT 返回地址必须与所选地址族一致，并符合已验证的转换模式。返回原 VIP 和原端口、只执行防火墙放行或无法确认预期转换时，不得按 DNAT 发布。即使返回不同地址，也须结合网关能力验证判断。放宽地址范围不影响 Firewall 对公网可路由 VIP 的要求。地址策略允许动态调整，收紧后不再合规的入口立即停止发布和续租并按归属清理，放宽后重新核对。状态须标出地址类别和可发布性，获准的非公网入口不代表公网可达。

以下 `NATGateway` 配置片段指定 IPv4 公网地址，IPv6 DNAT 仍自动获取。管理员也可通过 `spec.externalIPs.ipv6` 指定 IPv6 公网地址。

```yaml
spec:
  externalIPs:
    ipv4: "203.0.113.10"
```

显式指定时，实际地址必须与指定值一致。地址、地址族、模式、地址策略或公网端口不符时，逐项报错，不将该入口标记为已发布或提供给 DNS。若网关已建立非预期映射，控制器应撤销能够确认归属的自有映射，清理结果未知时保留待清理状态。无法确认归属时报告冲突，不删除归属不明的规则。固定端口不符时触发[网关暂停](pcp.md#固定端口不符时暂停新建映射)。

## IPv6 公网入口

**按目标 VIP 网段选择 IPv6 入口模式。** 平台管理员在 `NATGateway.spec.ipv6.rules` 中配置网段与模式的对应关系。控制器对每个选定的 IPv6 VIP 分别匹配规则。以下为网关配置片段，地址仅用于文档示例。

```yaml
spec:
  ipv6:
    rules:
      - cidrs: ["2001:db8:10::/48"]
        mode: Firewall
      - cidrs: ["fd12:3456:789a::/48"]
        mode: DNAT
```

**同一 `NATGateway` 的 IPv6 模式规则禁止网段重叠。** 配置校验覆盖 `spec.ipv6.rules` 内的全部 CIDR，包括同一规则中的多个网段。网段重复或互相包含时，即使模式相同，也要拒绝该配置并指出冲突的两个网段。相邻且不相交的网段可以并存。`::/0` 只能单独使用。

模式规则只决定如何处理流量。每条映射仍须完整匹配一条 `spec.policies` 授权规则。若没有任何模式规则匹配目标 IPv6 VIP，控制器在 `NATMapping.status` 中报告该 VIP 和未匹配原因，不使用默认模式，不建立该入口。其他可行项继续处理。

| 模式 | 公网客户端访问的地址与端口 | 网关行为 |
| --- | --- | --- |
| 防火墙放行 | 公网可路由的 IPv6 VIP 和 Service 端口 | 仅放行获授权的流量，保持目标地址和端口不变 |
| IPv6 DNAT | 网关公网 IPv6 地址和获准的公网端口 | 转发至选定的 IPv6 VIP 和 Service 端口，允许内外端口不同 |

放行模式下，若申请的公网端口与 Service 端口不同，控制器应明确拒绝该项。网关不支持配置的模式时，报告该项失败，不自动切换模式。其他可行项仍独立处理。`NATMapping.status` 按实际采用的模式记录已确认的公网入口。放行模式还须核实网关返回的地址为目标 VIP、端口为 Service 端口。返回其他地址时停止发布，按归属核清非预期规则，不得改作 DNAT。固定端口不符按[网关暂停规则](pcp.md#固定端口不符时暂停新建映射)处理。

## 管理员操作资源

**`NATGatewayAction` 是集群级自定义资源。** 操作资源本身没有命名空间，按名称引用集群级 `NATGateway`。管理员可通过 RBAC 单独授予操作资源的创建和读取权限，无需授予修改网关配置的权限。七种操作共用该资源的创建权限。

操作创建后 `spec` 不可修改，`status` 仅由控制器维护。控制器核对目标网关 UID 与当前操作的确认范围或异常归属，操作不能随同名网关重建而转移。未进入持久化终态的操作禁止普通删除。由[准入校验](operations.md#网关准入校验)保护，执行和重试遵循[操作结果与等待](operations.md#操作结果与等待)。`ConfirmCapabilities`、`Freeze`、`Unfreeze` 使用 `spec.confirmationID`，恢复、退役和隔离确认使用 `spec.incidentID`，清理确认使用 `spec.mappingRef` 及 `spec.entries` 中的逐项异常 ID。创建时拒绝缺项或混用。

| `spec.action` | 用途 | 控制器核对范围 |
| --- | --- | --- |
| `ConfirmCapabilities` | 首次确认、确认新增范围或维护后复验 | 网关 UID、接入配置、本次范围及确认 ID |
| `Freeze` | 冻结新增引用 | 网关 UID、当前未冻结状态及确认 ID |
| `Unfreeze` | 解除新增引用冻结 | 网关 UID、当前冻结状态及确认 ID |
| `Resume` | 恢复网关的新建申请 | 目标网关、当前暂停事件和恢复条件 |
| `Retire` | 永久退役已暂停的网关 | 网关 UID、当前暂停事件、所有引用、未决操作和清理结果 |
| `ConfirmIsolation` | 确认管理员已隔离旧主 | 网关 UID、隔离事件、旧主身份和任期、受影响的操作集合 |
| `ConfirmMappingCleanup` | 提交旧映射已在网关侧清理的人工确认 | 目标网关、原 `NATMapping` 的命名空间、名称和 UID、当前待处理异常及对应的旧入口 |

`ConfirmMappingCleanup` 按[旧映射清理确认流程](lifecycle.md#pcp-状态持久化)处理，不解除网关暂停。`Resume` 也不能代替旧映射清理确认。[隔离确认](operations.md#确认旧主隔离)只处理旧主发包风险，不确认规则清理，也不解除网关暂停。退役与恢复只能对同一暂停事件成功执行其中一种。

**一次 `ConfirmMappingCleanup` 可确认同一 `NATMapping` 下一个或多个明确指定的旧入口。** CLI 和控制器均须核对目标范围。拒绝空列表、通配符和跨 `NATMapping` 的请求。仅处理管理员逐项列出的入口，未选中或提交后新增的待处理入口保持原状。

所有操作在创建时限制标识长度，并按完整对象检查写入容量。首版候选上限为每批 256 项、入口 ID、异常 ID 和确认 ID 各 128 字节，独立于映射展开限额。历史入口也可拆批确认。控制器生成的 ID 须满足相同限制。计入元数据、全部请求项、每项结果、有限长度的错误原因和最终状态所需空间。即使请求本身能写入，预计无法写回完整结果也须在执行前拒绝创建并提示拆批。CLI 预检，API 对直接提交同样校验。不得执行一部分后再因容量不足丢弃结果。未完成期间，增大对象的元数据更新也须为剩余结果和终态预留空间，空间不足时拒绝该次更新，不能阻止控制器写回状态。

引用仍获授权时，控制器在 `NATMapping.status` 的待人工核实项中提供旧入口详情、稳定的 `entryID` 和本次 `incidentID`。同一次异常重试或接管后标识不变，新异常不能复用旧异常 ID。入口 ID 绑定原映射身份，不能使用列表下标或 PCP Nonce。操作的 `spec.mappingRef` 绑定原申请，`spec.entries` 逐项携带两个 ID，结果按同一对 ID 关联。引用已被拒绝时改由获准的管理员从受限恢复记录取得旧入口及对应 ID。见[清理确认示例](operations.md#确认旧映射已清理)。

**请求范围合法后，逐项核对入口和对应的异常。** 有旧主写入风险的项必须先完成[隔离核实](operations.md#旧主隔离与未决操作)并使用隔离后生成的异常 ID。最终采纳前须核清已知的在途写入风险，包括迟到的撤销。仍有风险时该项拒绝并说明原因，不得计为成功。有效项正常确认，过期或不匹配的项分别报错，不回滚其他项。控制器将每项结果和失败原因写入 `NATGatewayAction.status`。全部确认时返回成功，全部被拒绝时返回失败，两者并存时返回部分成功。确认成功仅表示采纳该项人工核实结果，后续释放前仍须复核有无新风险及其他清理条件。
