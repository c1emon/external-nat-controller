# External NAT 接入 VIPReservationClaim

**当前消费边界。** 发布构建固定 LB v0.4.0。Controller 和 CLI 共用 Claim 注册、消费者身份校验、资源名及当前代次的请求回执判断。CLI 只展示当前请求的结果，过期回执或与请求意图矛盾的结果按 Pending 展示。设备写入、续约和释放仍由 Controller 单独核对任期、日志、Finalizer 和交接证据。CLI 仅通过[只读投影](../internal/journal/review.go)获取选中的受限清理项，解码和原始日志校验仍由[控制器读取实现](../internal/controller/cli_review.go)负责。

**接入基线。** NAT 从 `2fac573` 切换到 LB `08623d9` 的公开协议。复核至 `d6e442e`，Claim API、CRD 和消费者补丁未变。共享准入收紧了 LB 自有清理标记的名称要求，未改变 NAT 消费者规则。LB 新增的未决操作和 NodePort 复用核实由 LB 侧处理。验证范围见[隔离结果](acceptance.md#claim-隔离验证结果)。

## 代码入口

[调谐](../internal/controller/reconcile.go)协调单网关轮次与全局收尾。[共享消费类型和注册](../internal/claim/types.go)、[身份与回执核验](../internal/claim/identity.go)、[控制器直读](../internal/controller/claim_api.go)、[独立监听](../internal/controller/claim_watch.go)、[控制器日志与 Claim 绑定](../internal/controller/claim_identity.go)分别处理共享契约及写入责任。[访问与撤权](../internal/controller/claim_access.go)使用[持久化快照](../internal/controller/policy_snapshot.go)。

[申请](../internal/controller/claim_reserve.go)登记责任，[状态转换](../internal/controller/claim_state.go)集中处理原请求绑定、失效及新请求接续。换号提交后如发现新风险，仍先核清旧设备责任，再绑定已提交的原换号请求。[刷新与换号](../internal/controller/claim_refresh.go)处理失效和重试。[共享判断](../internal/controller/endpoint.go)和[风险判据](../internal/controller/endpoint_risk.go)共同约束[释放交接](../internal/controller/claim_release.go)。交接后由[全局收尾](../internal/controller/claim_finalize.go)等待 LB 回执，[映射退出](../internal/controller/mapping_exit.go)可以独立完成。

## 对照结论

以 LB 仓库的 `docs/vip-reservation.md`、`docs/claims.md`、`openspec/changes/add-vip-reservation-claims/{design.md,specs/vip-reservation-claims/spec.md}` 为语义依据。实际接口见该仓库 `api/v1alpha1/types.go`、`config/claims/{crd/claim.yaml,admission.yaml}` 和 `config/examples/{consumer-patch.yaml,consumer-rbac.yaml}`、`examples/consumer/preflight.go`。

API 和安装材料已在 `2c8025e` 落地，`f4403e8` 增加 Incus 持久记录及条件写入，`8bb57a1` 接入队列。`e599600` 已实现正式分配核实与首次保留。后续已增加显式释放与恢复。08623d9 正在重构内部进度，消费者仍只使用公开回执。

| 切换前的 NAT 基线 | 本次调整 |
| --- | --- |
| [类型](../api/v1alpha1/types.go)、[spec](../api/v1alpha1/spec.go)、[生成目录](../charts/external-nat-controller/crds)含第四种自有资源 | 移除 VIPReservation 的类型、Scheme、生成物和旧 CRD 文件。重新生成、核对三种 NAT 资源。LB 提供集群级 `incus-lb.clemon.icu/v1alpha1` 的 `vipreservationclaims` |
| [Hook](../internal/admission/hook.go)按 kind 特许控制器写内部注解及预置 Finalizer，[校验](../internal/admission/validate.go)含旧 spec | 移除特许和旧校验，NAT Webhook 只匹配本组资源。保留 NAT 自有 Finalizer 更新身份、内部元数据防伪、容量、网关删除和改接保护。Claim 准入由 LB 共享策略负责 |
| [策略](../internal/mapping/policy.go)只有类名与默认模式，[入口](../cmd/controller/main.go)的 controller-user 可为空 | 明确部署身份和 LB 范围。策略选中协作不能证明有人处理请求 |
| [runtime](../internal/controller/runtime.go)无条件 Watches，[reserve](../internal/controller/claim_reserve.go)在 Independent 前 Get，[loop](../internal/controller/mapping_reconcile.go)、[收尾](../internal/controller/claim_finalize.go)、[retire](../internal/controller/gateway_retire.go)有收尾和退出 List | 分离纯独立和需访问 Claim 的部署。协作依赖故障不能卡住基本调谐和可证明安全的设备删除 |
| [endpoint](../internal/controller/endpoint.go)同一键用于共享、模式、偏差、UnsafeEndpoints 和跨任期风险 | 统一改用新端点键，保留 `*` 和旧轮次范围未知时的阻塞。切换前核清旧风险，运行时遇到格式未知的持久键按范围不明处理，禁止静默失配 |
| [reserve](../internal/controller/claim_reserve.go)整值比较 spec，renew 信任本地 Invalidated。状态路径只得到布尔保护结果 | 按字段核对指针值、申请者、目标和请求。重发前直读当前失效回执。区分配置、准入、拒绝、未知、明确失效和等待删除 |
| [收尾](../internal/controller/claim_finalize.go)按网关注解和 Finalizer 过滤，写 released 注解后先删，允许上一代回执 | 保留写入任期及两步 Release。独立发现已交接 Claim，先移除 Finalizer，后按原 UID 和新版本删除。取消删除确认注解和上一代特例 |

继续使用 [C4/C5](c4-c5-design.md) 的 Lease、单写串行段、每申请 Secret、启动及删除标记、版本屏障与完整设备证据。默认命令未开放网关写入，`Options.writeGateway/writeGateways` 仅供隔离入口。接入 Claim 不增加设备写授权，不改变插件和公网能力。

## 部署与依赖

### Go API

LB 的 08623d9 尚无本地可见的远端引用。为保持单仓独立构建，先用 controller-runtime 客户端注册一个内部消费类型，仅映射该版本的固定 spec 和公开回执。主资源更新须以新鲜读取的 UID 和版本为条件，保留原元数据，status 子资源由 LB 独占。使用 LB 原始安装材料做隔离契约测试，清单路径由测试入口提供，缺失时明确失败。纯独立测试无需 LB。待模块可独立获取后可直接换用 `github.com/c1emon/incus-lb-controller/api/v1alpha1`，不提交本地 replace 或复制 LB 安装材料。

首次创建 Explicit Claim 必须提供 `incus-lb.clemon.icu/unstarted: v1`。LB 初始化后单向移除此键，NAT 更新任期、重新 Reserve、提前 Release 和移除 Finalizer 时一律保留直读时的存在性和值，冲突后重读，禁止补发。此键不能作为确认依据。status.protection、release 和 pendingOperations 只供 LB 内部恢复，不能替代公开回执。切换或回退也要用在用版本清空旧 Explicit 责任，不补注解迁移。

### 身份与负责方

复用 `--controller-user`，协作部署要求非空且与客户端的实际 ServiceAccount 用户名、准入及绑定完全一致。主备共用，任期另计。集群外 kubeconfig 同样须使用获授权身份。首次启用协作时，NAT 在写入快照前调用 SelfSubjectReview，核实实际用户名。核验失败或用户名不符时保留原快照。API Server 通过 `request.userInfo.username` 强制验证。拒绝写入要报告，不能尝试改用管理员。切换账号、控制器命名空间或前缀之前先用原身份完成交接。

管理员先配置 LB 的共享策略、Deny Binding 和独占 `ext-nat-` 前缀。变更账号须同步更新补丁的消费者列表、NAT 身份判断和 RBAC subjects。先检查策略编译和 Binding，再用已有主资源权限的测试身份 dry-run 普通申请和冒用保留前缀，确认实际由该策略拒绝越权。无权限用户的 Forbidden 不能证明准入生效。之后才授予 NAT 主资源 get/list/watch/create/update/delete。Chart 和独立授权示例均不授予 patch。启动调谐前再以实际身份复核允许、跨消费者拒绝及状态写入拒绝。NAT 不管理共享策略或 CRD，无 status 写、deletecollection 权限。示例中的第二个消费者无需一并授权。准入只检查前缀，完整摘要和 NAT 内部标记仍由 NAT 核实。集群读取可见其他消费者，路由和清理先过滤归属，不能信任任意对象的网关注解。

在原 `policy.yaml` 增加以下静态清单，与模式规则一起严格解析、整体提交到[现有快照](../internal/controller/policy_snapshot.go)。示例是当前格式，旧版本会拒绝新字段。

```yaml
vipReservation:
  byClass:
    incus-lb.clemon.icu/ovn: Cooperative
  deployments:
    - class: incus-lb.clemon.icu/ovn
      allowedVIPCIDRs: ["192.0.2.0/24"]
      watchNamespaces: ["git"]
```

一项代表一个 LB 部署，副本不重复列入。按类名精确相等、规范化 IP 属于任一 CIDR、**目标 Service** 所在 Namespace 在范围内取交集，按部署计数。显式 `watchNamespaces: []` 表示 LB 的全集群范围，要求管理员明确填写，避免遗漏误放宽。CIDR 必填且合法，拒绝 IPv4 映射 IPv6 和带 zone 的 VIP。同类多个部署还应按 LB 约定分别检查 CIDR 和业务 Namespace 不重叠。网关的目标网段授权与 LB 管辖范围分别判断。

保持原来的精确类名优先、默认规则次之。当前消费者只允许上述类名，无类名或其他类选中 Cooperative 也不能代填或回退。创建、共享新增、重新确认及开放前以当前快照重核，缺少唯一负责方则停止并给出配置诊断。解析失败沿用原快照和新增限制。范围漂移不等于撤权或释放，保留原责任，按原目标继续安全撤销、交接和等待原 LB 恢复。删除唯一模式规则仍按已提交策略撤权。

### 纯独立、混合及退出

使用部署参数 `--claim-access` 显式控制是否接入 API，默认关闭。它只决定是否运行依赖，端点模式仍由策略决定。把“部署可否撤掉 Claim 权限”和“某个端点能否切换模式”分开。无需动态注册中心。

| 条件 | 调谐行为 |
| --- | --- |
| 新装纯独立或已完成退出，开关关闭 | 不创建 Claim informer，不做该资源的探测、Get、List、Watch、写入或 RBAC 检查。仍检查授权、全局 Secret、端点风险、网关动作及冲突，Retire 只省略 Claim 部分 |
| 任一规则含 Cooperative、混合部署或仍在交接 | 先启用访问。恢复并同步自有 Claim 后才允许依赖它的写入。Independent 也须排除同端点旧协作责任，包括只有 Claim、已无 Secret 的情况。其他消费者的独立 Claim 不计入 NAT 引用 |
| 策略改为全独立，旧保护未清 | 保留开关、身份、监听及授权。已接纳的合法旧入口按原模式核对。切换本身不拆旧入口，同端点禁止新建、Restore 和扩大暴露。管理员提前落实独立预留，撤回旧声明，清理并删完旧 Claim 后该端点自动重算 |
| 依赖未开却发现协作配置或遗留证据，或 API、权限、同步异常 | 报告配置或依赖错误。不能确认无旧保护的端点禁止开放、复用和交接，保留既有责任，继续可证安全的撤销。恢复原开关和授权再接续。禁止用 API 缺失选择模式 |

仅查看当前策略与 Secret 会遗漏已交接的 Release。由安装步骤在新装或核清旧协议后一次性初始化现有策略快照的私有字段 `claimRequester`，值为显式 `none` 或受信 SA 用户名。初始化只创建或按已核实的旧快照版本更新一次，不能由 GitOps 持续覆盖。只有明确的 `none`、无协作策略且无遗留协作责任，才允许关闭访问后按纯独立工作。

在首次允许协作写入前，用快照原 UID 和版本登记 requester 并回读。`Store.sync` 替换策略时保留该字段，`Current` 和写前复核同时检查标记及快照版本。切主直读快照、全量记录与未决创建。身份冲突、快照丢失或字段损坏必须阻止新开放，不能从源策略自动重建为 `none`。管理员核实后恢复原历史。

撤销访问前，保持原身份与权限，核实已提交及待生效策略均无协作、无协作记录、可能迟到的写入或会影响协作端点的风险。完整直读确认自有 Claim 已全部完成收尾（含无 Finalizer 待删项）。在当前任期串行复核记录和快照版本，条件写回 `none` 并回读，才能关闭开关并撤权。并发重新启用须先恢复身份标记。只有存在对应独立记录且目标明确的端点风险可留给独立模式继续处理，仍禁止该端点复用。未知范围、无对应记录或历史任期未决风险继续阻止撤权。该字段只记录依赖，不是逐份释放收据。交接后强删 Claim 或删除并重建 CRD 可能丢失唯一依据，须停止复用并人工核清，无法仅靠空列表识别此类破坏。

即使没有映射日志，网关级风险也通过 NATGateway 的 status.claimDrainBlocked 保留至同版本完整无风险观察，未落盘的本任期观察同样参与撤权判断。责任日志单独保存有界的风险目标集合，按原有设备版本门槛核清，避免网关索引先清空后丢失归属。集合超过明细上限时按范围未知处理。

**监听与进度。** 借鉴 LB 的 `claim_watch.go`，启用时单独启动可重试的 List/Watch，独立于 [Setup](../internal/controller/runtime.go) 的基础缓存同步和 webhook 就绪检查。首次同步、切主、重连及定时巡检触发全局核对，状态或元数据变化也入队。自有事件唤醒相关网关及全局收尾，可先沿用广播。事件只是提示，写前用 APIReader 直读。不能把 NoMatch、资源路由 404、Forbidden、超时或缓存空集解释为按名不存在。无法区分时直列核实。只在成功同步且事实可核实时允许相关新增。监听失效时仍按原记录直读，核实 Invalidated 后登记并撤销。单份 Claim 的任期、待释放标记或 Release 更新失败只阻塞相关端点，保留原记录并重读。写入者任期或 Secret 版本无法核实时仍终止本轮。

每轮[失效扫描](../internal/controller/claim_refresh.go)对同名 Claim 共用一次不可变的直读结果，读取失败也只影响本轮。逐项核对责任身份并持久化，任期接管只尝试一次。结果不跨轮次复用，开放、换号、释放和删除仍分别直读。状态、权限及接管核实不依赖写入响应。

复用 [process](../internal/controller/reconcile.go) 中当前会提前返回的空 Batch，在恢复记录、核实任期后执行已交接 Release 的全局收尾并定时重排。即使没有网关和业务对象也要触发。该路径不发设备操作，不创建新保留，不因 `purpose` 指向的网关被删除或未在设备写入白名单就跳过。自有孤立 Reserve 或标记不全的对象只阻塞并告警，不能凭空清单推断可释放。

## 端点与回执

1. 以规范化 VIP、大写协议和十进制 Service port 为输入，沿用 SHA-256 前 28 字节小写十六进制。统一经 `endpointName` 生成 `ext-nat-` 键，覆盖 `deviationTarget`、`affectsEndpoint`、`trackUnsafe`、`unresolvedEndpoint`、`share/mode/handoff`、保护和收尾。不得用公网端口替换目标端口。原 `vipr-` 键不做自动转换。NAT 按端点聚合，Incus 当前按整址互斥。
2. 保留 [start](../internal/controller/mapping_start.go) 的 Finalizer、Secret UID、启动绑定与容量检查。[记录](../internal/controller/journal.go)保存原 Service 引用、UID、类名、端点、模式、请求 ID、Claim UID 和代次，补记 requester 与本轮最初提交时的 generation。遵循 LB `openspec/changes/refactor-vip-protection-state-model/specs/vip-reservation-claims/spec.md`，仅删除引起的代次变化不改变原始请求代次。测试 A@1、B@2、A@3 不串用旧证据。协作记录缺乏必要身份不能推断或补认。先写 Reserve ID 和 Creating，再创建带专用 Finalizer、任期和网关线索的 Claim。创建响应未知时同名直读核对原请求及创建上下文。明确拒绝可按原 ID 重试，超时或一次空读不能清除 Creating 或另发新 ID。
3. 拆开固定目标、请求身份、状态回执、操作许可四层判断。先判 `serviceRef != nil`，逐值比较 namespace/name/UID、VIP、协议、端口、原类、requester、`requireAllocated=true` 和 `releasePolicy=Explicit`。再核对名称、非空 UID、意图、非空 ID、当前代次与记录。不同指针指向相同值应通过。所有肯定回执都必须匹配当前 status ID、observedGeneration 和结果。对象因删除改变代次时只可在核实同一 UID、目标与请求后推进记录，再等本代回执。不得将 spec 写入关联中的代次增量当成状态豁免。
4. 新增和重建要求未删除、唯一正确 Finalizer、本任期已接管、无待释放或未决换号，且当前 Reserve 得到 Reserved。与原 Service、策略、设备判断一起在 [submit](../internal/controller/mapping_submit.go) 登记前和发送前复查。已接纳入口只读核对允许误删中的当前有效 Reserved。无后端仍可确认，三个 VIP 进度字段、ingress 或旧成功不能替代回执。没有 TTL。
5. Pending 等待，Rejected 报告拒绝，Unknown 或不可读保留责任并停止新增和成功核对。四种 Unknown reason 只作诊断。[状态投影](../internal/controller/mapping_status.go)对获授权条目输出有限原因，不透传 LB message、其他申请详情或内部记录。明确失效或撤权优先，不能被网关失联和旧成功覆盖。

### 失效与新一轮 Reserve

按当前 Claim UID、请求 ID 和原始提交代次查遍全局 inventory，核实同一目标与代次。沿用 refresh 将 Invalidated 和 Cleaning 持久化到所有依赖记录。部分失败时由已落盘标记继续传播，阻止旧确认复用，唤醒各网关更新诊断并按原身份撤销。保留未决、偏差和迟到操作，其他端点独立推进。跨网关最后一项退出前不能换号。

同一端点同时失效和缩减时，每个网关从仍有需求且已撤净的原引用中按 mappingId 字节序选一条承接，先交接其余引用。对端尚在清理、暂时缺少 check 结果时，不能仅凭规划暂未选中就认定需求消失。其他网关仍有责任时，承接方在自己的 Secret 记录 `WaitingRenewal: true`。优先保留已等待的承接方，迟到写导致多方等待时按 mappingId 字节序确定先后。

[续约需求与选举](../internal/controller/claim_renewal.go)只确定本轮引用应等待、退出或承接续约。离线撤单不参加选举。其余引用退出后，[交接决策](../internal/controller/claim_release.go)重新核对端点责任，仍有共享方时只允许等待或交接。最后一项须先排除迟到的 Join，再直读 Claim 决定续约、释放或完成清理。执行续约时再次直读并复核本轮写入条件，未取得当前 Invalidated 不换号。

跨网关交出仍有需求的引用前，直读承接方的 NATMapping，核实原 UID、启动绑定、目标和未删除状态。即使申请代次未变，也按当前网关、Service 和策略重新解析，确认仍有对应协作入口。无法核实时保留本地引用。跨 Secret 交接须在所选承接记录上写入并回读唯一交接值。最终由承接网关重新核实本轮需求和所有保护条件，等待标记本身不授权换号。

**续约记录。** 仅已绑定、明确失效并已撤净的协作引用可写入 `WaitingRenewal`，值为假时省略。换号绑定或责任退出后该标记消失。声明来源提示另存于映射 Secret 注解，不影响[日志恢复](m4a5.md#映射日志与端点证据)和 Claim 交接。

最后一份旧风险已核清、仍有合法协作需求且无模式切换时，直读同一未删除 Reserve，核对当前 Invalidated、ID 和代次，再持久化唯一 RenewID。写前重核相同条件、任期、需求和无待释放，用原资源版本只改 ID。冲突或超时先回读。已提交就绑定新代次并等待新 Reserved，未提交仅在前提仍成立时沿用 RenewID。Unknown、迟到失效或单独的本地失效位不能授权换号。若与删除或撤回交错，先核清换号结果或用条件写排除旧写，再按实际请求交接 Release。已进入 Release 不可回转。

## 最后引用与删除恢复

**交接前**沿用 [设备清理判据](lifecycle.md#清理完成判据)和 [交接](../internal/controller/claim_release.go)。跨网关检查相同保护、Secret 版本、所有能开放或恢复的声明、未决操作、错误转发、最新与前次负面观察、旧任期及未落盘风险。只有其他同一保护的可靠记录仍承担责任时，单项可退出而不 Release。仅等待新申请不计入旧责任。未写过设备且无在途风险的项不等待网关恢复。首次 Reserve 未确认也要显式释放，除非能证明从未创建且不会迟到。

**共享新增的迟到写。** 跨 Secret 共享前先在接收方按原版本登记 Join，值为端点名称和本次唯一标识。该标记没有开放或承接权限。复核后按登记所得版本写入实际引用并同步清除 Join。最后一项退出或换号前，先条件清除该端点遗留的 Join 并复核全量记录。迟到的引用写入将发生版本冲突。若引用先成功，清除操作会冲突，重读后按共享责任处理。

**共享退出也要防迟到写。** A、B 分属两个 Secret 时，A 的退出更新可能超时，下一轮仍看到 A，于是也从 B 移除引用。两次写入分别使用不同资源版本，可能同时成功。跨 Secret 退出前选定一份同保护承接记录，按其原 UID 和版本写入本次唯一交接值并回读，迫使旧版本的迟到退出冲突。复核双方版本及全局责任后，才按退出方原版本移除该条目。任一步不明就重新读取并判断，不移植旧决定。同一 Secret 使用原有单对象条件更新。

**无设备请求的撤单。** 在本地登记清理后、管理探测前，对已证明从未发送设备写入、没有未决操作或关联风险的项，允许在原授权调谐路径完成交接，避免 `c.retry` 提前返回使已撤回的首次申请永远等网关。保留原有任期、PendingRound、全局风险和记录复核，不能排除旧写时继续等待。

**最后一项**在原 Claim 的 `external-nat.clemon.icu/release` 注解保留原 UID、Reserve ID、新 Release ID，沿用 `term` 和 `mapping` 线索。固定目标由不可变 spec 承载。先条件登记、回读，再复核全局责任和任期，原地改 intent 与 ID。只改注解不代表已交接。回读同 UID、完整目标、两轮 ID、代次和 Finalizer 匹配的 Release 后，最后一份 Secret 条目才可退出，NATMapping 按原流程完成删除。交接后由 Claim 独立等待回执，业务申请无需等 LB 上线。

| 中断或异常 | 接续动作 |
| --- | --- |
| 标记或 Release 响应丢失、切主 | 新主任期按原版本条件接续，不得覆盖标记。仍为 Reserve 则重核后用同一个释放 ID 提交，已为 Release 仅等待。Release 的 ID 永不再换 |
| Released 前后重启、原网关或业务申请已消失 | 启用访问时由全局巡检处理，脱离 `cycle.exit` 的单网关观察及 Finalizer 过滤。仅处理可验证的已交接 Release，不代替设备撤净。仍检查全局记录、受影响风险和写入任期。Retire 只等待归属本方且关联该网关的责任 |
| 正常 Released | 直读自有对象，核对不可变目标、规范名称、requester、交接标记中的 UID 和两轮请求、当前 Release 和本代 Released。按 UID 与 resourceVersion 仅移除自己的 Finalizer。再次核实，非删除中才按原 UID 和**移除后的最新版本**默认或 Background 删除 |
| 已移除 Finalizer，删除尚未发出 | 同样发现、核实身份和本轮回执，仅补删。不重新添加标记，不从缺少 Finalizer 推断成功。已在删除流程则等待消失 |
| 提前误删 | 禁止新增或重新 Reserve。已接纳项继续原责任，无风险等待项退出旧引用。可在 Terminating 原对象上请求 Release。代次变化等待 LB 当前代次确认，移除 Finalizer 后沿用原删除请求 |
| 删除冲突、响应丢失、同名后继 | 重读并重新核实。已确认释放且进入删除收尾的原 UID 消失即结束原操作，绝不对新 UID 续写。此前缺失、目标冲突、交接标记损坏或无有效回执一律保留阻塞并告警 |

删除 `releasedKey/ack/deletingConfirmed` 及 `observedGeneration+1` 特例。原 `mark` 的“NotFound 也成功”不能直接用作继续 Delete 的依据。用新对象回读，防止复用 Go 接收对象残留的可选字段。LB 在本轮 Released 持久化后即可按其他约束允许 B 接管。NAT 复用同名对象或切换该端点模式须等旧对象消失。Release 后若新发现设备风险，阻断 NAT 复用并告警隔离，不能撤回 Release。

## 切换与待协调

全新安装直接安装配套组件。单独升级 NAT 只处理本消费者的旧责任。若 LB 同时升级或回退旧测试协议，按 LB `docs/claims.md` 由其管理员协调所有共享方停新、清空普通和其他消费者在内的全部旧 Claim，完成 Service 退出并停止旧写。独立排除迟到及回滚风险后逐部署和网络执行 LB 只读预检 `--check-cutover --writers-settled`，失败或证据不全禁止切换。NAT 不执行该预检，也不访问 Incus。

1. 停止新增旧协作。在原身份和权限下核清旧 VIPReservation、映射、所有未决、误指及设备风险，按旧协议释放并核验。禁止用删除 CRD、空列表或同名后继替代证明。
2. 原 LB 完成 Service 退出、绑定及旧归属清理。备妥新类名的 Service 声明、分族地址注解、入口标签及策略。
3. 禁止混跑。安装 LB 的新 CRD、Claim 与 Service 两套准入及 Deny Binding、LB 控制器，按新类名重建 Service，核实新 UID 与正式分配。验证准入后授权消费者。部署新版 NAT，按新 UID 重新申请并取得当前确认，才可开放。无双读、双写、自动迁移或旧协议回退。回退也须先在当前版本完成清理再换回原声明。

**初始化前误删。** LB 08623d9 的 claim_init.go 在初始化前遇删除会报告历史未知，即使转 Release 也可能停在 ReleaseHistoryUnknown。N10 与 N13 叠加时验证 NAT 正常交接并持续等待，禁止自行移除注解或 Finalizer。自动恢复条件待 LB 确认。

**待协调事项。** 未发现必须修改双方协议的冲突。当前消费者不处理默认类，无需拓宽准入。

| 时间 | 双方需落实的输入 | 暂缺时的边界 |
| --- | --- | --- |
| 确定构建依赖前 | LB API 可获取的模块版本及同版 CRD、准入和测试清单来源 | 临时工作区可做本地联调，不作为独立构建证据。使用上述内部消费类型 |
| 实际 LB 接入前 | LB 标明支持显式 Reserve、误删后本代回执、Invalidated、Release 和重启恢复的提交及验证范围 | 仅验证模拟状态和准入，不判 N20 通过 |
| 隔离部署前 | 统一 NAT ServiceAccount、授权前缀与 Finalizer，核对唯一负责 LB 的类名、VIP CIDR 和业务 Namespace。确认 A、B、旧流和新连接的观测方法 | 未落实身份和范围不发申请，不能区分流量归属不判 M3 通过 |

**证据边界。** M3 的 A、B 应由同一负责 LB 判断。不同集群共用网络不承诺跨集群原子接管。现有 NAT 清理判据不等待存量连接消失，M3 分别验证新 TCP 流量与既有连接，不能将新连接成功或空 PF 规则当成存量连接已消失的证明。按[验收第 145 项](acceptance.md#接入验证与端点复用)检查旧流，任何原属于 A 的流量进入 B 都判失败，证据不足不通过。需要消除存量连接风险时再与网关方协调，当前不扩大设备合同。
