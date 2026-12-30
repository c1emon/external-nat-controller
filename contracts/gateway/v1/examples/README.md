# Gateway API v1 共用场景

[Gateway API v1（Stable）](../../../../docs/gateway-api.md)与本目录一起维护。前 3 项为 M1 必验。后续按里程碑选用，预览设备未实现的操作不视为通过。JSON 记录目标交互，不要求设备返回固定时间或具体版本号。

各场景独立。未显式演示能力发现时，默认已通过接入验证，兼容性为 Full，具有读写权限。示例私网 IPv4 已由本地管理员授权，拒绝场景排除第二端口。IPv6 文档地址仅占位，实测换成合规地址。首次 observe 可从已有声明开始。request.path 相对于接入根路径，response.body 为线上 JSON。event 是测试条件，discardResponse 表示客户端丢弃回执，responseHeaders 为响应头。409 探针仅作设备侧对照，正常客户端先重查。版本整体映射到现场值，校验跨步骤相等关系与变化顺序。

**定版基线。** v1 保留 v1-d2 的全部 JSON 场景和步骤。以下为修订历史。

**v1-d2 对照。** M1 三组 JSON 沿用勘误后的内容。新增预检关联和不兼容复查，更新仅清理时的写入退避。退避由测试环境注入，不要求插件主动限流。示例中的版本与兼容等级只用于该场景，P1 仍为 Unsupported，不得用默认前提放开实际接入。

**v1-d1 删除回执勘误。** 相对初版 `42d4ef6`，仅修正 lost-response 中第二次删除的 `effects`。该 ID 已不存在，插件推进版本并核实撤净，未再次登记禁开或移除声明。线上 `apiVersion` 仍为 `v1`。P1 的历史记录保留原基线，双方对照时注明所用提交。

测试分开验证正常客户端和设备探针。预检拒绝后客户端不发 Create，直接提交只用于验证设备拒绝。丢弃回执后客户端仅凭原意图和后续 observe 核实接纳及原提交时间，旧请求探针由测试单独发送。样例中的 `m-a` 等是占位身份，实际版本可以跳号，同一事务分配的逻辑版本和实际版本可以相等。

