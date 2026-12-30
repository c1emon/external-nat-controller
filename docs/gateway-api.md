# Gateway API v1

**Stable · 2026-12-30 定版**。本文规定 Controller 与网关插件的协议语义，[共用 JSON 样例](../contracts/gateway/v1/examples/README.md)记录交互并由契约测试直接读取。设备绑定见 [OPNsense](opnsense.md)，业务条件见[调谐设计](gateway-adapter-design.md)。

v1 沿用 [Controller 1.0.0 的 v1-d2 基线](https://github.com/c1emon/external-nat-controller/blob/5fb8a39412626fa5ed3ec922ef346df73abb683c/docs/gateway-api.md)和 [OPNsense 插件 1.0.0](https://github.com/c1emon/opnsense-external-nat/tree/a03864849102a6064b8d4df675a607c3b880a442) 的线上行为。路径、`apiVersion: "v1"`、字段和交互语义不变。两端无需为定版升级或迁移数据。历史记录中的 v1-d1、v1-d2 仅标识文档修订，不参与协商，也不写入网关持久版本 `revision`。早期 0.x 实验包不据此获得完整 v1 支持。

## 版本演进

- Controller 和插件独立发布。新配对仍须核实[兼容等级、能力与授权](#兼容性与操作范围)，在发行说明中记录实际配对、共同采用的契约提交和验证范围。协议稳定不代表所有平台或组合均已实测。
- v1 可勘误、增加旧客户端可忽略的响应字段或按能力启用可选功能。旧端拒绝未知请求字段，客户端只有在确认对端支持后才能发送新增字段。无法确认时沿用原有交互，依赖新能力的操作保持阻塞。
- 删除既有字段、不兼容地改变类型、必填条件、写入效果、幂等或恢复语义须采用新主版本（如 v2）。不得在 v1 中重新解释历史请求或回执。
- 双方先协调协议变更，再同步本文、样例和相关测试。后续勘误通过 Git 提交追踪，不引入新的线上修订号。

## 传输和共同字段

平台接入配置确定 HTTPS API 根路径和原生认证，以下为相对操作名。验证证书和服务端身份，不向重定向目标转发凭据。GET 无请求体，POST 为 UTF-8 JSON 对象。拒绝重复键、未知请求字段、类型转换和非法身份。响应可增加可选字段，未知枚举、缺必要字段、缺权限、未验证的协议版本均不得作为开放或清理完成的依据。OPNsense 平台版本未列入已测范围时仅作管理提示，仍须核实实际兼容性及能力。改变含义或必填项须协调版本。

| 操作 | 请求 | 返回主体 | 权限 |
| --- | --- | --- | --- |
| GET capabilities | 无 | 兼容性、能力组合、限制 | 读取 |
| GET status | 无 | 变化提示、容量、保护 | 读取 |
| POST interfaces | `{}` 或过滤条件 | 授权接口 IP 快照 | 读取 |
| POST check | 版本、候选声明 | 逐项本地预检 | 读取 |
| GET observe | 无 | 完整声明、实际入口、风险和保护 | 读取 |
| POST apply | 版本、显式增量 | 逐项结果、风险 | 受管写入 |
| POST resume | 版本、事件 ID | 指定网关事件的解除结果 | 受管写入 |

字段默认必填。数组允许为空，除非另有约定。时间为 RFC 3339 带时区字符串，未知时间为 null。插件所有 JSON 响应带 `apiVersion:"v1"` 与 `revision`。读取不授权写入或重放，发现确证违规时同步交接禁开依据，独立执行保护，重新采样或报告受影响范围不完整。

| 字段 | 含义 |
| --- | --- |
| revision | 网关持久版本，非负十进制字符串，无多余前导零。确实不可读时为 null，此时不得提交 |
| expectedRevision | check、apply、resume 必填，持锁后与当前 revision 精确比较。旧版本整批未执行返回 409 |
| baseRevision | 接纳当前逻辑版本所依据的请求版本。与 mappingId、不可变参数、mappingVersion 一起核实丢响应 |
| mappingVersion | 持久接纳 Create、成功 Restore 时分配。更新展示、停止、地址变化、普通修复及幂等调用不换版 |
| endpointVersion | 每次实际新开放尝试前持久分配。换址、撤净后同址重建、迁移设备、失败重试、恢复开放均使用新值。原成功版本的无偏差修复或同址重连后仍匹配的原入口不换版 |
| changeToken | status 和 observe 的不透明变化提示，未知为 null。运行变化、读取完整性、接口候选、冲突或保护变化都须可发现。不作写入前提 |

跨请求合并当前事实先核实同一网关、身份、范围和版本。版本按整数比较，相同也不保证运行未变。发生冲突重读并重算，不直接换版本重发。

两个对象版本复用网关持久递增序列，以十进制字符串传递，允许同一事务中不同对象共用版本。逻辑主键为 `mappingId`，实际入口由该 ID、规范化实际地址及 endpointVersion 区分，无独立入口 ID。删除重建不得重用旧版本。一批可多次推进 revision，授权、声明、容量配置、持久执行结果和保护变化使旧请求失效。无变化查询、幂等创建、统计不推进。删除不存在的 ID 仍推进版本以阻止迟到创建。备份恢复须管理员隔离。

## 发现与预检

- capabilities 返回 `pluginVersion` 和 `platformVersion` 字符串、`compatibility`（Full / CleanupOnly / Unsupported）、`permissions`（Read、Write 子集）、`profiles[]` 和 `limits`。每个 profile 为 `{family,mode,protocol,addressType,multipleExternalEntries}`，精确组合独立，不跨行拼接。多入口数组为 Addresses、Ports、Combined 的子集，空数组仅单入口。IPv6 Firewall Direct 的 `multipleExternalEntries` 必须为空数组。插件公布验证过且本地启用的能力，Controller 不再配置或回传副本。共享限制见[多入口](gateway-adapter-design.md#多入口共享内网端点)。
- limits 为 `{maxMappings,maxEndpoints,maxBatch,maxRequestBytes}`，前两项是网关非负整数上限，后两项是单请求项数及字节正整数上限。check 按候选数、apply 按两个数组合计、接口过滤按查询对数检查。客户端拆批须先处理全局业务冲突，每批重新核实版本。不得用分页缺项或截断清单证明删除。
- status 返回 `{changeToken,health,limits,usage,protection}`。health 为 Ready / Degraded / Unknown，usage 为 `{mappings,endpoints}`，各为非负整数，未知为 null。仅作刷新提示，不代替 observe。
- interfaces 用 `{}` 枚举全部获准入口接口和可查询族，含无映射、无地址的组合。也可传非空去重 `queries:[{interface,family}]`，任一指定组合超出读取授权或不存在统一拒绝 403 LocalDenied，不泄露其他接口。获准且已配置的组合采集失败仍返回 200，相关组合标 Unknown。成功返回 `interfaces[]`，每个组合一项 `{interface,family,state,addresses,reasons,observedAt}`，可另带 displayName 字符串。state 为 Ready（至少一项 Available）、NotReady（确认无可用地址）或 Unknown（读取不可信）。Unknown 不作为空集，旧快照只供标记过期。reasons 为原因码数组，如 LinkDown、NoAddress、NoEligibleAddress、AddressStabilizing、ObservationFailed。
- 地址为 `{address,category,state}`。category 取 GlobalUnicast / Private / Shared / ULA，state 取 Available / Stabilizing。仅列允许披露的可用地址及待稳定候选，不列排除项、设备名或内核字段。可用性只代表地址条件，仍须核实具体映射。Controller 据此规划、显示和核对静态成员，动态声明不附地址快照。查询不启动稳定计时。
- check 请求 `{expectedRevision,candidates:[Mapping]}`，非空，同批 ID 唯一。响应 `results:[{mappingId,decision,reason}]`，Allow / Deny / Unknown，允许时 reason 为 null。仅判断本地授权及支持范围，不占位、不仲裁、不保证提交成功。动态无地址时仍核实逻辑条件和同一授权组的地址范围是否存在可能交集。已知无交集拒绝，资格可证但等待地址允许，授权不可读为 Unknown。apply 再核实。

**发现与选址分开。** `interfaces` 对同一接口、族的获准候选按 IP 去重。某址已满足静态地址条件时可显示 Available，不因动态等待降级。动态候选只在地址本身已稳定时满足动态发现条件，仅有待稳定地址时返回 NotReady 和 AddressStabilizing。接口就绪不保证任何一条动态映射已满足授权、唯一性或恢复后的重新计时要求。示例见[发现](../contracts/gateway/v1/examples/discovery.json)，逐映射规则见[动态地址发现](external-addresses.md#动态地址发现)。

### 兼容性与操作范围

先通过已认证的 `capabilities` 核实兼容性。下表是 Controller 可调用的最大范围，每次调用还须满足相应权限、[退避](#错误与退避)和业务保护条件。权限、能力组合或预检通过都不能扩大兼容范围。仅有 `Read` 权限时，即使是 CleanupOnly 也不得发送纯删除，须保留清理责任。

| compatibility | 读取 | 受管写入 |
| --- | --- | --- |
| Full | capabilities、status、interfaces、check、observe | apply、resume |
| CleanupOnly | 与 Full 相同，包括 POST interfaces 和 POST check | 仅按 ID 纯删除。apply 必须为 `upsert: []` 且 delete 非空。禁止混合提交、Create、Update、Restore 和 resume |
| Unsupported | 仅 capabilities | 全部禁止，包括纯删除 |

收到 `Unsupported` 时告警，停止其他管理请求，按周期重新查询 capabilities。保留已有映射和未决清理责任，不能从失去兼容性推断设备已停止或已撤净。兼容性无法核实时也不得沿用旧许可继续调用其他操作。恢复后按新范围重读，重新检查授权和保护，不重放积压写入。此限制不改变插件的本地保护职责。

### 预检结果关联

成功的 check 响应中，`revision` 必须等于请求的 `expectedRevision`。每个候选 `mappingId` 恰好返回一项结果，不得返回请求外的 ID。按 ID 精确关联，顺序任意。Allow 的 `reason` 为 null，Deny 和 Unknown 必须给出非空原因码。

Controller 先核实响应整体及请求版本，再检查逐项关联。缺项、同一 ID 重复（即使结论相同）、结论冲突或单项内容无效时，将受影响的候选判为 `Unknown`，保留其他可独立核实的结果。对可识别的请求外 ID 报告协议异常并丢弃，不创建候选。无法核实整体响应或界定影响范围时整批按 `Unknown` 处理，例如结果缺少可识别的 ID。禁止按位置补齐或用后一项覆盖前一项。收到 409 时仍须重读重算。

Unknown 既不能放行，也不能当作明确拒绝来排除竞争。仅阻塞受影响的候选及相关竞争，后续 apply 仍须重新授权。见[预检样例](../contracts/gateway/v1/examples/check-association.json)。

## 逻辑声明与实际入口

Mapping 的必填字段如下。可选 `metadata` 只含可选 owner、description（无控制字符的 UTF-8 字符串，分别至多 128、256 字节），不得传凭据。设备不解析 Kubernetes 语义。

| 字段 | 取值 |
| --- | --- |
| mappingId | Controller 生成的 1–128 字节不透明字符串，字符限 ASCII 字母、数字、点、下划线、短横线，区分大小写 |
| family、interface | IPv4 / IPv6，获准的非空逻辑接口标识，不传实际设备名 |
| mode、protocol | DNAT / Firewall，TCP / UDP |
| addressType | DNAT 为 Static 或 Dynamic，Firewall 为 Direct |
| externalAddress | Static 必填具体 IP，Dynamic 必须省略，Direct 必填且等于目标 VIP |
| externalPort、targetPort | JSON 整数 1–65535，Direct 须相同 |
| targetAddress | 目标 VIP。所有地址均为同族主机 IP，不含前缀、名称、作用域，按二进制比较，输出点分 IPv4 或 RFC 5952 IPv6 |

Firewall 仅适用于合规公网 IPv6。除 metadata 外均不可变。静态每 IP 一条声明，动态每个授权业务组合一条声明，允许零到多个实际入口。只有 Controller 可新增逻辑声明。接纳后持续有效，无 TTL、心跳续约或断联撤销。设备管理地址类型、范围、多入口能力、稳定期和巡检参数。既不传设备策略，也不传匹配方式、原生规则或执行命令。

## observe

**Dynamic 的等待和退出。** 按[动态跟随](../contracts/gateway/v1/examples/dynamic-follow.json)和[IPv4 歧义](../contracts/gateway/v1/examples/dynamic-ipv4-ambiguity.json)区分以下事实。沿用 v1 的可扩展原因码，线上请求和观察中的 Dynamic Mapping 均省略 `externalAddress`，不能传空串或 null。

| 当前事实 | 声明及实际结果 |
| --- | --- |
| 合法声明已接纳，接口正常但暂无合规地址 | Active，WaitingForAddress。已接纳不代表已开放 |
| 该映射可信确认有多个合规 IPv4 | 立即撤旧，核清后 Active，AddressAmbiguous。恢复唯一后重新计时 |
| 仅等待稳定 | Active，Stabilizing。以上三类纯等待均不生成占位 endpointVersion 或逐址 waiting |
| IPv6 部分退出或部分等待 | 其他合规入口保持 Active。同次观察可同时列出已尝试的 endpoints 与其他地址的 waiting |
| 确认断链或配置设备改绑 | 受影响的可运行声明 Paused，撤旧并核实。改绑后重新稳定。Stopped 和 Deleting 优先 |
| 续租或重拨，未确认退出且原入口仍匹配 | 保留 endpointVersion 和 appliedAt，不因会话或接口索引变化重等 |
| 确认断链或失址后原址恢复 | 先核清撤销。稳定证据仍有效时，首次可信采样复核通过即可重建，分配新 endpointVersion，成功后记录新 appliedAt |

按[动态地址发现](external-addresses.md#动态地址发现)以逻辑接口、配置设备、族和规范 IP 判断同址。整组换址再换回、设备改绑、重启或稳定证据失效时，受影响地址重新计时。IPv6 部分退出单独处理。IPv4 歧义恢复唯一时，该映射独立重等。恢复前仍须核实当前地址资格、授权及全部开放条件。

以上空集结论以相应范围核清为前提。撤销尚未核清时保留相关入口、版本和风险。采集不可信不证明失址、歧义或撤净。不得据此新增、恢复或释放保护。

返回 `{changeToken,coverage,mappings,risks,protection}`，按共同版本获取完整视图。coverage 含布尔值 declarations、runtime、risks 和 reasons 字符串数组，分别标记声明与提交、运行、在途与可恢复影响的读取范围及限制原因。protection.complete 单独描述保护信息。仅相应范围完整且无相关未决风险时才能解释缺项。部分失败保留已知事实，范围可分时逐项标出 Unknown 或风险，不能界定时扩大到整个受影响范围。

- mappings 每项含 `mapping`（原 Mapping）、`mappingVersion,baseRevision,phase,reasons,endpoints,deviations`。phase 为 Active / Paused / Stopped / Deleting。Active 表示声明已接纳，可以尚无入口，如 WaitingForAddress、Stabilizing、CapacityExceeded、EntryConflict。Paused 暂时禁止开放，条件恢复后可重新核对。Stopped 须显式 Restore，Deleting 只准继续清理。reasons 为原因码数组。空集或暂停都不释放声明占用、逻辑额度或 VIP 责任。
- endpoints 每项为 `{address,category,endpointVersion,commit,runtime,reasons}`，指向当前逻辑版本，地址类别同 interfaces。实际尝试开始前记录版本，不可从接口快照推断新入口。commit 为 `{result,appliedAt}`，result 为 Pending / Succeeded / Failed / Unknown，仅可信成功有时间。runtime 为 `{result,checkedAt}`，result 为 Match / Missing / Mismatch / Unknown，无法核实时不伪造时间。同版修复保持首次提交时间。保留有责任的旧版本直至核清，失败记录可保留至下次尝试。归属、开放结果、清理责任分别判断。
- 已知属于该声明、允许披露且尚未实际尝试的地址受冲突或容量限制时，在同一 mappings 项附 `waiting:[{address,reason}]`，无此类项可省略。未尝试不分配实际版本，不计实际占用，不与 endpoints 重复。未稳定、无地址或无法定位时用声明级原因，不拼接独立查询。见[部分等待](../contracts/gateway/v1/examples/dynamic-follow.json)。
- deviations 每项为 `{address,endpointVersion,protocol,externalPort,targetAddress,targetPort,withdrawal}`，记录可确认的实际条件，未知值用 null，withdrawal 为 Pending / Verified / Unknown。误指 B 时立即停止整个逻辑映射、撤销全部实际入口，保留正确声明 A 和 B 的偏差至 Restore 成功或删除完成。无 ID 的偏差挂在 risks，核清后可回收，不保证历史送达。
- risks 每项为 `{scope,mappingIds,reason,deviations}`，scope 为 Mappings（非空关联 ID 数组）或 Gateway（空数组）。含未核清的在途、持久化、运行及撤销影响。已核清的普通失败不再构成风险。仅本地诊断保留具体原生对象、标签及解析细节。
- protection 为 `{complete,emergencyDisabled,retiring,incidents}`，前三个为布尔值，后两个开关不可读时可为 null 并置 complete=false。事件为 `{eventId,reason,mappingIds}`，eventId 为不可复用字符串，mappingIds 可空且仅供关联。事件原因至少区分 PortViolation 与 IsolationViolation。原生诊断和判定依据保存在设备。端口或隔离严重违规立即持久暂停全网关新增和恢复，独立于声明保存，最后一个 ID 删除后仍可查询。确证违规时，关联的非 Deleting 逻辑映射一律 Stopped，撤销全部实际入口。首次开放中的 Pending 只核清，不能自动恢复。事件持久化失败时保留最后可信声明阶段、可见偏差及禁开风险，status 和 observe 仍列出当前可确认事件及同一事件 ID，置 complete=false。status 为 Degraded，observe 报 Gateway 范围的 SaveFailed，核清前禁止开放或解除。解除开关不重开停止项。

## apply 和 resume

apply 请求 `{expectedRevision,upsert:[{intent,mapping}],delete:[mappingId]}`。两个数组必填，合计至少一项，交叉或重复 ID 整批拒绝。先校验整批及版本，统一持久登记本批删除，再单独撤销并核实，最后处理独立新增。缺席不删除。未知身份或不可变参数不符不得隐式替换。

| intent | 行为 |
| --- | --- |
| Create | 接纳新声明，允许动态零地址。已有相同声明返回 Unchanged，不能恢复停止项或重放失败。网络参数不符优先 IdMismatch |
| Update | 仅替换展示信息，省略保留、空对象清空，不改变授权、阶段或成功时间。其他操作显式传入不同 metadata 拒绝 |
| Restore | 仅由 Controller 复核业务授权和保护后对已核清的 Stopped 映射显式提交。插件重验本地条件。恢复接纳成功产生新逻辑版本并清除原停止和已核清偏差，未接纳则保留。后续普通实际开放失败归新版本。版本校验通过且操作未被保护或执行条件阻断时，对已恢复的相同声明返回 Unchanged、已有逻辑版本和空 effects，不重复开放 |
| Delete | 仅在 delete 数组指定原 ID。先阻止所有开放和恢复，核清迟到写入、声明、运行入口及可恢复残留后才报 Deleted。不能补开其他缺失项 |

返回 `{results,risks}`，每个输入恰好一项 `{mappingId,operation,outcome,reason,mappingVersion,effects}`。operation 同上。outcome 取 Accepted（已持久接纳 Create 或 Restore，实际开放另查）、Unchanged、Updated、Deleted、Rejected（未接纳或明确未执行）、Failed（已确认操作失败）、Unknown（结果未定）。reason 成功无异常为 null，否则给稳定原因码。无可确认关联版本时 mappingVersion 为 null。effects 为已知副作用数组，取 MappingSaved、MetadataSaved、OpeningStarted、CommitSaved、RecoveryBlocked、WithdrawalVerified、DeclarationRemoved、RevisionAdvanced。空数组不证明未执行。统一按 ID 关联，不依赖返回顺序。

**删除回执勘误。** `effects` 仅列本次操作实际发生且已核实的副作用。删除不存在的 ID 仍须持久推进版本，核清后可返回 `Deleted`、`mappingVersion: null`。如[丢响应样例](../contracts/gateway/v1/examples/lost-response.json)中第二次删除，仅报告 `RevisionAdvanced` 和 `WithdrawalVerified`。未登记禁开不报 `RecoveryBlocked`，未移除声明不报 `DeclarationRemoved`。判断清理完成仍须核对完整观察、原身份、迟到请求和相关风险，不能仅看副作用列表。

- 逻辑接纳和实际开放分别核实。只修改展示信息不换逻辑版本。Deleting 禁止改动或恢复。明确禁止恢复、跨版本、身份不明或清理中不得重开。执行者必须在网关内串行协调，排队动作执行前重新核实当前版本、授权和保护。
- 普通拒绝不影响独立操作。排除明确无效申请后仲裁，已有占用独立保留。共享执行异常停止本批后续新增并标 Rejected / ExecutionBlocked，保留已知结果。若声明已持久接纳，实际加载失败仍报 Accepted 并提供原因，结合 observe 判断。已确认无副作用的普通失败由插件独立退避重试，禁止 Controller 发送 Retry。未核清前只核实或撤销。
- 响应丢失先 observe。对照原请求版本、逻辑身份、不可变字段及持久版本，允许插件期间已换址，不能用当前地址或 PF 反推原接纳。旧版请求不会再次执行。查无 ID 仍有迟到风险时以新版本显式删除，核清后再释放。普通查询和缺失修复不改写历史。非本批修复在批次结束后立即独立调度。
- resume 请求 `{expectedRevision,eventId}`，响应 `{eventId,outcome,protection}`，outcome 为 Resolved / Rejected / Unknown。HTTP 200 须回显请求的事件 ID，`revision` 非空且不小于 `expectedRevision`。仅当版本严格推进、`protection.complete=true` 且 `incidents` 中已无指定事件时，才能报告 Resolved。管理员协调、原因及风险核清后仅移除指定事件，不清除停止、紧急禁用或其他事件。回执丢失按事件 ID 重读完整保护。网关管理操作不走 apply。

### apply 回执的逻辑版本

**只有 Accepted 可以关联本次新产生的逻辑版本。** 每项按原请求的 `expectedRevision` 与响应的 `revision` 核对，按整数比较。已有版本不大于 `expectedRevision`，新版本大于 `expectedRevision` 且不大于 `revision`。同批其他操作推进网关版本，不能证明本项已接纳。

| outcome | mappingVersion |
| --- | --- |
| Accepted | 必须为新版本，仅限持久接纳 Create 或 Restore |
| Unchanged、Updated | 必须为已有版本 |
| Deleted、Rejected、Failed、Unknown | 可确认关联时返回已有版本，否则为 null |

已持久接纳后，实际开放失败或结果未定仍返回 Accepted，结合 `reason`、`risks` 和 observe 核实实际入口。确认本次操作失败时返回 Failed。若无法确认是否接纳，返回 Unknown，不得将预分配或推测的新版本写入回执。保留已知副作用和未决风险，先重读核实，不盲目重发。

版本与结论矛盾时，Controller 报告协议异常，将受影响项判为 Unknown，保留其他可独立核实的结果和已知风险。见[混合回执样例](../contracts/gateway/v1/examples/apply-versions.json)。

## 错误与退避

可可靠表达时 HTTP 200 返回逐项结论和风险。其他插件 JSON 错误在共同字段外含 `error` 对象，必填 `code`，可选 `field` 只给字段名，可选 `retryScope` 指定下述退避范围。原生拒绝、非 JSON、响应残缺、超时和失联均须保留未决责任，不据此断言没有副作用。

reason、reasons 和 error.code 是可扩展诊断码，如 TargetMismatch（目标改写）、PortViolation（端口违规）、Unavailable（服务暂不可用）。未知原因保守保留已知结论和限制，不得用于确认成功或撤净。阶段、操作、能力与结果判定仍按已定义枚举解释。

| 范围 | 结果及处置 |
| --- | --- |
| 整批 | 400 InvalidRequest / DuplicateId，401 或 403 认证或授权失败，409 RevisionConflict，413 请求字节数超限。已明确整批未执行才可重新计算 |
| 单项 | InvalidEntry 为网络参数非法，UnsupportedProfile 为合法组合未支持，LocalDenied 为本地拒绝，PolicyUnreadable 为授权未知。IdMismatch、NotFound、EntryConflict、AdminConflict、CapacityExceeded 分别核实身份、占用或额度 |
| 保护或执行 | PendingOperation、RecoveryBlocked、EvidenceIncomplete、VerifyFailed、ExecutionBlocked 保留原因和相应范围。未核清的提交或清理不可自动当作失败重发 |
| 传输 | 429 或 503 等响应带有效 `Retry-After` 时接受非负秒数或 HTTP 日期。仅有 `error.retryScope` 不指定等待时长。缺少有效等待时间仍按常规退避及已有约束处理 |

收到有效 `Retry-After` 时，按 `error.retryScope` 和操作语义确定受限请求，不按 HTTP 方法或触发错误的操作推断。

- `Write` 限制该网关的 apply（含纯删除）和 resume，仍可执行其他获准的读取，包括 POST interfaces 和 POST check。
- `All` 限制该网关全部管理请求，包括 capabilities。字段缺失、值无法识别或无法可靠解析错误体时按 `All` 处理。

按网关和范围持久保存最早可重试时间。每项请求取适用的既有限制、本次响应及常规退避中最晚者。后来的 Write 不能提前解除 All，All 到期后仍须遵守更晚的 Write 截止时间。重启、切主、撤回、resume 不缩短限制。期满先重读核实，不自动重放写入。其他网关和插件本地保护不受影响。首版插件不主动限流。
