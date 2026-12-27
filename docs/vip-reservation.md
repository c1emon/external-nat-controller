# VIP 保留与释放协议

[需求总览](requirements.md) · [验收场景](acceptance.md)

**协作模式只使用 LB 提供的 VIPReservationClaim。** 从旧 VIPReservation 切换前须按旧协议核清责任。差异、权限和中断恢复见[接入设计](claim-design.md)。

本页约定两个控制器之间的协作方式。Service 选择、授权和配置入口见[资源契约](api.md)，公网入口的归属与清理见[映射生命周期](lifecycle.md)。

## 保留单位

服务 A 和 B 可以共享一个内网 VIP。假设 A 使用 `192.0.2.10:443/TCP`，B 使用同一地址的 TCP 80。若 A 移除 TCP 443 时网关离线，B 即使没有重新申请地址，也可能通过新增 TCP 443 接收 A 的公网流量。

### 端点归属

**按内网端点（VIP、传输协议、Service 端口号）保留。** 端口取 `spec.ports[].port`，不使用公网端口、NodePort 或 targetPort。保留期间只能由原 Service UID 使用该端点。支持共享 VIP 的分配方可允许其他 Service 使用相同 VIP 的其他端口或协议，例如 TCP 80 和 UDP 443。下文及其他文档中的“保留 VIP”“释放 VIP”和“复用”均指对应的受保护端点。若整址分配会使旧端点也能被接管，就必须继续保留整址。Incus LB 当前执行整址互斥，同址各份 Claim 分别确认和解除，新使用者必须满足所有剩余约束。

两种模式都允许 Service 先删除。负载均衡控制器或独立模式管理员负责端点互斥，包括共享地址上的监听变更、删除、换址、同名重建及共享地址池的分配协调。无法保证互斥时不接入该端点。External NAT Controller 核对分配方的确认和可见的冲突，不扫描或重建各分配方的内部状态。

