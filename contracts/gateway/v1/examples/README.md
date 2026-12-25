# Gateway API v1 共用场景

[协议 v1-d1](../../../../docs/gateway-api.md)与本目录一起维护。前 3 项为 M1 必验。后续按里程碑选用，预览设备未实现的操作不视为通过。这里的 JSON 是目标交互记录，不是历史抓包，也不要求设备返回固定时间或具体版本号。

各场景独立，默认已通过接入验证，具有读写权限，示例私网 IPv4 已由本地管理员授权，拒绝场景排除第二端口。IPv6 文档地址仅占位，实测换成合规地址。首次 observe 可从已有声明开始。request.path 相对于接入根路径，response.body 为线上 JSON。event 是测试条件，discardResponse 表示客户端丢弃回执，responseHeaders 为响应头。409 探针仅作设备侧对照，正常客户端先重查。版本整体映射到现场值，校验跨步骤相等关系与变化顺序。

**v1-d1 删除回执勘误。** 相对初版 `42d4ef6`，仅修正 lost-response 中第二次删除的 `effects`。该 ID 已不存在，插件推进版本并核实撤净，未再次登记禁开或移除声明。线上 `apiVersion` 仍为 `v1`。P1 的历史记录保留原基线，双方对照时注明所用提交。

测试分开验证正常客户端和设备探针。预检拒绝后客户端不发 Create，直接提交只用于验证设备拒绝。丢弃回执后客户端仅凭原意图和后续 observe 核实接纳及原提交时间，旧请求探针由测试单独发送。样例中的 `m-a` 等是占位身份，实际版本可以跳号，同一事务分配的逻辑版本和实际版本可以相等。

- [create-delete](create-delete.json)　静态创建、读回与按 ID 撤销
- [local-denial](local-denial.json)　合法但本地未授权的目标不占位
- [lost-response](lost-response.json)　丢回执后重读，旧请求探针被拒，成功版本和提交时间不变
- [discovery](discovery.json)　授权接口枚举和按族过滤，不暴露排除项
- [dynamic-follow](dynamic-follow.json)　零地址接纳、离线首次开放、多址、旧址退出与同址重现
- [autonomous-retry](autonomous-retry.json)　普通失败核清后插件独立重试，同一逻辑版本
- [stopped-restore](stopped-restore.json)　错误目标撤净后仍可追溯，显式 Restore
- [stopped-resume](stopped-resume.json)　最后一条删除后网关事件独立存在
- [separate-repair](separate-repair.json)　撤销不补开其他缺失项，随后独立修复
- [orphan-filter](orphan-filter.json)　无 ID 异常限制相关范围，撤净后可回收
- [incident-save-failure](incident-save-failure.json)　本地保护登记失败不得报完整
- [emergency-restore](emergency-restore.json)　紧急停用开关解除后仍停止
- [cleanup-backoff](cleanup-backoff.json)　只清理兼容和标准退避
- [partial-batch](partial-batch.json)　保留已知结果，批内未执行项明确标记

旧失效交接由 dynamic-follow 取代，旧客户端重试由 autonomous-retry 取代。OPNsense 0.3.0 的原输入仍只用于复现实验。
