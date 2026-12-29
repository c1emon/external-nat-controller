# 资源与策略契约

[需求总览](requirements.md) · [验收场景](acceptance.md)

协作模式的部署身份、初始化和开关见[接入步骤](operations.md#claim-访问与初始化)。升级前按[切换说明](claim-design.md#切换与待协调)清理旧协议责任。

三种 NAT 自有资源共用 `apiVersion: external-nat.clemon.icu/v1alpha1`。CRD 自身使用 `apiextensions.k8s.io/v1`，名称为下表中 NAT 自有资源的复数加 `.external-nat.clemon.icu`。Kubernetes API 与网关插件的 [Gateway API v1](gateway-api.md) 独立版本化。以下是首版对外契约，当前 [CRD](../charts/external-nat-controller/crds) 仅供本地开发验证。

| 资源 | 资源复数 | 作用域 | 声明与结果 |
| --- | --- | --- | --- |
| `NATMapping` | `natmappings` | 应用命名空间 | 应用声明 Service、网关和映射组。控制器写入[申请结果](#映射结果与汇总) |
| `NATGateway` | `natgateways` | 集群 | 管理员指定接入点、地址组和授权。控制器报告[网关状态](#网关状态)、能力、接入确认、冻结及异常 |
| `VIPReservationClaim` | `vipreservationclaims` | 集群 | LB 维护的外部 API `incus-lb.clemon.icu/v1alpha1`。NAT 仅管理自身显式申请，LB 写入[保留结果](vip-reservation.md#确认有效性与故障处理) |
| `NATGatewayAction` | `natgatewayactions` | 集群 | 管理员通过 CLI 提交一次操作，控制器记录[执行阶段和结果](#操作状态) |

四种资源均启用独立的 [status 子资源](https://kubernetes.io/docs/tasks/extend-kubernetes/custom-resources/custom-resource-definitions/#status-subresource)。只有 External NAT Controller 能写 `NATMapping/status`、`NATGateway/status` 和 `NATGatewayAction/status`。仅获准的负载均衡控制器能写 `VIPReservationClaim/status`。主资源写权限不包含状态写权限，普通更新或 GitOps 同步不能覆盖状态。

C1 定义完整首版 `spec`，按开发阶段补齐 `status`。Schema 接受声明不保证当前构建能执行它。调谐时对尚未实现的功能明确报告 `UnsupportedFeature`，禁止忽略限制、降级替换或执行依赖该功能的变更。独立项按[故障处理](requirements.md#故障处理)判断。

## 策略 ConfigMap

管理员在控制器命名空间维护一份策略配置。以下为候选结构，示例的跨命名空间规则允许后文的 `network-system/web-public` 引用 `production/web`。示例仅为指定的 Incus 类启用协作，未设置类名时无适用规则。仅对由管理员保证端点不提前复用的 `example.org/reserved` 使用独立模式。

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
        incus-lb.clemon.icu/ovn: Cooperative
      deployments:
        - class: incus-lb.clemon.icu/ovn
          allowedVIPCIDRs: ["192.0.2.0/24"]
          watchNamespaces: ["production"]
    maxMappingsPerResource: 256
    actionRetention: 168h
```

同命名空间引用无需跨命名空间规则。跨命名空间引用须由同一条规则同时允许来源和目标，任一侧可显式写 `["*"]`。默认地址选择仅在映射组未显式选址时使用。类名匹配优先于默认规则，缺少两者时不得自动进入独立模式。策略失效时见[快照恢复](lifecycle.md#策略-configmap-更新与恢复)。操作保留期默认 7 天。

`deployments` 按 LB 实际部署填写，匹配目标 Service 所在命名空间。协作创建前须恰好匹配一个[负责方](claim-design.md#身份与负责方)。无类名和未匹配类名即使通过默认规则选中协作，也不能据此将目标归给 Incus。

## 应用如何申请公网入口

**首版唯一的申请入口是 `NATMapping` 自定义资源。** 应用直接创建和维护该资源，通过 `spec.serviceRef` 引用已有的 `LoadBalancer` Service。控制器不解析 Service 上的 NAT 注解，也不根据 Service 自动生成申请。仅当目标仍为 `LoadBalancer` 且未设置 `deletionTimestamp` 时才允许新建和重建。即使 UID 和 VIP 未变，类名变化也须按[目标身份变化](lifecycle.md#service-类型与类名变化)处理。

**支持跨命名空间引用，创建后禁止修改 `spec.serviceRef`。** `spec.serviceRef.namespace` 指定目标 Service 的命名空间，省略时使用 `NATMapping` 所在的命名空间。更换 Service 名称或命名空间时，必须新建 `NATMapping`。如果新旧申请争用同一公网入口，新申请须等旧入口释放后才能建立。

**多个 `NATMapping` 可以引用同一个 Service。** 每个资源独立声明映射、记录结果和承担清理责任。仍须检查[公网入口和内部端点](lifecycle.md#公网入口冲突)是否冲突。修改或删除其中一个资源时，只处理该资源拥有的映射。被引用的 Service 发生变化时，控制器重新核对所有引用它的资源。

多个 Service 可以共享内网 VIP。按 [VIP、协议、Service 端口](vip-reservation.md#保留单位)检查独占归属和保留确认。相同端点跨网关共享同一 Service 的保护，不同端点分别确认。

**每个 `NATMapping` 只引用一个 `NATGateway`，创建后禁止修改 `spec.gateway`。** 所有映射组共用该网关，组内不能覆盖。若同一 Service 需要通过多个网关发布，应用按网关分别创建 `NATMapping`。

迁移到其他网关时，用户创建引用目标网关的新 `NATMapping`，自行决定何时删除旧资源。两份申请独立调谐，新申请成功或失败都不会触发旧入口的撤销。删除旧资源时仍按 Finalizer 流程清理。

每个 `NATMapping` 可在 `spec.mappings` 中声明一个或多个映射组。各组共用 `spec.serviceRef` 引用的 Service，分别声明公网端口和 Service 端口的对应关系，可按地址族或具体 IP 选择目标 VIP。组内每对端口都应用到该组选中的每个 VIP。DNAT 的公网侧使用[命名地址组](external-addresses.md#选择和展开)，与内网 `ips` 选择相互独立。

**`spec.mappings` 支持动态增删映射组和修改全部组内字段。** 控制器按地址组、端口、协议和目标展开后，按逻辑映射差异处理新增、移除和变更项。仍获授权且未变化的映射保留原身份和提交记录，按周期核对。仅调整映射组顺序，或将端口范围改写为等价列表，不应触发网关规则重建。

组内可选 `name`，填写时须符合 Kubernetes DNS Label 命名规则，在本申请内唯一。该名称用于展示和定位错误，未命名时用当前组下标及请求参数定位。名称、下标都不参与去重或生成 `mappingId`，改名不重建入口。网关的[地址组身份](#有效引用与地址组保护)另行管理。

**首版支持 IPv4/IPv6 双栈。** 默认目标地址族由 ConfigMap 配置，默认公网地址组由网关指定，IPv6 入口模式由 `NATGateway` 配置。以下示例展示集群级网关、已有的 Service 和对应的映射申请。

```yaml
apiVersion: external-nat.clemon.icu/v1alpha1
kind: NATGateway
metadata:
  name: edge
spec:
  provider: OPNsense
  host: 192.0.2.1
  port: 443
  tlsServerName: gateway.example.com
  credentialsRef: edge-api
  caRef: edge-ca
  timeouts:
    read: 10s
    write: 30s
  checkInterval: 5m
  externalIPGroups:
    - name: public-v4
      family: IPv4
      mode: Static
      addresses: ["203.0.113.10"]
  interface: wan
  policies:
    - allowedNamespaces: ["network-system"]
      allowedModes: [DNAT]
      allowedExternalIPGroups: ["public-v4"]
      allowedVIPCIDRs: ["192.0.2.0/24"]
      allowedProtocols: [TCP]
      allowedExternalPorts: [443, "8443"]
      allowedServicePorts: [443]
    - allowedNamespaces: ["dev"]
      allowedModes: [DNAT]
      allowedExternalIPGroups: ["public-v4"]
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
apiVersion: external-nat.clemon.icu/v1alpha1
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
    - name: https-alt
      ips: ["192.0.2.10"]
      externalIPGroupRefs:
        ipv4: public-v4
      externalPorts: 8443
      servicePorts: 443
    - ips: ["192.0.2.11"]
      servicePorts: "443"
```

- `NATMapping.spec.gateway` 按名称引用集群级 `NATGateway`。示例的 HTTPS 管理端点为 `192.0.2.1:443`，证书和凭据须匹配。应用不能指定管理地址、凭据、厂商参数或任意转发目标。
- 示例中的公网地址为文档占位。第一组显式选择 `public-v4`，第二组使用同一默认组。假设两个 VIP 都已发布且符合策略，公网 TCP 8443 转发至 `192.0.2.10:443`，公网 TCP 443 转发至 `192.0.2.11:443`。两组都引用名为 `https` 的 Service 端口，目标端口和协议取自该项的 `port` 和 `protocol`。`metrics` 保持仅内网可用。

## 端口一一对应

只有被引用的 Service 在 `spec.ports` 中恰好有一项时，映射组才能省略 `servicePorts`。控制器取该项的 `port` 和 `protocol`。若 Service 后续新增端口，控制器重新校验并报告缺少明确的端口选择，不能自行选取第一项。已有入口按[选择出现歧义](lifecycle.md#选择出现歧义)处理。

**省略 `externalPorts` 时，公网端口逐项沿用解析后的 Service 端口号。** 单端口 Service 可以同时省略 `servicePorts` 和 `externalPorts`。默认得到的公网端口仍须通过网关授权和冲突检查。若被占用，报告冲突，不改用其他端口。

`externalPorts` 和 `servicePorts` 使用 `IntOrString`。单端口 `443` 与 `"443"` 等价，改写不改变身份。连续范围（含首尾）和逗号列表使用字符串。两侧按书写顺序展开，逐个位置配对。申请不接受 Service 端口名或通配符。

申请和授权中的数字端口均为 1–65535 的十进制整数，范围起点不得大于终点。零值、负数、小数、越界、空项和非法范围在写入时拒绝，不裁剪或回绕。`servicePorts`、`externalPorts` 和 `protocols` 显式为 null 时均拒绝写入，只有省略才适用默认规则。

| 公网端口 | Service 端口 | 展开结果 |
| --- | --- | --- |
| 省略 | 省略，Service 仅声明 TCP 443 | `443 → 443` |
| 省略 | `80,8000-8001` | `80 → 80`、`8000 → 8000`、`8001 → 8001` |
| `8443` | 省略，Service 仅声明 TCP 443 | `8443 → 443` |
| `8000-8002` | `9000-9002` | `8000 → 9000`、`8001 → 9001`、`8002 → 9002` |
| `8443,8080` | `443,80` | `8443 → 443`、`8080 → 80` |

两侧可以混用范围和列表。格式合法但展开后数量不等时，调谐仅对该组报错，不截断或补齐，其他组照常处理。配对后逐项核对 Service 实际声明的端口、协议和网关权限。某个端口缺失或未获授权时，只对该项报错，其他端口保持原来的对应关系。

数量不等的组不产生有效端口对。更新已有申请时，按整份申请重新计算，撤销不再由其他合法组声明的旧入口，保留仍有合法声明的入口。这与申请未变而 [Service 选择出现歧义](lifecycle.md#选择出现歧义)或[负载均衡端口报错](#负载均衡端口状态)的处理不同。

## 协议选择

[M4A](m4a-acceptance.md) 已覆盖端口列表和范围、多地址、双栈 Static 与 Dynamic DNAT 以及 IPv6 Direct Firewall。TCP 和 UDP 分别匹配设备公布的完整组合。缺少某协议时，该项报告 `UnsupportedProfile`，不发该项预检、创建或恢复。仅能力消失不撤销存量，也不解除清理责任。已确认 Service 删除了某个协议端口时，只撤销对应映射。

同组决策使用 `status.decisions[].family` 和 `protocol` 区分地址族和协议。控制器展开对应维度后，只有申请显式指定该维度（包括用 IP 指定地址族）或解析得到已授权候选时才填写。`status.cleanupReviews[].protocol` 同样可选，清理项通过授权后才展示。升级 CRD 后可查看这些字段，旧记录缺字段时不能据此猜测地址族或协议。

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

**声明通过写入校验后，映射组允许部分成功。** 控制器逐条处理各地址族、目标 VIP 和端口的组合。某一项没有可行目标时，明确报错，不创建该项映射，也不回退到其他地址族或地址。其他仍符合策略的映射照常建立和核对。

### 负载均衡端口状态

选定目标后，按 VIP、`spec.ports[].port` 和协议匹配 Service 的 [`status.loadBalancer.ingress[].ports[]`](https://kubernetes.io/docs/reference/kubernetes-api/core/service-v1/#portstatus)。对应项的 `error` 非空时报告端口错误，暂停该项新建、重建和不安全的变更，标明 `Eligible=Unknown`。不得把错误当作 VIP 消失、改选另一地址或影响其他端口。

- 仅因端口错误不撤销旧入口，不推进成功核对时间。删除、明确撤权、目标消失等仍立即使旧资格失效。
- 最新完整 Service 状态显示错误清除或不再提供可选端口信息时，按当前声明和 VIP 自动核对。无法读取 Service 不构成错误已清除的证据。
- 从未提供端口状态时不要求额外确认。Pod 或 EndpointSlice 就绪情况不触发本规则。

### 重复声明

**同一 `NATMapping` 内拒绝重复项。** 在同一网关和 Service UID 下，展开后公网入口、协议、目标 VIP、Service 端口和入口模式均相同的项属于重复。自动选址尚未确认时按[入口预留规则](gateway-adapter-design.md#业务入口与网关配置)比较。同组内和跨组都适用，重复项仍计入容量。

- 未建立时，所有重复项分别报错，不创建也不合并。纠正后只剩一份合法声明时自动申请。
- 已建立后新增重复项，保留原先仍合法的映射和确认记录，新增项报错。用已持久化的映射身份和原声明核对，不以组下标决定归属。完全相同的副本无法区分时，展示一份原有结果，并报告多出的重复数量和涉及的组，不能因排序切换归属。
- 仍有一份合法声明时不得因删去副本而重建。全部移除时正常撤销。若旧映射已失效且重复未解除，不得按原有映射重建。其他独立项照常处理。

不同 `NATMapping` 即使内容完全相同也按[冲突规则](lifecycle.md#公网入口冲突)处理。同一资源内同一公网入口指向不同目标也属于冲突。

临时故障按项重试。目标 Service、引用的 `NATGateway` 或策略 ConfigMap 变化时，即使 `NATMapping.spec` 未变也要重新核对受影响的映射。指定目标 VIP 消失时撤销对应旧映射。外部地址暂时消失由插件按组类型处理。

## 展开数量与存储容量

**每个 NATMapping 默认最多 256 条逻辑映射。** 管理员通过策略 ConfigMap 的正整数 `maxMappingsPerResource` 调整，所有组求和。

1. 在[授权允许的范围](#授权规则)内，按端口对、可用协议和选定的内网 VIP 展开，再按[逻辑声明](external-addresses.md#选择和展开)计数。静态每个地址分别计一项，动态每组计一项（含零地址），Firewall 每个目标端点计一项。与设备规则数量无关。4 个静态地址 × 1 个 VIP × 32 对端口 × 2 个协议 = 256 条。失败、重复和无法解析的请求也预留结果位置。准入和调谐都在展开组成员前核对权限，尚无法确定权限或确认无权时只按可见请求占位，不使用受限成员数量影响准入、配额或汇总。未解析项同样占位，获准并解析后按展开项替换，不重复计算。既有清理记录仍按真实字节数保留。CLI 另列未解析等待项。先用有上限的计数检查范围和乘积，不预建超大列表。
2. 同时检查含状态的完整申请及映射 Secret的实际容量。计入旧条目、未决操作、保护和清理结果所需空间。调高条数不能突破字节限制。禁止截断恢复依据。不能可靠记录时停止受影响操作并报告原因，详见[容量与重试](implementation-notes.md#容量与重试)。仅增加元数据的变更也不能挤占清理、交接、失效结果及删除完成标记的空间。不得阻断状态写回、释放容量和移除专用 Finalizer。
3. 已知超限拒绝新建或扩容。Service、静态成员变化或调低限额使既有申请超限，保留合法存量、暂停扩大，允许缩减和清理，不按顺序截取。动态换址和实际数量变化不改变逻辑条数。

网关插件分别限制 maxMappings 与 maxEndpoints。已接纳的空地址、暂停、停止、删除中声明占逻辑额度。实际入口按已开放、在途和未核清责任计数，撤净核清后释放，不按原生规则数计。合法存量优先，调低上限不驱逐。先仲裁后按 mappingId 字节序、同 ID 内按地址二进制升序分配可用额度。超逻辑额度不接纳，实际超限仅等待，容量释放时自动重算。

超限时优先保留全部存量、未决和清理记录。仅对无法安全展开或写入的新增部分使用资源级摘要，不按列表顺序挑选部分申请。摘要标明超限原因、限制、已列出数量、未展开数量及其是否仅为下界。例如 256 条原映射因新增协议变为 512 条，保留原 256 条，另报 256 条未展开。计数提前停止时只给可证明的下界，不能伪造精确总数。详见 [CLI 展示](operations.md#管理员操作入口)。

资源级 `CapacityExceeded` 不覆盖仍获授权的逐项事实。创建被明确拒绝，且既无已接纳版本也无在途重试时，只保留决策、拒绝原因和 `Eligible=False`，不生成映射结果。重试未决时显示 `OperationUnknown`，恢复请求超大时保留已接纳版本。已绑定的 Claim 可单独显示本轮核实的回执。

日志已标记清理或失效的条目，在 `decisions` 中仅显示获准的组索引、地址族、协议、原因和 `Eligible=False`，不列入 `mappings`。本轮新读到的 Claim 失效回执和另行授权的 `cleanupReviews` 仍按各自规则展示。无法完整展开时，按现有记录逐条复核授权，历史确认不能授予当前资格。前置撤权筛查只收窄旧结果，不能将剩余条目提升为 `Ready`。

## 映射结果与汇总

`NATMapping.status.observedGeneration` 标记已核对的声明代次。`status.mappings[]` 每项对应一个逻辑映射，记录获准展示的组、族、模式、协议、端口、目标、`mappingID`、已知的 `mappingVersion` 和原因。Kubernetes 字段 `mappingID` 对应网关协议的 `mappingId`。

- `endpoints[]` 记录已尝试的实际入口，含地址、`endpointVersion`、[四项条件与时间](gateway-adapter-design.md#逐入口分层状态)。同一逻辑映射可以有零个或多个实际入口。[同址重连](gateway-api.md#observe)时，仍匹配的原入口保留版本和成功时间。撤净后重新开放即使 IP 相同也须按新版本记录成功时间。
- `waiting[]` 记录同次 observe 中已知但尚未尝试的地址及原因。动态零地址时保留逻辑结果和等待原因，`endpoints` 为空，不生成占位版本。
- 尚无法解析成逻辑映射的请求按申请组和可见输入单列，说明缺少 Service、VIP 等原因，不虚构 ID。没有实际入口时，在逻辑项或未解析请求上记录已能判断的条件，如首次保留等待时的 `Eligible=Unknown`、已接纳且完整读回时的 `ConfigSynced=True`。不能据此报告实际开放或填入成功时间。
- 历史清理项与当前结果分开。先执行[披露限制](#授权规则)，再生成明细和汇总。

`status.summary` 与逐项结果一起写回。`state` 取 `Ready`、`Pending`、`PartialSuccess`、`Failed`、`Degraded`。`confirmed` 为已确认实际入口数，`attempted` 为当前已尝试实际入口数，`waiting` 为等待数。状态优先级、零地址计数和代次检查见[查询口径](operations.md#地址组与映射查询)。禁止用计数、错误或时间披露未授权内容，整份引用被拒时省略派生明细和计数。

资源级 `status.conditions` 提供 `Ready`。当前代次全部确认且正常时为 True，有明确失败或尚在等待的项时为 False，其余因证据不足无法判断时为 Unknown。即使确认数等于尝试数，也不能据此推断全部正常。

CRD 用 `additionalPrinterColumns` 展示网关、Service、可见计数和汇总状态，支持 `kubectl get natmapping` 和 `kubectl wait --for=condition=Ready natmapping/web-public`。原生列展示最近一次写回值，代次落后时可能过期。汇总不决定归属、清理、端点释放或[下游是否采信](gateway-adapter-design.md#下游消费边界)。

## 授权规则

平台管理员通过 ConfigMap 配置哪些来源命名空间（`NATMapping` 所在地）可以引用哪些目标命名空间（Service 所在地）。来源和目标均可指定范围或允许任意命名空间。例如，可以允许 `network-system` 引用任意命名空间的 Service，也可以允许任意来源引用任意目标。跨命名空间引用未获授权时，控制器报告错误，不建立映射。

**先判定引用权限，再查目标。** 对无权引用的跨命名空间申请，不按申请查询或展开目标。目标存在、不存在和端口不匹配均返回相同拒绝结果。面向申请人的状态、事件和 CLI 不得披露发现的 Service UID、实际端口、VIP、保留详情、入口数量或目标错误。该约束优先于逐项展示和策略同步报告。

撤权后立即取消资格并尝试写回统一拒绝结果，清除可见的目标详情和逐项状态。旧身份仅用于受限清理，不能为写回 `Eligible=False` 暴露条目数量。既往已交付的信息无法追溯撤回。原配置暂不可用按[快照规则](lifecycle.md#策略-configmap-更新与恢复)处理。

| 信息 | 撤权后的存放与可见性 |
| --- | --- |
| 申请方结果 | 仅保留申请输入和统一拒绝原因。普通查询和事件不额外展开 |
| 恢复必需的最小标记 | `NATMapping.status` 可保留绑定本申请 UID 的启动标记及绑定本次删除的完成标记。不得包含目标、条数、内部记录 UID 或交接明细。清除业务结果不能清除这些标记 |
| 清理依据 | 原目标、内部记录身份、事件和交接明细仅留在控制器命名空间的[映射 Secret](lifecycle.md#设备状态持久化)中，按权限核实。按[删除流程](lifecycle.md#natmapping-删除与-finalizer)回收 |

启动标记由 `startedUID` 和 `startBinding` 组成。前者记录申请自身 UID，后者是申请 UID 与映射 Secret UID 的联合摘要。控制器以实际读取的 Secret 核验绑定，不能凭公开摘要恢复或认领记录。

**每个 `NATGateway` 通过 `spec.policies` 配置多条独立的授权规则。** 每条规则的 `allowedNamespaces` 只检查 `NATMapping.metadata.namespace`。示例中，只要 ConfigMap 授权 `network-system` 引用 `production` 中的 Service，网关的允许列表就无需再列出 `production`。

**网关使用权限默认拒绝。** 每条映射独立判断，完整匹配至少一条规则才获授权。单条规则内，申请方命名空间（`allowedNamespaces`）、目标 VIP 网段（`allowedVIPCIDRs`）、传输协议（`allowedProtocols`）、公网端口（`allowedExternalPorts`）、Service 端口（`allowedServicePorts`）和入口模式（`allowedModes`，DNAT 或 Firewall）必须同时匹配。禁止从不同规则拼接权限。

**DNAT 还须由同一条规则的 `allowedExternalIPGroups` 授权选中的组名**，显式组与默认组一视同仁。`["*"]` 允许该网关所有已配置的组，包括后来新增的组，但不选择或合并它们。成员变化按组授权，仍须核实每个实际地址。Firewall 不要求该字段，也不能凭它获得直连权限。例：仅允许 `allowedModes: [DNAT]` 时，目标网段改为 Firewall 会撤销旧 DNAT，不能直接放行。

控制器先解析映射引用的 Service 端口，再用实际的 `spec.ports[].port` 校验 `allowedServicePorts`。`targetPort` 和 `nodePort` 不参与该项校验。示例中，`dev` 可以将公网 TCP 8080 映射到 Service 的 TCP 80 或 443，但不能映射到 9090，也不能借用第一条规则申请公网 TCP 443。

未配置 `spec.policies` 或规则列表为空时，拒绝全部申请。单条规则缺少当前模式必需的任一权限字段或对应列表为空时，该规则不授予权限，其他规则仍独立判断。没有完整匹配的规则时，报告拒绝原因。ConfigMap 不提供网关使用权限的默认值或覆盖规则。

**授权端口为集合。** `allowedExternalPorts` 和 `allowedServicePorts` 使用 `[]IntOrString`，例如 `[80, "443", "8000-8099"]`。每个元素只写一个端口或一个范围，不接受 `["80,443"]`。通配符只能单独写成 `["*"]`，禁止与其他项混用。两份集合独立匹配，不按位置配对。缺失或空列表不授予该项权限。

**网关插件独立授权。** 默认拒绝。每项须分别完整满足一条平台规则和一条本地规则，各层不跨规则拼接。插件校验逻辑接口、模式、协议、目标 CIDR、内外端口及 DNAT 外部范围。端口可为单值、范围或通配。动态无地址时按可确定的完整授权预检，实际开放前再检查具体地址。Firewall 校验直连目标和同一端口。

**网关授权按项限制披露。** Service 引用获准但某项缺少网关、模式或组权限时，该项仅返回申请者输入和拒绝原因。撤权后移除该项的实际入口、保留详情、异常 ID 等派生信息，汇总也不得泄露其地址数量和检查时间。其他获准项照常展示。旧入口核实与清理使用受限的映射 Secret。跨命名空间引用被拒时仍对整个申请统一拒绝。

本节的平台撤权触发清理。仅插件本地拒绝时按[入口仲裁](opnsense.md#3-写入与恢复)区分首次申请和存量。业务用户只能看到脱敏原因，不能读取网关本地策略、其他申请的归属或实际 PF 规则。

上述六项及 DNAT 地址组权限均支持用 `["*"]` 显式允许该项的任意值。`allowedExternalPorts: ["*"]` 仅放开公网端口限制，`allowedServicePorts: ["*"]` 仅允许选择该 Service 已声明的任意端口。其余条件仍须匹配，跨命名空间引用授权和网关能力检查仍然生效。即使授权范围为任意，仍须检查管理服务、已有转发、管理员预留和网关实际可隔离的管理范围。显式组名必须指向同一网关声明中的组，拒绝悬空授权。

边界设备必须能够路由到 VIP，并具备与映射匹配的流量放行能力。若依赖网关自动放行，应在接入验证中确认其范围。禁止为方便转发而开放无关端口。

**首版由网关防火墙独立管理公网客户端的来源 IP 限制。** `NATMapping` 和 `NATGateway` 均不提供公网客户端来源网段配置。控制器管理 DNAT 和 IPv6 端口放行时，不得覆盖或绕过管理员配置的来源限制。管理 API 的访问授权须单独验证。

## 网关接入方案

**集群内每个实际网关只允许注册一个 `NATGateway`。** 实际网关按所控制的映射表划分。不同业务共用该资源，通过多组授权规则隔离。每个网关的 `spec` 声明插件接入类型、HTTPS 管理端点和认证引用。控制器在 `status` 中报告网关可用性、已验证的管理能力和最近错误。全局默认策略和跨命名空间引用授权仍由 ConfigMap 管理。

创建或变更网关时按规范化管理主机和端口检查唯一性，切换厂商、凭据或源地址不得规避。共用一张映射表的多个端点由管理员选一注册，不自动发现别名。

- `provider` 支持 OPNsense、OpenWrt，两者均须安装原生插件。`interface` 指定默认逻辑入口，应用不能传厂商参数、原生规则、匹配方式或设备授权。
- `host` 必填，接受 IPv4、IPv6 或 DNS 主机名。`port` 默认 443。强制 HTTPS 直连，API 根路径由 provider 固定。不得提供 URL、路径、认证信息、查询参数或片段。管理地址不得充当自动发现的公网地址。
- `tlsServerName` 可选，指定独立的 TLS 验证名称和 SNI，实际连接仍使用 `host`。省略时按 `host` 验证。`credentialsRef` 和可选的 `caRef` 分别引用控制器命名空间的专用认证 Secret 和 CA ConfigMap。详见[凭据绑定与轮换](gateway-adapter-design.md#凭据绑定与轮换)。
- `sourceIP` 省略使用系统路由，指定源无法绑定则仅该网关报错，不回退。`checkInterval` 默认 5m，须为正时长。
- `timeouts.read`、`timeouts.write` 可分别覆盖[全局请求超时](gateway-adapter-design.md#连接和请求超时)，初始默认值分别为 10s、30s。仅调整超时不改变网关身份，无需重新确认接入。
- 按[兼容等级](gateway-api.md#兼容性与操作范围)和退避范围执行[周期查询](gateway-adapter-design.md#持续调谐与核对时间)。NATGateway.status 报告兼容性、授权接口、可用 IP、能力组合、两项容量、暂停、限制与故障。管理凭据只获专用读取和受管写入权限。

注册、同名重建和更换受保护接入条件后须[验证接入](operations.md#接入验证)并执行 ConfirmCapabilities，绑定网关 UID、接入配置和网络条件。改回也须复验。

插件单方管理地址类别、范围、地址发现与稳定参数及多入口能力。Controller 读取最终可用能力用于规划，不在 spec、管理员许可或映射中保存第二套允许组合。业务授权和设备接入确认各自独立。

固件、出口或网络隔离在声明之外发生变化时，由管理员负责维护隔离、复验和重新确认。控制器不持续发现这些变化，也不要求管理员提交逐设备行为参数。

网关或地址组尚未创建时允许提交申请，按项说明等待原因。无权时明确拒绝并遵守披露限制。不更换网关、不改选地址组。依赖恢复后自动核对。

## 网关状态

`NATGateway.status` 通过 `observedGeneration` 和独立的三态 `conditions` 报告基础管理能力。

| 条件 | 判断依据 |
| --- | --- |
| `Connected` | 最近一次管理 API 通信是否成功 |
| `Compatible` | 当前是否满足 `Full` 兼容要求，另列插件返回的具体兼容级别 |
| `AccessConfirmed` | 管理员是否已确认当前网关 UID 和接入条件 |
| `PermissionsValid` | 当前凭据是否具备所需的读取和受管写入权限 |
| `Paused`、`Retired` | 分别表示异常暂停和已完成退役 |
| `Ready` | 基础管理能力是否正常。接入已确认、通信正常、完全兼容、权限及必要保护已核实且无网关级禁用时为 True |

未确认接入、仅清理兼容、不兼容、权限不足、异常暂停、紧急停用或退役时 `Ready=False`。仅因失联或证据不全而无法判断时为 Unknown，保留已知限制。业务冻结、地址等待、额度已满及单项失败本身不改变 Ready。接口、地址组、能力、容量、冻结范围、退避截止时间和独立暂停事件分别记录。具体操作仍须逐项检查前提，Ready 不授予写权限，也不能一律阻断安全清理。

## 有效引用与地址组保护

**有效引用用于保护删除、改接和退役。** `Eligible` 表示逐项业务资格，[冻结](operations.md#冻结和解除冻结)按是否新增业务映射判断。已获跨命名空间引用许可后，按当前申请、依赖及未完成责任判断保护范围。

1. 针对每个请求用目前可确定的事实过滤单条授权规则。至少一条规则具备所需授权字段且与所有已知条件相容，才可能形成有效引用。等待 Service、VIP、保留、能力验证或冲突解除不解除已确定的引用。这种保护不能代替写设备前的完整授权。
2. 网关按 `NATMapping UID + NATGateway UID` 保护。更细的范围还要加上本次地址组身份或 Firewall 类型。同一范围的多个端口共享引用，最后一项退出才解除。IPv6 首次等待 VIP、无法选定模式时只保护已确定的网关，不能预占可能使用的各组或 Firewall。组缺失时不建立该组的引用。依赖补齐后重新判断。
3. 明确无权且无风险的申请不阻止删除。等待解冻的申请也按当前有效引用判断保护。已撤权或解除的引用不再享有原资格，但旧入口、待交接责任、未决操作及迟到写入风险在核清前仍阻止相关删除与改接。暂时无法核实原授权时保留已有保护。无法判定是否仍有责任时拒绝相关破坏性变更。
4. Controller 自动为每个地址组分配 `groupID`，在 `NATGateway.status.externalIPGroups[]` 按名称记录。管理员无需填写。名称仅用于查找，内部记录绑定网关 UID 和组实例身份。成员、顺序和默认标志调整不重置身份。组移除后，准入在 Controller 确认旧组退出前拒绝同名重建，避免离线期间错过删除。重建后分配新 ID，重新核对授权、冻结和能力，不继承原归属、组级冻结或提交证据。网关重建须重新许可，同一网关上使用已许可接入条件的同类组可复用该网关的接入确认。身份不明时先核清旧责任，禁止按名称生成映射身份。

暂时读不到 Service 或 VIP 时保留原保护。确认目标消失或 Service 同名重建时，旧映射须失效并清理。等待目标恢复期间仍按已确定且与当前授权相容的范围保护，取得新 VIP 后重算。即使使用同一组，也不能将新 Service UID 或新目标视为冻结前的原映射。

**组级保护。** 按上述范围检查所有命名空间。存在有效引用或旧风险时，禁止删除、改名、更改族、动静态模式或地址来源接口。删除组还须在提交后的整份网关声明中消除对它的显式授权引用，允许同次移除授权条目。`*` 不单独阻止删除。移除授权不能在同次请求中绕过尚存的业务保护。静态成员按[差异更新](external-addresses.md#选择和展开)，不要求先清空本组业务。其他不相关组独立变更。

## NATGateway 删除与变更保护

**存在网关级有效引用或未核清责任时拒绝删除、改接及退役。** 拒绝请求不会触发级联删除或撤销。先迁移、撤销平台授权或删除相关申请，核清所有旧风险，再提交变更。新网关上的申请生效不解除原责任。管理员可提前[冻结新增业务映射](operations.md#冻结和解除冻结)。 只收紧插件本地授权不会解除已有引用或清理责任。

受保护的网关级配置包括 `spec.provider`、`host`、`port`、`sourceIP`、`tlsServerName`、认证和信任引用、影响接入范围或对象定位的厂商参数。变更独立 TLS 名称须重新确认接入，不能借此重复注册同一管理端点。禁止通过改默认接口绕过组级保护。组级变更按上节单独判断。同一实际网关换接入点不能并行注册第二份。

**再次改接须等前一次变更被记录。** Controller 在网关状态中记录已处理的受保护接入配置。改接生效后，旧许可和旧确认 ID 立即不可用。准入将更新前对象的受保护配置与其状态记录比较，若仍不一致，拒绝再次改接，含改回原值。Controller 将旧许可及确认 ID 作废并同时记下新配置后，即可再次申请改接，无需先连通或许可中间网关。改回仍须取得新的确认 ID 并复验。仅调整授权、检查周期或超时不触发此限制。

同一网关身份一旦观察到设备永久退役，`status.deviceRetiring` 保持为 true，后续返回未退役状态也不能恢复业务。此标记独立于控制器显式退役操作的 `status.retiring`。只有 `status.retired` 表示集群侧交接已完成。退役中保留清理责任，操作次序见[停机与退役](operations.md#停机与退役)。

**异常暂停期间，即使没有有效引用也禁止直接删除或修改受保护的接入配置。** 正常使用须先恢复，永久退役须显式提交 [Retire](operations.md#退役暂停中的网关)。临时核实尚无结论时也不得通过删除或改接绕过核实。将同一资源换接其他实际网关不能转移未解除的事件。

[网关级退避](operations.md#网关暂停与退避)任一截止时间未到或无法确认时，也拒绝删除网关或修改受保护的接入配置。退避不妨碍满足条件的暂停网关先进入 `Retired`，须等退避结束才能删除。

处于 `Retired` 的网关拒绝新引用、新建、重建、恢复、能力确认、冻结、解冻和改接，仅在有效引用与未决责任均已清空、退役结果已写回且退避已结束后允许删除。退役不自动删除声明。已解除暂停的正常网关按有效引用、退避和清理条件允许删除或变更。上述限制在 [API 准入阶段](operations.md#网关准入校验)执行，无法核清时拒绝。网关状态写回和必要清理不受阻。允许调整核对周期及同一引用下的合法凭据轮换，均不能绕过接入保护。

授权规则（`spec.policies`）和 IPv6 模式规则（`spec.ipv6.rules`）可动态修改，遵守[冻结期间的配置限制](operations.md#冻结和解除冻结)。新策略通过校验后，控制器重新核对受影响的映射，撤销失去授权的入口，按新规则处理符合条件的申请。IPv6 模式变更或失配按[旧模式清理顺序](lifecycle.md#ipv6-模式变更)处理。未受影响的入口照常核对。

## DNAT 公网地址

DNAT 只使用 [`spec.externalIPGroups` 中的静态或动态地址组](external-addresses.md#地址组声明)，逐入口核实地址族、实际地址及固定端口。多地址均须满足匹配范围和冲突约束。IPv6 直接放行使用目标 VIP。

地址资格由网关插件决定，默认仅允许合规公网单播。网关管理员可在本地显式放宽到 IPv4 私网、共享地址及静态 IPv6 ULA，仍受接口、授权和 CIDR 限制。动态 IPv6 和 Firewall 仍要求合规公网单播。设备收紧范围即撤销失去资格的实际入口，放宽时在原逻辑授权内重核，禁止越过停止、暂停或删除。

Controller 查看[可用 IP](gateway-api.md#发现与预检)，展示地址类别和就绪情况。DNAT 须实际转换至指定目标，不可用直连代替。入口就绪、实际生效和端到端公网可达分别判断。

参数或授权不符时逐项说明原因。插件发现受管运行规则被改写时立即停止受影响逻辑映射，保留正确声明及偏差，撤销全部实际入口。固定端口或隔离违规另按[网关暂停](operations.md#网关暂停与退避)处理。Controller 保留未知风险，不能因设备已撤净偏差而删除仍获授权的原声明。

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

模式规则只决定如何处理流量。每条映射仍须完整匹配一条 `spec.policies` 授权规则。没有模式规则匹配目标 IPv6 VIP 时，该项报错，不使用默认模式，不建立入口。优先遵守[授权与披露限制](#授权规则)。无权时只报告允许披露的拒绝结果，不回显推导出的 VIP 或匹配细节。其他可行项继续处理。

| 模式 | 公网客户端访问的地址与端口 | 网关行为 |
| --- | --- | --- |
| 防火墙放行 | 公网可路由的 IPv6 VIP 和 Service 端口 | 仅放行获授权的流量，保持目标地址和端口不变 |
| IPv6 DNAT | 网关公网 IPv6 地址和获准的公网端口 | 转发至选定的 IPv6 VIP 和 Service 端口，允许内外端口不同 |

放行模式下，若显式指定 `externalIPGroupRefs.ipv6` 或申请的公网端口与 Service 端口不同，控制器应明确拒绝该项。网关不支持配置的模式时，报告该项失败，不自动切换模式。其他可行项仍独立处理。`NATMapping.status` 按实际采用的模式记录已确认的公网入口。放行模式还须核实网关返回的地址为目标 VIP、端口为 Service 端口。返回其他地址时立即取消资格，按归属核清非预期规则，不得改作 DNAT。固定端口不符按[网关暂停规则](operations.md#网关暂停与退避)处理。

## 管理员操作资源

**`NATGatewayAction` 是集群级自定义资源。** 操作资源本身没有命名空间，按名称引用集群级 `NATGateway`。管理员可通过 RBAC 单独授予操作资源的创建和读取权限，无需授予修改网关配置的权限。七种操作共用该资源的创建权限。

操作创建后 `spec` 不可修改，`status` 仅由控制器维护。控制器核对目标网关 UID 与当前操作的确认范围或异常归属，操作不能随同名网关重建而转移。未进入持久化终态的操作禁止普通删除。由[准入校验](operations.md#网关准入校验)保护，执行和重试遵循[操作结果与等待](operations.md#操作结果与等待)。`ConfirmCapabilities`、`Freeze`、`Unfreeze` 使用 `spec.confirmationID`，恢复、退役和隔离确认使用 `spec.incidentID`，清理确认使用 `spec.mappingRef` 及 `spec.entries` 中的逐项异常 ID。创建时拒绝缺项或混用。

| `spec.action` | 用途 | 控制器核对范围 |
| --- | --- | --- |
| `ConfirmCapabilities` | 首次接入或维护后复验 | 网关 UID、实际接入条件、本次许可或复验的确认 ID。不得通过操作更改功能选择 |
| `Freeze` | 冻结新增业务映射 | 网关 UID、具体冻结范围及身份、当前未冻结状态及确认 ID |
| `Unfreeze` | 解除指定范围冻结 | 网关 UID、对应范围及身份、当前冻结状态及确认 ID |
| `Resume` | 解除对应事件对新建和恢复的限制 | 目标网关、当前暂停事件及恢复条件。涉及网关插件暂停时还须核对匹配的设备事件、版本与解除结果 |
| `Retire` | 永久退役已暂停的网关 | 网关 UID、当前暂停事件、有效引用、未决操作和清理结果 |
| `ConfirmIsolation` | 确认管理员已隔离旧主 | 网关 UID、隔离事件、旧主身份和任期、受影响的操作集合 |
| `ConfirmMappingCleanup` | 提交旧映射已在网关侧清理的人工确认 | 目标网关、原 `NATMapping` 的命名空间、名称和 UID、当前待处理异常及对应的旧入口 |

`ConfirmMappingCleanup` 按[旧映射清理确认流程](lifecycle.md#设备状态持久化)处理，不解除网关暂停。`Resume` 也不能代替旧映射清理确认。[隔离确认](operations.md#确认旧主隔离)只处理旧主写入风险，不确认规则清理，也不解除网关暂停。退役与恢复只能对同一暂停事件成功执行其中一种。

两种网关复用这些操作。[双侧恢复](opnsense.md#严重违规的协调恢复)由控制器执行，CLI 不直接调用插件。`Resume` 不解除紧急停用，`Retire` 不卸载插件。强制清理指定孤儿仅限网关管理员在紧急停用期间本地执行，不新增集群操作或直接释放 VIP。

**一次 `ConfirmMappingCleanup` 可确认同一 `NATMapping` 下一个或多个明确指定的旧入口。** CLI 和控制器均须核对目标范围。拒绝空列表、通配符和跨 `NATMapping` 的请求。`spec.entries[].entryID` 在批内必须唯一，重复时无论 `incidentID` 是否相同，CLI 不提交，API 在创建时拒绝整批。仅处理管理员逐项列出的入口，未选中或提交后新增的待处理入口保持原状。

所有操作在创建时限制标识长度，并按完整对象检查写入容量。首版候选上限为每批 256 项、入口 ID、异常 ID 和确认 ID 各 128 字节，独立于映射展开限额。历史入口也可拆批确认。控制器生成的 ID 须满足相同限制。计入元数据、全部请求项、每项结果、有限长度的错误原因和最终状态所需空间。即使请求本身能写入，预计无法写回完整结果也须在执行前拒绝创建并提示拆批。CLI 预检，API 对直接提交同样校验。不得执行一部分后再因容量不足丢弃结果。未完成期间，增大对象的元数据更新也须为剩余结果和终态预留空间，空间不足时拒绝该次更新，不能阻止控制器写回状态。

Service 引用及该入口的网关授权仍有效时，控制器在 `NATMapping.status` 的待人工核实项中提供旧入口详情、稳定的 `entryID` 和本次 `incidentID`。同一次异常重试或接管后标识不变，新异常不能复用旧异常 ID。入口 ID 绑定原映射身份，不能使用列表下标或设备 UUID。操作的 `spec.mappingRef` 绑定原申请，`spec.entries` 逐项携带两个 ID，结果按同一对 ID 关联。旧项不允许公开时，改由获准的管理员从映射 Secret取得旧入口及对应 ID。记录丢失时先按[恢复要求](lifecycle.md#映射-secret-缺失或损坏)核实原范围，重新登记的异常使用新 ID。见[清理确认示例](operations.md#确认旧映射已清理)。

**地址为空仍可能有清理责任。** 人工清理的 entryID 为操作资源中的原责任引用，绑定 mappingId、逻辑版本和已有的地址与实际版本。不得为实际入口另分配网关 ID。必须确认整条声明、可恢复入口和在途影响已解除，不能以某个历史地址消失代替。

**请求范围合法后，逐项核对入口和对应的异常。** 有旧主写入风险的项必须先完成[隔离核实](operations.md#旧主隔离与未决操作)并使用隔离后生成的异常 ID。最终采纳前须核清已知的在途写入风险，包括迟到的撤销。仍有风险时该项拒绝并说明原因，不得计为成功。有效项正常确认，过期或不匹配的项分别报错，不回滚其他项。控制器将每项结果和失败原因写入 `NATGatewayAction.status`。全部确认时返回成功，全部被拒绝时返回失败，两者并存时返回部分成功。确认成功仅表示采纳该项人工核实结果，后续释放前仍须复核有无新风险及其他清理条件。

### 操作状态

`NATGatewayAction.status.phase` 取 `Pending`（等待处理）、`Running`（执行中或等待核实）、`Completed`（全部结果已确定并持久化）。开始执行时记录 `startedAt`，以 `reason` 说明当前原因。批量确认按 `entries[].entryID` 和 `incidentID` 关联逐项的 `result` 与原因，已完成项可先保存。

只有 `Completed` 才填写操作级 `result` 和 `finishedAt`。全部成功为 `Succeeded`，部分成功为 `PartialSuccess`，全部失败或明确拒绝为 `Failed`。回执丢失或执行结果未知时保持 Running，不能提前结束、删除或开始计算保留期。见[操作结果与等待](operations.md#操作结果与等待)。