[规则清理条件](lifecycle.md#清理完成判据)满足后可按本协议解除保护。已有连接由网关管理，不单独等待连接状态消失。

业务资格与网关事实[分别报告](gateway-adapter-design.md#逐入口分层状态)。状态陈旧、资格失效、应用停止消费均不能证明端点可以复用。展示遵守[跨命名空间披露限制](api.md#授权规则)。

## 保留模式与匹配顺序

**管理员通过策略 ConfigMap 按目标 Service 的 `spec.loadBalancerClass` 配置 VIP 保留模式。** 优先精确匹配类名。字段未设置或没有匹配的类名时，若配置了默认规则，则使用该规则。同一 Service 的期望模式一致，[切换条件](#模式切换)与协作确认按端点分别核对。未收到确认时不得改用默认规则。

**有效配置中既没有匹配的类名规则，也没有默认规则时，拒绝创建受影响的映射。** 控制器不向网关发送创建请求，通过 `NATMapping.status` 和 Kubernetes Events 说明目标 Service 的类名或字段未设置，并明确报告缺少适用的 VIP 保留规则。管理员补齐规则后，控制器自动重新核对申请，满足条件时继续创建，无需修改 `NATMapping`。

**最后成功持久化的策略移除了唯一匹配规则时，拒绝新建和重建。** 即使原保留仍有效，也立即尝试写回 `Eligible=False`，登记并主动清理受影响的自有入口。清理和交接前继续保护旧端点。恢复匹配后自动复核，不取消已登记的清理。若已进入释放，等释放完成再申请。配置解析失败、快照结果未知或暂时无法读取均不单独构成撤权。

**独立模式**适用于未实现协作协议的负载均衡器。管理员须通过端点预留或整址预留等方式保证旧端点不会提前复用。控制器无需等待外部保留确认，仍须核对 Service UID、VIP、端口、授权及旧入口清理情况。控制器无法代替管理员阻止外部地址池重新分配端点。

纯独立部署且无遗留协作责任时，启动、调谐、清理、退役均不需要 Claim API、监听或权限。混合部署及已关闭协作但仍在交接的部署必须保留依赖。仅改策略、查询失败或 CRD 不存在均不能证明原责任已结束。

## 共享保留与职责分工

**协作模式**使用 incus-lb-controller 维护的集群级 `incus-lb.clemon.icu/v1alpha1` 资源 `VIPReservationClaim`（复数 `vipreservationclaims`）。应用只提交 `NATMapping`。NAT 不安装该 CRD 或共享准入策略。

| 控制器 | 对 `VIPReservationClaim` 的写入职责 |
| --- | --- |
| External NAT Controller | 创建申请，管理自己的 Finalizer、内部交接标记与 `spec.intent`、`spec.requestID`，核清公网责任后显式释放，确认后收尾 |
| 负载均衡控制器 | 维护 `status`，确认对应 Service UID 和内网端点的保留已生效且重启后仍有效，并在解除保护后反馈释放结果 |

启用 `VIPReservationClaim` 的 `status` 子资源，按上述分工配置 RBAC。External NAT Controller 读取保留结果，不能自行写入确认。负载均衡控制器读取申请，不能修改 `spec`。应用无需写入 `VIPReservationClaim`。首版将获准更新保留状态的负载均衡控制器视为受信组件。按类名过滤和核实分配记录是各控制器必须遵守的行为约束，首版不承诺按类名在 API 层隔离状态写权限。

**目标 Service 指定了 `spec.loadBalancerClass` 时，External NAT Controller 将类名原样写入 `VIPReservationClaim.spec.loadBalancerClass`。** 即使通过 ConfigMap 默认规则选中协作模式，也保留 Service 指定的类名。仅负责该类的负载均衡控制器处理保留和释放请求，其他控制器忽略该资源。确认保留前还须核对自身分配记录中的 Service UID 和完整端点。Service 删除后，仍按保留资源中记录的原类名处理释放。

**创建前必须按实际类名、VIP 所属 CIDR、目标 Service 的业务 Namespace 匹配唯一 LB 部署。** 当前 Incus 消费者准入只接受 `incus-lb.clemon.icu/ovn`。未设置类名仍属于实际默认分配方。即使默认规则选择协作，也不能向 Incus 提交无类名申请或代填类名。无匹配、多匹配或范围不明均报告配置错误，不降级。

**同一 NAT 消费者按端点共享一份 Claim。** `metadata.name` 为 `ext-nat-` 加规范化文本 `VIP/协议/十进制端口` 的 SHA-256 前 28 字节小写十六进制。`192.0.2.10/TCP/443` 对应 `ext-nat-631b71ced4ed8c9c028f48a8467be54f6abaad2f44da2755a7770c6e`。同址同端点可以有其他消费者和管理员的独立申请，NAT 不接管或删除这些申请，也不把它们计为自己的引用。

创建时固定 `requireAllocated: true` 和 `releasePolicy: Explicit`，写入与认证用户名完全一致的 `spec.requester`、`intent: Reserve`、非空 `requestID` 及唯一 Finalizer `external-nat.clemon.icu/protection`。保留是对原 Service 已分配端点的保护，不再次分配 VIP。`spec.serviceRef`（namespace、name 和非空 UID）、`spec.vip`、`spec.protocol`、`spec.servicePort` 和原类名固定。遇到同名对象必须核对完整端点、原归属和保留资源 UID，禁止按名称接管。原保留完成释放和删除后，新 Service 才能创建同名保留，不能继承旧 UID 的确认。

仅创建时写入一次初始化注解。LB 条件移除该键，NAT 后续更新均按最新读取保留该键的现状，禁止改删或补发。以下示例中的账号、原 Service UID 和请求 ID 须由部署和实际请求提供。

```yaml
apiVersion: incus-lb.clemon.icu/v1alpha1
kind: VIPReservationClaim
metadata:
  name: ext-nat-631b71ced4ed8c9c028f48a8467be54f6abaad2f44da2755a7770c6e
  annotations:
    incus-lb.clemon.icu/unstarted: v1
  finalizers: [external-nat.clemon.icu/protection]
spec:
  requester: system:serviceaccount:external-nat-system:external-nat-controller
  serviceRef:
    namespace: git
    name: git-server
    uid: "11111111-2222-4333-8444-555555555555"
  vip: 192.0.2.10
  protocol: TCP
  servicePort: 443
  loadBalancerClass: incus-lb.clemon.icu/ovn
  requireAllocated: true
  releasePolicy: Explicit
  intent: Reserve
  requestID: reserve-001
```

同一 Service UID 的同一端点跨网关、跨命名空间共享协作保留。不同协议、端口或 VIP 分别申请、确认、失效和释放。删除其中一份申请不得解除其他申请仍依赖的保留。删除目标 Service 或申请所在的命名空间后仍须保留这份资源。两个网关都映射同一 Service 的 TCP 443 和 UDP 443 时，共用两份保留。

共享地址、端口及其组合不增加内网端点保留数量。动态逻辑映射在首次接纳前就要落实保护。即使尚未开放、地址变空、Controller 离线、插件暂停、Stopped 或仅部分撤净，仍可能有转发或恢复责任。按原声明核清显式删除、在途操作、实际偏差及其他引用后才可交接。

网关插件已接纳的声明（含零地址、首次开放中、暂停、明确停止及待撤销项）和可恢复的运行风险都计入原端点责任。本地撤权、紧急停用、释放网关额度、强制清理孤儿或卸载插件均不能直接解除保护。由控制器按[设备清理判据](lifecycle.md#清理完成判据)核清后再汇总交接。

共享前还须核对保留资源中的原 `loadBalancerClass` 与当前 Service 类名完全一致，包括未指定的情形。类名不同不复用、不改写原保留的类名，也不并建第二份保留。按[类型与类名变化](lifecycle.md#service-类型与类名变化)先清理，再由原控制器释放，最后按新类重新申请。

仅在 Service 状态中看到地址不足以确认保留。External NAT Controller 逐个端点核对 `VIPReservationClaim` 中的确认结果，尚未确认的条目在 `NATMapping.status` 中报告等待原因，不向网关发送创建请求，也不自动切换到独立模式。其他已确认且符合条件的端点可独立继续。LB 核实正式绑定、发布记录及实际归属。没有可用后端也可取得 Reserved，业务可达性须独立验证。

Service 同名重建、换址或更换协议和端口后，旧 UID 或旧端点的确认不可沿用。收到确认后，控制器重新核对当前 Service UID、完整端点和申请条件，再按已有的清理与重新关联规则处理。

## 确认有效性与故障处理

**每次意图变更都要能与确认一一对应。** External NAT Controller 创建保留、失效后请求重新确认或切换为释放时，在同一次更新中写入 `spec.intent`（`Reserve` 或 `Release`）和新的 `spec.requestID`。同一次请求的重试、重启和接管沿用原 ID。重新确认即使意图仍是 `Reserve` 也必须更换 ID，使 [`metadata.generation`](https://kubernetes.io/docs/tasks/extend-kubernetes/custom-resources/custom-resource-definitions/#status-subresource) 前进。

负载均衡控制器通过一个 `status.result` 报告本次请求的结果，用 `reason`、`message` 和 `lastTransitionTime` 补充原因和变化时间。

| 结果 | 含义与处理 |
| --- | --- |
| `Pending` | 正在处理，等待确认 |
| `Rejected` | 明确无法保留的通用拒绝。报告原因，不创建映射，等待正常调谐重新核实，不另设占用处理或专用重试流程 |
| `Reserved` | 已确认对原端点的保护生效，其他条件仍须检查 |
| `Invalidated` | 已确认的保留明确失效，按下文取消资格并清理，不得用 Rejected 代替 |
| `Released` | 已确认本次释放，含确认从未保留且旧请求不会再执行的情况 |
| `Unknown` | 暂时无法核实，暂停相关不安全操作，保留已有责任 |

除匹配本次 Release 的 Released 外，任何结果都不能作为释放确认。未得到有效保留确认前不向网关创建映射。

负载均衡控制器执行前核对最新意图，完成后按资源版本条件写入 `status.observedGeneration`、`status.requestID` 和结果。写冲突时重新核实，不得将旧结果改标为新确认。只有资源 UID、requester、Service namespace/name/UID、固定的分配要求及释放策略、原类名、VIP、协议、Service 端口、请求 ID、代次和结果对应的意图全部匹配时，才可采纳保留或释放确认。控制器接管时也执行同一检查。释放确认核对保留资源上固定的原类名，不要求已删除或已变更的 Service 仍由原控制器负责。

`status.requestID` 必须等于 `spec.requestID`，`status.observedGeneration` 必须等于当前 `metadata.generation`。`currentVIP`、`candidateVIP`、`retiringVIP` 只表示地址进度。Unknown 的 `PreviouslyReserved`、`ReserveUnverified`、`ReserveHistoryUnknown` 和 `ReleaseInProgress` 仅辅助诊断。

**VIP 保留确认持续有效，直到明确释放或失效。** 负载均衡控制器无需定期刷新 `VIPReservationClaim.status`。只要状态可正常读取、确认仍匹配当前保留资源、Service UID 和完整端点，就不能仅因状态长期未更新或负载均衡控制器暂时离线而暂停符合条件的新建和核对。无需为刷新状态而重发保留申请。

**已确认的保留暂时无法核实时**，包括读取失败、状态为空、缺字段或确认身份不匹配，暂停相关新建、重建及不安全的变更，报告 `Eligible=Unknown` 和原因，不推进成功核对时间。不因此单独撤销或释放。明确失效仍优先，其他端点独立处理。 两类插件都看不到集群侧保留状态，原授权下仍可能首次开放、换址或恢复。需要立即阻断时由管理员隔离或紧急停用。

恢复读取后，自动重新核对保留、Service UID、完整端点、授权和设备状态。旧入口仍符合条件时沿用原身份继续调谐。需要重新建立的入口按新建条件处理。

**负载均衡控制器明确报告 VIP 保留已失效时，立即尝试写回 `Eligible=False`，主动撤销依赖该保留的所有自有映射。** 处理范围覆盖共享该保留的不同命名空间和网关，同一 VIP 的其他端点及其他 VIP 不受影响。在各关联 `NATMapping.status` 中报告失效原因和清理进度。暂时无法读取保留状态不视为明确失效。

同一次请求一旦明确失效，负载均衡控制器保持该失效结果，不能用迟到的成功覆盖。External NAT Controller 先持久化受影响条目的清理责任，核清原责任后，再为仍需协作保留、未在等待切换且保留资源未进入删除的端点发起新一轮保留。若已无需求、正在等待切换或资源已进入删除，则核清旧风险后走释放流程。重新获得与当前 Service UID、完整端点和新请求匹配的有效保留确认后，控制器自动核对旧入口清理结果、Service 声明和授权。仍符合条件且旧入口已确认清理的条目自动重新申请，确认提交并持久化后报告结果。清理结果未知的条目继续清理，不重复创建。

保持 Reserve 更换 ID 时，准入要求 `oldObject` 未进入删除，原结果为 Invalidated，且原回执的 ID、代次与原请求及对象完全一致。超时、Unknown 或仅有本地失效记录不能换号。首次确认前或删除中仍可改为 Release，必须同时换用新 ID。Release 写入后同 UID 的意图和 ID 都不可再改。

## 模式切换

**存在存量保护责任的端点禁止在线切换。** `Independent` 与 `Cooperative` 双向遵循同一规则。ConfigMap 可正常提交，当前生效的目标模式取自[策略快照](lifecycle.md#策略生效顺序)。按 VIP、协议、Service 端口跨申请、跨网关核对原责任，其他端点独立处理。

**协作转独立时，管理员须在提交新策略前安排好独立预留，确保旧保护退出时即生效。** 控制器不会等待额外的独立保留确认。若无法保证这一点，先停发并撤回相关申请，等旧责任核清、落实预留后再提交新策略和申请。

1. 仍有原映射、可能恢复转发的规则、在途写入、未完成的保留或释放时，报告原模式、期望模式和阻塞原因。继续按原模式保护并核对合法存量，暂停该端点新增、重建和扩大暴露的变更。允许撤销和清理，不允许同一端点的新旧映射分别依赖不同模式。仅等待新模式的请求不阻塞清理。
2. 管理员先撤回相关声明或移除涉及该端点的映射项，安排中断窗口。仅切换配置不会自动拆除合法旧入口。旧端点的设备风险核清后，原协作模式须按[释放流程](#释放责任交接)完成释放并删除旧保留，含尚未确认的 `Reserve`。独立模式由管理员保持预留至清理完成。
3. 原责任结束后自动按最新有效配置重新核对仍在等待的申请。转协作须取得新确认，转独立须由管理员落实预留。删除的声明需要重新提交。若配置改回且尚未启动清理，按原模式继续。已登记的清理或释放不撤销，切主后继续核实。

平台撤权、唯一适用的策略被移除、保留失效和目标消失仍优先取消资格并清理。保留模式切换与[IPv6 入口模式切换](lifecycle.md#ipv6-模式变更)分别处理。

## 旧入口清理与释放

**双方仅通过 Claim 协作。** LB 无需读取 `NATMapping` 或访问网关。External NAT Controller 汇总所有关联映射和公网入口清理结果。删除 Service 或换址时，双方分别承担以下职责。

1. 负载均衡控制器确保已确认的保留独立于 Service 生命周期。即使 Service 已删除或控制器重启，也必须阻止其他 Service UID 接管该端点，直到按匹配的显式释放请求解除保护。
2. External NAT Controller 阻止针对旧 Service UID 和该端点的新映射，立即取消旧入口资格，核对在途请求，撤销自有入口，在 `NATMapping.status` 中按原 Service UID 和旧端点报告各条映射的清理结果。换址后仍需保留旧目标的清理信息。

**External NAT Controller 创建 `VIPReservationClaim` 时添加专用 Finalizer。** 收到误删请求后，负载均衡控制器继续保护端点，仅凭删除请求不得释放。控制器立即按该端点重新分类，先判定哪些引用仍阻塞释放，再决定是否登记待释放标记。

- 已接纳且保留确认仍有效的逻辑映射继续按原授权核对和运行，包含尚未首次开放、暂时零地址的动态声明，均阻塞释放。未决操作、待核实或待清理入口继续阻塞释放。确认暂不可读或明确失效时按上节处理。不能为删除中的保留重新申请确认或重建已失效的入口。
- 从未接纳且无在途风险、或已核清旧入口的需求转为等待新保留，即使原 `NATMapping` 仍在也不计入旧引用。新申请同样等待，其他端点独立处理。
- 没有阻塞项时立即按下节交接，包括首次 `Reserve` 仍未得到确认的情况。重启后沿用同一分类和请求，旧保留删除后按最新策略处理，仅在仍需协作保护时重新申请。

### 释放责任交接

首次申请保留前，按 [NATMapping 删除与 Finalizer](lifecycle.md#natmapping-删除与-finalizer) 记录关联和保护。保留申请发出后，绑定实际 `VIPReservationClaim` UID。创建结果未知时先核对，不能把未收到确认当作未申请。

**按实际保护责任计数。** 对同一 Service UID 和完整端点，按旧 `VIPReservationClaim` UID 汇总跨网关、跨命名空间的协作入口、仍可首次开放或恢复的声明（含零地址）、待清理项、未决操作和交接风险。依赖旧确认的任何一项尚未核清，都须保留旧保护。交接不明时不得释放。

**已知错误转发也阻止释放。** 若受管规则实际误指向另一端点（包括专用 Anchor 内无法关联 ID 的错误转发），按已知的 VIP、协议和端口登记额外风险，保留原目标责任。即使来自另一 Service UID，发出释放请求前也须核清该端点的错误转发及恢复风险。只阻塞相关端点，不替其他服务申请或接管保留。没有现成保护或释放已发出时立即告警，由管理员隔离，控制器停止涉及该端点的新建和复用并按归属清理，不撤回已发出的释放。

仅等待新保留或新模式且没有旧风险的申请不计入旧责任。旧协作保留未完成释放和删除时，不得在同一端点启用独立模式。

逐项持久化退出结果。仍有其他协作责任时可结束当前申请。最后一份退出时须确认释放意图已写入 `VIPReservationClaim.spec`，再删除最后一份关联记录。由保留资源及其 Finalizer 承担后续等待责任，原申请无需等到负载均衡控制器完成释放。

等待保留确认时取消申请也遵循上述流程。已核实从未向网关发出请求的项无需等待网关。若保留请求确实未创建且无在途创建，可直接结束该关联。若保留资源已存在但从未实际保留，负载均衡控制器须确认不会再执行旧保留请求，并对本次释放返回已无保留的确认。

### 释放请求跨任期恢复

接管时先检查当前保留身份和待释放意图。旧主不得覆盖新主的决定。已开始释放或写入结果未知时，即使仍看见旧保留确认也不得复用。核实后按原请求继续，不能因切主、超时或新引用取消释放。候选写入顺序见[技术设计参考](implementation-notes.md#保留交接)。

**解除协作保护必须先请求释放，再等待确认，最后完成保留资源的删除。** 删除 Service、换址或移除最后一条协作映射时均使用以下流程。

1. External NAT Controller 按上文范围核清所有依赖旧保留的责任，确认符合[清理完成判据](lifecycle.md#清理完成判据)，且无可能建立、恢复旧规则或误删后继入口的在途写入，再修改 `VIPReservationClaim.spec` 显式请求释放。
2. 负载均衡控制器核对保留资源 UID、原类名、Service UID、完整端点、释放请求 ID 和代次，仅解除对应的协作保护，并在 `VIPReservationClaim.status` 回写本次释放结果。重复处理同一请求须保持幂等。已释放但回写中断时，重试或重启后只补写同一次释放的确认，不能影响新的分配关系。无法核实已释放或从未保留时，报告无法核实，不凭端点空闲推断成功。重新分配仍须满足独立模式的保留要求。
3. NAT 重读核实原 UID、申请者、固定目标及本轮 Release、ID 和当前代次的 Released，按 UID 和版本条件先移除自己的 Finalizer。误删导致代次变化时必须等待本代回执。已在删除中沿用原请求。
4. 未在删除中则核实移除后的结果，用原 UID 和最新 `resourceVersion` 按默认或 Background 策略删除。中断后即使没有业务记录或 Finalizer，也要重新发现、核实回执并补删。不得凭 Finalizer 缺失推断成功或操作同名后继对象。

**从开始登记待释放标记起，同一端点的所有新申请（含不同 UID 和等待切换的申请）等待本次释放完成。** External NAT Controller 在 `NATMapping.status` 中报告等待原因，不取消释放，也不向网关发送创建请求。尚未发起网关请求的等待项不阻塞旧保留的释放。

收到释放确认并删除旧 `VIPReservationClaim` 后，控制器自动重新核对申请、Service UID、完整端点和授权。按最新有效策略选择保留模式。仍需协作的同一 Service UID 的合规申请共享一份新建的 `VIPReservationClaim`，收到新确认后才可创建公网映射。同名资源不得沿用旧确认。转独立的端点须落实管理员预留。LB 自本轮 Released 持久化起即可按剩余约束允许其他合格 Service 接管，无需等待 NAT 删完对象。

网关不可达且缺少旧入口清理证据、清理结果未知或映射监听尚未同步时，External NAT Controller 不得请求释放。不能仅凭某个 `NATMapping` 消失或当前列表为空推断清理完成。协作机制验证前，实验使用不会自动复用的 VIP。
