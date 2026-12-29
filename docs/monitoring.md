# Controller 监控与排障

## 采集入口

| 入口 | 说明 |
| --- | --- |
| `/healthz` | 进程的健康监听能响应。设备失联、备用角色或准入暂时不可达不会触发存活探针重启 |
| `/readyz` | 缓存、TLS 和准入往返检查，分项见[准入故障处置](operations.md#准入状态和故障处置)。主备均应就绪 |
| `/metrics` | 独立 HTTP 监听。只导出本控制器的指标，不访问设备或 Kubernetes API |

集群内 Chart 默认开放 Pod 的 8081 健康端口和 8080 指标端口，`external-nat-metrics` 为专用 ClusterIP Service。指标端点无认证和 TLS，按集群网络策略将 8080 限制给可信采集器，禁止直接暴露到公网。无需指标时设置 `metrics.enabled=false`，同时关闭监听和 Service。已安装 Prometheus Operator 的集群可启用 `serviceMonitor.enabled=true`。确认 Prometheus 的命名空间和 ServiceMonitor 选择器能发现该对象。未安装监控 CRD 时保持默认关闭。

VM [服务单元](../deploy/vm/external-nat-controller.service)把两个监听限制到本机。主备分别采集 `http://127.0.0.1:8080/metrics`。二进制的 `--metrics-address` 默认值为 `127.0.0.1:8080`，传 `0` 可关闭。关闭指标不影响日志、事件和健康检查。

每个副本只抓取一次，按 Pod 或 VM 独立发现，保留不同的 `instance`。不要轮询负载均衡地址。使用外部采集标签区分环境，同一套控制器共用唯一的 `cluster, namespace, job` 组合。进程只管理一个网关，指标自身不使用网关名、申请名、地址、端口、设备 ID 或错误文本作标签。

## 指标口径

以下名称均带 `external_nat_` 前缀。累计值按进程计数，业务恢复后保留，重启会重置。观察一段时间的失败次数时先对每个副本取 `increase`，再按控制器组求和。

| 各副本指标 | 解释 |
| --- | --- |
| `writer_active` | 已取得 Lease 且本地续租仍在 5 秒新鲜度内为 1。计划排空时仍可能为 1。这个值不授权设备写入 |
| `writer_renew_failures_total` | 导致任期终止的 Lease 验证或续租失败。进程可能在下次采集前退出，需同时检查日志和副本重启 |
| `reconcile_failures_total` | 选定网关进入调谐后返回错误的次数，包含需要重读或重试的轮次 |
| `gateway_probe_failures_total` | 核对失败、保护证据不完整、健康异常或读结果失效的轮次。包括已记录永久退役后再次读到未退役状态的情况 |
| `gateway_submission_failures_total` | Apply 或 Resume 返回错误、拒绝、失败或未确认的调用数，一批最多计一次。不据此断言设备未执行 |
| `gateway_request_duration_seconds` | 实际 HTTP 尝试至响应读取和协议校验的直方图。按 `operation` 和 `result` 分组。用 `_count` 统计尝试次数。发送前被禁止的请求不计入 |
| `gateway_retries_total` | 同轮显式重读的 HTTP 尝试，当前为部分 Check 回复后重读 Observe。跨轮重算单独反映在调谐和退避指标 |
| `gateway_backoffs_total` | 设备错误响应中有效的未来 Retry-After，按 `operation` 和 `scope=all|write` 区分 |

请求结果 `success` 表示 HTTP 与协议校验通过，仍需查看逐项业务结果。`auth`、`denied`、`http`、`protocol`、`transport`、`timeout` 和 `canceled` 分别用于认证或权限、本地拒绝、其他 HTTP 错误、协议错误、连接传输错误、超时和取消。按以下方式查看近五分钟单类操作的 P95 延迟。

```promql
histogram_quantile(0.95,
  sum by (cluster, namespace, job, operation, le) (
    rate(external_nat_gateway_request_duration_seconds_bucket[5m])
  )
)
```

**当前状态只由有效主实例输出。** 调谐后整体替换快照，重复核对不累加。首次取得快照前、网关消失后或任期结束后可能没有样本。恢复前置检查失败时撤销就绪，保留同一绑定的上次计数供排查。不能把样本缺失或 `NaN` 当作零风险。

| 主实例指标 | 解释 |
| --- | --- |
| `gateway_ready`、`gateway_paused`、`gateway_pending_confirmation` | 当前代次就绪、控制器暂停、接入绑定待确认 |
| `gateway_frozen{scope}` | 整体和 Firewall 分别为 0 或 1，group 为冻结组数 |
| `gateway_retiring`、`gateway_retired` | 任一侧进入退役时前者为 1。控制器确认完成后前者为 0、后者为 1，设备永久退役标记可继续保留 |
| `gateway_isolation_required`、`gateway_pending_round` | 等待确认旧主隔离、轮次尚未核清。两者可独立存在 |
| `mappings{state}`、`port_conflicts` | 当前代次已发布的逻辑映射条目和端口冲突数。每行独立按汇总规则判定，关联决定不重复计数。未公开、尚未展开及删除中的条目不计入 |
| `pending_operations`、`cleanup_blocked`、`retrying_mappings` | 日志中未收尾的操作数、仍承担清理责任的条目数、核对时处于退避的条目数。清理责任包含正常清理中的条目 |
| `plugin_compatibility{mode}`、`plugin_read_denied` | Full、CleanupOnly、Unsupported 或 Unknown，仅匹配项为 1。读取拒绝指能力中缺少 Read，HTTP 拒绝另查请求直方图 |
| `plugin_capacity{resource,kind}` | mappings 和 endpoints 的 used、limit。结合本地授权核对，不能将 0 解释为无限 |
| `plugin_emergency_disabled`、`plugin_violations`、`plugin_paused_mappings` | 插件紧急停用、保护事件去重计数、插件报告暂停的逻辑声明数 |
| `plugin_failed_commits`、`plugin_cleanup_risks` | 提交失败的实际入口数和观察报告的风险记录数 |
| `plugin_last_observation_timestamp_seconds` | 本进程当前绑定上最近一次有效完整 Observe 返回的 Unix 时间。初始为 0。设备本地巡检时间和自主恢复失败没有独立协议字段，需结合插件侧记录核实 |

## 告警和事件

[规则示例](../config/examples/prometheus-rules.yaml)可作为 Prometheus 规则文件加载。连续 2 分钟主实例数异常，或连续 5 分钟轮次未核清、网关暂停时告警。阈值只作示例。所有抓取目标消失时聚合可能无结果，应另行监控抓取可用性和目标发现。校验规则及其[合成时间序列](../config/tests/prometheus-rules.test.yaml)可运行以下命令。

```sh
promtool check rules config/examples/prometheus-rules.yaml
promtool test rules config/tests/prometheus-rules.test.yaml
```

控制器向标准错误写 JSON 业务日志。状态持久化后，关键转换会按对象发送 Kubernetes Event，包括网关暂停、恢复、隔离、未核清轮次、退役和就绪变化，映射异常、恢复及新增人工清理需求，操作成功或未全部成功。集群级对象的事件位于 default 命名空间，映射事件位于申请命名空间。事件可能聚合或过期，操作结果以资源状态为准。

- 主实例数异常时核实两个实例的 Lease 访问权限、续租日志、重启和计划排空。禁止通过强删 Lease 证明接管安全。
- 轮次告警按[旧主隔离与未决操作](operations.md#旧主隔离与未决操作)核查。即使只读轮次也可能需要证明在途请求已结束。
- 暂停时用 `kubectl ext-nat gateway describe` 核对事件和插件本地停用情况。映射部分成功或退避时用 `mapping list --expand` 查看逐项结果，保留未清责任。