- [create-delete](create-delete.json)　静态创建、读回与按 ID 撤销
- [local-denial](local-denial.json)　合法但本地未授权的目标不占位
- [lost-response](lost-response.json)　丢回执后重读，旧请求探针被拒，成功版本和提交时间不变
- [static-tcp-udp](static-tcp-udp.json)　M4A.1 的 IPv4 静态单入口组合均已启用，两个额度均至少为 2。TCP、UDP 共用 56301，额外 UDP 竞争为设备探针。先撤 UDP，TCP 身份和提交不变，再撤 TCP。仅公布 TCP 的设备不发送 UDP 候选。
- [static-dual-stack](static-dual-stack.json)　M4A.2 的 IPv4 私网和 IPv6 ULA 均已显式授权。两族同时查询时仅 IPv6 为 Unknown，单独复查恢复后创建四条静态 DNAT。先撤 IPv6，按原 ID 和新版本重新申请，再撤 IPv4，最后撤净。每族各协议只需单入口，两项额度均至少为 4。
- [ipv6-firewall](ipv6-firewall.json)　IPv6 Direct 的地址和端口等于目标，TCP 与 UDP 独立撤销。invalidCandidates 是本地拒绝样本，不能放入线上请求。
- [ipv6-mode-switch](ipv6-mode-switch.json)　DNAT 与 Firewall 双向切换。部分观察不能证明已撤净，重建前重新检查。两组样例只作离线回放，禁止向样例中的全球单播地址发送探针。
- [static-multiple-entries](static-multiple-entries.json)　仅 Combined。设备探针故意提交占用同一外部三元组的 m-0 和 m-1，两者先被排除。其余五项逆序提交，回执按 ID 关联。逻辑额度 4、实际额度 3，m-d 等待，m-e 未接纳。撤 m-c 后独立重算，m-d 首次开放，再单独撤 m-d，保留 m-a 和 m-b 的版本和成功时间，最后撤净。
- [static-sharing-profiles](static-sharing-profiles.json)　IPv4 TCP 仅 Addresses，IPv4 UDP 仅 Ports。IPv6 TCP 同时声明两项，保留已生效的同址双端口，拒绝混合扩展。IPv6 UDP 默认单入口。设备探针同时验证已占用的外部三元组不能复用。两种纯共享各撤一项再撤净。上述冲突探针只验证设备仲裁，正常 Controller 先排除业务冲突。
- [discovery](discovery.json)　授权接口枚举和按族过滤，不暴露排除项
- [dynamic-follow](dynamic-follow.json)　IPv6 Dynamic 仅启用 Addresses。零地址接纳，离线首次开放。同址快速重拨，未撤的原入口复核匹配后保持版本和成功时间。实际上限从 1 调至 2 后两址并存。已稳定的第一地址退出并撤净，1 秒后同址复核恢复，换实际版本和成功时间。第二地址始终保留原版本和成功时间。
- [dynamic-ipv4-ambiguity](dynamic-ipv4-ambiguity.json)　同一条完整本地授权允许专用私网地址 A、B。可信采样确认两址同时合规后立即撤销 A，核清后声明仍为 Active，原因为 AddressAmbiguous，无实际入口和 waiting。仅剩 A 后从零等待默认 60 秒，期间原因为 Stabilizing。满期复核后以新 endpointVersion 和 appliedAt 开放 A，mappingVersion 和 baseRevision 保持不变。事件和时间只用于离线回放。
- [autonomous-retry](autonomous-retry.json)　普通失败核清后插件独立重试，同一逻辑版本
- [stopped-restore](stopped-restore.json)　错误目标撤净后仍可追溯，显式 Restore
- [stopped-resume](stopped-resume.json)　最后一条删除后网关事件独立存在
- [separate-repair](separate-repair.json)　撤销不补开其他缺失项，随后独立修复
- [orphan-filter](orphan-filter.json)　无 ID 异常限制相关范围，撤净后可回收
- [incident-save-failure](incident-save-failure.json)　本地保护登记失败不得报完整
- [emergency-restore](emergency-restore.json)　紧急停用开关解除后仍停止
- [cleanup-backoff](cleanup-backoff.json)　CleanupOnly 下按 ID 纯删除，Write 退避期间仍能读，期满重查后再决策
- [partial-batch](partial-batch.json)　保留已知结果，批内未执行项明确标记
- [apply-versions](apply-versions.json)　同批只有 Accepted 关联新逻辑版本，Failed 保留已核实的旧版本，Unknown 无可确认版本时返回 null
- [check-association](check-association.json)　按 ID 识别乱序预检结果，m-a 和 m-c 允许，m-b 拒绝
- [unsupported](unsupported.json)　只复查 capabilities，缺少退避范围时按 All 等待，升级后重新识别为 CleanupOnly

## 客户端反例

从上述正常交互派生，仅在替身中改动响应，不要求插件产生畸形回执。

| 基础样例 | 改动 | 客户端预期 |
| --- | --- | --- |
| check-association | 将结果中 m-c 的 ID 改为 m-b，保留 Allow | m-b 结论冲突、m-c 缺失，两者均为 Unknown，m-a 仍为 Allow |
| check-association | 删除一项的 mappingId 字段，无法定位异常 | 整批 Unknown，不按位置推断 |
| apply-versions | 分别让 Failed 或 Unknown 携带大于 expectedRevision 的版本 | 报告协议异常，该项按 Unknown 处理，不采信新版本。保留其他结果和已知风险 |
| cleanup-backoff | 将 capabilities 中的 permissions 改为 `["Read"]` | 允许读取，不发出第一次纯删除，保留清理责任。后续写入退避步骤不执行 |
| cleanup-backoff | 将 error.retryScope 改为 All、未知值或移除该字段 | 有效 Retry-After 内连 status 也不能查询。期满先重读，不能直接重发删除 |

旧失效交接由 dynamic-follow 取代，旧客户端重试由 autonomous-retry 取代。OPNsense 0.3.0 的原输入仍只用于复现实验。
