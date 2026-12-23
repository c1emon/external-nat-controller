# External NAT Controller 需求草案

本文记录当前方向，供后续逐项细化。示例注解、状态载体和网关接入方式尚未定版。文中的验收场景均未执行。

## 1. 目标与边界

应用已经能通过 Kubernetes `LoadBalancer` Service 获得内网 VIP。现在希望在公网地址有限的环境中，由应用声明需要公开的端口，边界网关自动建立并维护目标地址转换（DNAT）。应用下线或撤回声明后，公网入口随之撤销。

以 Incus OVN 为例，数据包依次经过以下位置。控制器只配置网关，不代理业务流量。

```text
公网客户端
  → 网关公网地址 203.0.113.10:8443
  → OVN VIP 192.0.2.10:443
  → 节点 NodePort
  → Pod:8443
```

已确定采用独立项目，允许与不同的负载均衡控制器组合使用。控制器读取标准 Service 字段，不要求特定的 `loadBalancerClass`、Incus 注解或 Incus 凭据。它不分配 VIP、不管理负载均衡后端、不修改 DNS，也不接管网关上已有的人工规则。

## 2. 应用如何申请公网入口

首版建议从 IPv4、单网关、明确指定的 TCP/UDP 端口开始。一个 Service 可选择多个端口，仅公开明确列出的端口。下面是候选声明，不能直接用于部署。

```yaml
apiVersion: v1
kind: Service
metadata:
  name: web
  annotations:
    external-nat.io/gateway: "edge"
    external-nat.io/ports: "8443:https"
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
```

- `edge` 是管理员定义的逻辑网关。应用不能通过注解指定设备管理地址、凭据或任意转发目标。
- `8443:https` 表示公网端口 8443 映射到名为 `https` 的 Service 端口。协议取自对应的 `spec.ports[].protocol`。多项映射可用逗号分隔。
- 假设 `status.loadBalancer.ingress[].ip` 中已发布唯一符合策略的 IPv4 地址 `192.0.2.10`，则网关目标为 `192.0.2.10:443/TCP`。这里使用 Service 的 `port`，不使用 `targetPort` 或 `nodePort`。`metrics` 保持仅内网可用。
- 缺少 VIP 时等待。只有主机名、存在多个候选 IPv4 地址、端口引用无效或声明不完整时，不猜测目标，报告原因。未声明公网映射的 Service 默认不公开。

## 3. 映射生命周期与权限

平台管理员限定可申请映射的命名空间、逻辑网关、目标 VIP 网段、协议和公网端口范围。边界设备必须能够路由到 VIP，并具备与映射匹配的流量放行能力。若依赖网关自动放行，应在接入验证中确认其范围。禁止为方便转发而开放无关端口。

| 场景 | 预期行为 |
| --- | --- |
| 首次申请 | 校验发布权限、目标和端口，创建映射并核对网关实际返回的公网地址与端口 |
| 重复调谐或控制器重启 | 恢复原有映射身份，避免重复创建。无法证明归属时保留冲突现场并报告 |
| 多个申请争用同一入口 | 按实际网关、公网地址、协议和公网端口判断冲突。不得覆盖他人映射，也不得悄悄改用其他端口 |
| 正常运行 | 按网关授予的实际租期提前续租。网关重启或映射丢失后重新核对，再恢复仍获授权的映射 |
| 端口移除、注解撤销、权限收回 | 停止为失效声明续租，主动撤销对应的自有映射，保留其他映射 |
| VIP 变更或 Service 删除 | 记录旧目标并完成撤销确认。不能仅凭当前 Service 地址推断旧映射已消失 |
| 网关超时或状态不明 | 区分请求失败与结果未知，保留恢复所需信息并重试。不能报告发布或清理成功 |

映射归属至少区分 Service UID 和具体端口映射。同名 Service 删除后重建时，新对象不能继承旧对象的管理权限。需要保护续租和删除所需的协议状态，日志、事件及公开状态中不得暴露凭据或映射随机数。

### VIP 复用前必须确认旧入口已撤销

假设服务 A 删除时网关离线，旧映射仍指向 `192.0.2.10:443`。若内网负载均衡器立即把该地址交给服务 B，公网请求可能进入从未申请公开的服务 B。换址时也有相同风险。

