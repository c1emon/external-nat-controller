# M4A.6e 正式 LB 复验

仅供获准的一次性隔离实验。本文给出操作与预期，实测结论另记。每轮使用新网关盘，临时 K3s 从创建 Service、测试权限与 NAT 资源之前的状态开始。不得对常驻项目执行。按[实验室手册](../../docs/lab-host.md)核实身份和边界。

## 准备

在 Controller 仓库根目录构建。核对传输前后的 SHA-256。交叉构建不能代替目标架构执行。

```sh
mkdir -p bin
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go test -mod=readonly \
  -tags=integration,m2,m4a2,m4a3,m4a4,m4a5 -c -o bin/m4a6.test ./internal/controller
shasum -a 256 bin/m4a6.test
```

- 沿用[临时双栈拓扑](../../docs/lab-host.md#复建双栈-lb-冒烟环境) 的 m4a2、m6k3s、单节点 10.91.0.10、正式 LB、准入、CRD 和独立 Manager 身份。每轮重建 lb-test/dual，externalTrafficPolicy 为 Local，后端 dual-a。核对 VIP、实际 NodePort、OVN 监听、直测回显与收据。双栈要求 RequireDualStack。
- 按[设备步骤](../../../opnsense-external-nat/tests/m4a6/README.md)安装 26.7 与 0.10.0 实验包。在网关插件仓库运行 `ENAT_DISPOSABLE_LAB=1 php tests/m4a6/lb.php setup 场景名`，重载 WebGUI，核对专用 CA、叶证书、Read 和 Write 权限。管理转发为 10.93.0.30:19443，TLS 名为 opnsense.internal。只允许本轮 Manager 写入声明。
- 临时节点的 /run/m4a2 和 /srv/m4a2-nat 权限均为 0700。后者放入 m4a6.test。前者准备 internal/controller 工作目录、config/examples/claim-consumer.yaml、仅连回环 API 的 kubeconfig、kube-system UID 文件 cluster-uid，以及从网关 /root/m4a5-lb 直接传递的 ca.crt 与 api。四份根目录文件均为 0600 普通文件，不输出或归档凭据。确认无旧 stage、continue。
- 静态两轮 WAN 均为 vtnet1 的 10.40.0.2 和 fd40::2。动态轮先按 [PPP 上游步骤](../../../opnsense-external-nat/tests/m4a5/pppoe/README.md)配置 pppoe0。三轮 IPv4 VIP 都为 10.92.0.40。以下额度按声明数和端点数排列。

| 设备场景 | Service | 组合与共享 | 额度 |
| --- | --- | --- | --- |
| combined | 仅 IPv4 TCP 56301 | 一项 Static Combined，新增 .3，两个地址各授权 56301、56302 | 3/2 |
| firewall | 双栈 TCP、UDP 56301，IPv6 VIP 为 3ffe:6e61:7403::40 | 双族 Static DNAT 与 IPv6 Direct 共六项，均不共享 | 4/4 |
| dynamic | 双栈 TCP、UDP 56301，IPv6 VIP 为 fd88:92::40 | 四项 Dynamic，仅 IPv6 两项允许 Addresses | 4/6 |

## 逐轮执行

在临时节点执行，每轮只选对应的一行。检查点等待上限为静态每次 10 分钟、动态每次 1 小时。超时、证据不全或程序报错均停下核查。确认测试实际运行，跳过不算通过。

```sh
cd /run/m4a2/internal/controller
ENAT_M4A4=isolated /srv/m4a2-nat/m4a6.test -test.run '^TestM4A4$' -test.v -test.timeout 2h
ENAT_M4A6_FIREWALL=isolated /srv/m4a2-nat/m4a6.test -test.run '^TestM4A6Firewall$' -test.v -test.timeout 2h
ENAT_M4A6=isolated /srv/m4a2-nat/m4a6.test -test.run '^TestM4A6$' -test.v -test.timeout 5h
```

按 /run/m4a2/stage 核对独立证据。每次使用新源端口，检查 WAN 路由、入口到包、父级调用点、专用 PF 规则、后端标记和 Pod 重启次数。记录版本、探测异常与恢复时间。只在当前检查点通过后，将精确阶段名写入同目录 0600 临时文件并原子改名为 continue，等 stage 更新后再操作。不要循环自动放行。

**注入失效**时按 [4i](../../docs/m4a-acceptance.md#m4a4) 暂停 WAN 发流，仅改临时 IPv4 TCP 监听，指向已核实无后端的临时 NodePort。等待正式 LB 自行恢复本轮原端口，确认 Invalidated 和原 VIP 直达后才恢复发流。不得手写回执。换号见证器拒绝过的 PUT 会令测试失败，后续成功不抵消。

三轮均可用 [5h 观察器](../m4a5/README.md) 的 batch 模式和 pf-console，设置 `ENAT_M4A5=isolated ENAT_M4A5_TAKEOVER=1`，逐批核对 dual-a 和 dual-b 的收据。本轮[实测](../../docs/m4a-acceptance.md#m4a6)按检查点选择代表性正反例。以下 4i 和 3g 的固定批次仅作场景参考。

### combined

按 [4i 观察器](../../docs/m4a-acceptance.md#m4a4) 的 lb 模式核查四个入口及负例。before 验空。partial 有两项开放、一项等待、一项拒绝。promoted 核实等待项原版本转为开放，按实际读回确定两条应通路径。invalidate 注入失效。held 时原两条仍受保护。renewed 验证先撤净再换号，两条恢复。single 仅余一条，empty 全阻断。

### firewall

按 [3g 观察器](../../docs/m4a-acceptance.md#m4a3) 使用 lb 模式。dual、offline 均用 all，旧双栈 DNAT 在管理失联并重启 Manager 后保留。firewall 用 wall，IPv6 改为直达 VIP。tcp、mismatch 均用 tcp，IPv6 UDP 禁止，8443 转换另核 FirewallPortMismatch。restored 用 wall，dnat 用 all，empty 验空。始终保留 WAN 至 VIP 的精确主机路由。

### dynamic

沿用 [5h 观察器](../m4a5/README.md) 的环境变量和双 Pod 收据检查。A 为 10.40.0.2 和 3ffe:6e61:7404::2，B 为 .3 和 ::3。

1. before 保持范围外 .4 且无全局 IPv6。E07 暂停第一次真实 Claim 创建的成功响应，撤下 Manager 的 CA 后才放行。请求取消即失败。cancel-invalidate 时单 TCP4 已绑定、尚未提交，注入失效。程序观察 Invalidated 后删除申请，离线核实 Released 及清理。创建前、绑定后、Release 前与清理后设备均应为空且 revision 相同。cancel-empty 复核阻断。
2. waiting 时 Manager 已停止。完成 [H02～H06](../../docs/m4a-acceptance.md#m4a5) 的空态、A 获址、同址重拨、换至 B 和 IPv6 多址验证。保留旧址路由验证阻断，最后仅留 B。reconnected 核实原申请与当前 B 端点和设备一致。
3. invalidate 再次注入失效。held 核实四项仍通，renewed 确认仅 TCP4 换号。offline 时 UDP 撤权待处理，四项仍通。tcp 时仅双族 TCP 可通。
4. E09 的 deleting 已发起删除并重启 Manager，管理尚未恢复，核实两条 TCP 仍通且保护保留。仍停在 deleting 时正常删除旧 Service，核实双族 OVN 空对象、两份 Reserved 和零监听。新 Service dual-b 申请同址，核实 VIPConflict 和新流阻断。预先监听 Claim 回执与 Service 发布事件，再放行 deleting。到 empty 核实设备撤净和 Released 先于新 Service 获址。直测双族双协议均到新 Pod，保留两代 Pod，开启观察器接管模式验证旧 WAN 地址和直达 VIP 均无误投。完成后才放行 empty。

每轮最后核实声明、风险、PF、映射日志和 Claim 撤净，再在来宾执行同场景的 `ENAT_DISPOSABLE_LAB=1 php tests/m4a6/lb.php clear 场景名`。核实账户与授权清理，销毁一次性盘和临时材料。程序通过只覆盖程序断言，需独立留存新流和接管结果，不能推断存量连接行为。