目标顺序为 **撤销旧映射 → 确认撤销或租约已失效 → 允许旧 VIP 复用**。内网负载均衡器拥有地址释放权，External NAT Controller 单独添加 Finalizer 无法保证这一顺序。Kubernetes [不保证多个 Finalizer 的执行顺序](https://kubernetes.io/docs/reference/using-api/api-concepts/#resource-deletion)，而且换址可能不涉及对象删除。

在确定协作方式前，首轮验证使用专门保留、不会自动复用的 VIP。需要在支持自动复用前决定由谁阻止提前释放，以及在网关不可达、Service 状态滞后或控制器重启时如何确认安全。租约到期只提供兜底，不能消除到期前的风险。

## 4. 网关接入方案

优先验证 [PCP（RFC 6887）](https://www.rfc-editor.org/rfc/rfc6887.html)。控制器与 VIP 通常拥有不同地址，关键能力是网关允许获授权客户端代其他地址申请映射。

| 方式 | 评估结论 |
| --- | --- |
| PCP | 首选验证。使用 `MAP` 和 `THIRD_PARTY` 指定 VIP。固定公网端口要求 `PREFER_FAILURE`，核对响应并处理续租和主动删除 |
| UPnP IGD | 备选。部分设备限制客户端只能映射自身地址，需要单独验证第三方映射权限 |
| NAT-PMP | [RFC 6886](https://www.rfc-editor.org/rfc/rfc6886.html#section-3.3) 要求以请求源地址作为内部地址，无法直接满足代独立 VIP 申请映射的需求 |
| 设备原生 API | 当标准协议无法满足权限隔离、指定公网地址或规则管理要求时再评估，例如 [OPNsense DNAT API](https://docs.opnsense.org/development/api/core/firewall.html) |

OPNsense 上游 `os-upnp` 插件提供 [Allow third-party mapping](https://github.com/opnsense/plugins/blob/master/net/upnp/src/www/services_upnp.php) 选项，可单独允许 PCP 第三方映射。[插件配置生成逻辑](https://github.com/opnsense/plugins/blob/master/net/upnp/src/etc/inc/plugins.inc.d/miniupnpd.inc)将该选项传给 MiniUPnPd。这仅说明上游具备配置入口，尚未确认具体部署版本、权限或跨网段转发效果。

验证时需分别限制谁可以访问 PCP 服务（UDP 5351），以及允许映射哪些目标地址和端口。应核实网关实际看到的请求源，尤其注意集群出口 SNAT 可能使多个工作负载共用同一源地址。无法隔离请求方时，不应向整个业务网段开放第三方映射。

## 5. 发布结果与 DNS 协作

应用和运维人员需要看到每条映射的实际公网地址、端口、协议、目标 VIP、租约有效性和失败原因。区分等待 VIP、已建立、冲突、续租异常和待清理。网关确认映射成功只说明配置已被接受，不能据此断言公网端到端可达。

保留原有 `Service.status.loadBalancer.ingress` 给内网负载均衡控制器维护。公网结果的承载方式待定。DNS 发布系统可按策略使用内网 VIP 或已确认的公网地址。普通 A/AAAA 记录不携带端口，使用非默认公网端口时，客户端仍需知道端口。

Portolan 是预期协作方。如何传递公网地址、何时更新或撤回记录需要单独约定。本项目不预设 Portolan 已支持某个 Service 注解。

## 6. 首轮验证与待定事项

后续先验证协议可行性，再决定实现范围。以下为代表性场景，不涉及本阶段的设备操作。

1. 从预期的控制器网络向 OPNsense 申请第三方映射，目标为经过路由、非直连的 OVN VIP。分别检查网关返回值和外网客户端实际访问结果，确认流量到达预期服务。
2. 验证不同内外端口、TCP 和 UDP。检查未声明的端口保持关闭，冲突请求不改写已有映射，未授权来源和越界目标被拒绝。
3. 验证续租、主动删除、停止续租后的到期行为，以及重启后的恢复。清理验证使用新连接，避免把旧连接状态当作规则仍然有效的证据。
4. 模拟换址和网关暂时不可达，确认系统能识别残留映射。若无法保障旧 VIP 安全复用，明确限制适用的地址分配方式。

优先决策顺序如下。

1. PCP 能否在目标网络中安全地代非直连 VIP 建立、续租、撤销映射？
2. 首版是否限定使用保留 VIP？若允许自动复用，如何与地址管理方协调释放？
3. 如何表达网关授权、映射状态和 DNS 所需的发布结果？是否需要独立 Kubernetes 资源？

自动选择公网端口、多 WAN、IPv6 防火墙开孔、非 Kubernetes 来源和多厂商并行适配留待具体需求出现后评估。

## 7. 相关实践

- [unifi-port-forward](https://github.com/fiskhest/unifi-port-forward) 展示了按 Service 端口名申请映射和管理网关规则的方式。
- [frantjc/port-forward](https://github.com/frantjc/port-forward) 展示了对已有 LoadBalancer 地址进行 UPnP 映射和租约管理的方式。
- [华为云 CCE DNAT Service](https://support.huaweicloud.com/usermanual-cce/cce_10_0058.html) 展示了多个服务共享公网地址的声明方式。该产品对虚拟 IP 的限制与本项目目标不同。
- [AWS Global Accelerator Controller](https://kubernetes-sigs.github.io/aws-load-balancer-controller/latest/guide/globalaccelerator/aga-controller/) 展示了通过独立资源引用现有负载均衡器、单独管理公网入口的方式。
