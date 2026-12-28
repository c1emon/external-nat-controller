# M4A.4 静态多入口隔离联测

2026-12-28 · [本地契约](m4a4.md) · [设备构建与步骤](../../opnsense-external-nat/docs/m4a4-device.md) · [实验室边界](lab-host.md)

## 隔离和观察

沿用 [3g/3h](m4a3-lab.md) 的隔离方式。常驻 lab/k3s、lab0、LABUP、labnet 和 lab-hold 不参与写入。网关、WAN 和后端均为一次性实验资源。WAN 在 en6wan 内，10.40.0.1 无默认路由，单独配置 10.92.0.40/32 经 10.40.0.2。OPNsense 26.7 Nano amd64 的 vtnet1 同时持有 10.40.0.2、10.40.0.3。所有入口使用 IPv4 Static DNAT，目标均为 10.92.0.40 的 56301。

| 入口 | 10.40.0.2 | 10.40.0.3 |
| --- | --- | --- |
| TCP 56301 | A | C |
| TCP 56302 | B | D |
| TCP 56303，仅 4h | E | |
| UDP 56301，仅 4h | U | |

[独立观察器](../experiments/m4a4/observe.go)使用 [串口只读命令](../../opnsense-external-nat/tests/m4a3/pf-console)，本轮把其工作目录改成 /srv/lab/m4a4-gw。每轮前后核对专用 Anchor 的全部 rdr 和 pass，逐一匹配入口、目标、协议、端口、标签及 TCP flags。仅在精确匹配时计入开放。每轮在独立 WAN 使用新源端口和随机标记，逐条核对回显及后端收据。应通必须实收一次，阻断要求无应用回显和完整标记收据。TCP 未建连时不发送标记，结果不证明 SYN 是否抵达。没有验证存量连接迁移或源地址透明性。

```sh
# 管理机，从本仓库根目录构建。校验摘要后传入 lab-host 的专用目录。
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -mod=readonly -trimpath -o bin/observe ./experiments/m4a4

# 仅在 lab-host，串行执行。按检查点替换后端、预期开放入口及首个源端口。
/srv/lab/m4a4-wan/observe fixed empty 40000
/srv/lab/m4a4-wan/observe fixed AC 40020
```

## 4h 固定后端

使用来宾内 VNET 回显和独立收据文件。每轮依次测 A、B、C、D、E、U 和直达 VIP 的 TCP、UDP。源端口从 40000 起每轮加 20。按[设备用例](../../opnsense-external-nat/tests/m4a4/device.php)逐步执行，任何观察不符均停在原阶段。

| 检查点 | 预期且实际开放的入口 | 实收 | 阻断 |
| --- | --- | ---: | ---: |
| 初始、addresses、drop-a、drop-c | 空、AC、C、空 | 3 | 29 |
| ports、mixed-denied、drop-b、drop-last | AB、AB、A、空 | 5 | 27 |
| combined、promote、shrink | ABC、ABD、AB | 8 | 16 |
| independent、lost、recover、remove | ABU、U、ABU、空 | 7 | 25 |
| 共 15 轮 | | 23 | 97 |

全部 120 条符合预期。实收 20 条 TCP、3 条 UDP。30 次直达 VIP 均阻断。独立撤销、混合新增被拒、容量重算和资格恢复后保留项的 PF 标签未变。最后核实设备空态、额度归零、无 Anchor 风险。单次批量耗时见[设备记录](../../opnsense-external-nat/docs/m4a4-device.md)，不用于生产定额。

## 4i 正式 LB

使用独立项目 m4a2、专用上联 M6UP、m6net 和新建的 m6k3s。复用 [2f](m4a2-lab.md) 的离线材料、RBAC、消费者准入和控制面目录约定。本轮只使用 IPv4。K3s v1.37.4+k3s1，正式 LB Controller v0.4.0，lb-test/dual 仅有 TCP 56301，externalTrafficPolicy 为 Local，后端 dual-a。先核实实际 NodePort、OVN 监听、直达 VIP 回显和 Pod 收据。

4h 固定盘退出后，用新磁盘安装同一摘要的实验包，执行设备入口的 lb 步骤。此阶段由 NAT Controller 独占映射写入。管理仅允许临时节点 10.91.0.10 访问 10.93.0.30:19443。按 [M2 证书约定](../../opnsense-external-nat/tests/m2/README.md) 签发来宾专用 CA 与含 opnsense.internal 的叶证书，默认 WebGUI 叶证书不能充当 CA。管理账户仅授权 Read、Write。控制面目录 0700，cluster-uid、kubeconfig、ca.crt 和 api 均为 0600 普通文件。

数据回程从 vtnet2 的 10.51.0.2 经 en6back 的 10.51.0.1 到 en6gw。只在该网络空间转发并将源改为 en6up 的 10.93.0.30，按实际 OVN 下一跳路由到 VIP。本次下一跳为 10.93.0.2。仅允许来自 10.40.0.1 的目标 TCP 56301 及回包。lab-host 主机双族转发均保持关闭。

```sh
# 管理机，核对摘要后仅传入新建的 m6k3s
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go test -mod=readonly \
  -tags=integration,m2,m4a2,m4a4 -c -o bin/m4a4.test ./internal/controller

# 临时节点，核实本轮集群身份和独占条件
cd /run/m4a2/internal/controller
ENAT_M4A4=isolated /srv/m4a2-nat/m4a4.test -test.v -test.run '^TestM4A4$' -test.timeout 100m
```

[联测程序](../internal/controller/m4a4_test.go)核对单一显式 Claim、同一 Service UID、映射日志、逐项状态和设备原始观察。两个地址乘两个端口的排序随本轮 UID 变化。缩减时保留等待项，先移除能区分该项和被拒项的维度。发流时依据实际状态选择预期入口，按绝对路径执行 `/srv/lab/m4a4-wan/observe lb <入口> <首个源端口>`，依次测试 ABCD 和 TCP 直达 VIP。完成独立核对才将本轮 stage 的内容写入 0600 临时文件并原子改名为 continue。另有 invalidate 一个控制检查点，仅核实失效，不发流。

### 本轮结果

Linux amd64 联测程序 SHA-256 为 `3bfefd9d913eff848d07d19a036dea73086e0080313018730c85eb3a67c57593`。Controller 运行代码基线 `1fee40f`，LB 镜像与 [3h](m4a3-lab.md) 相同。TLS 1.3、证书链、主机名、权限、单一 Combined 组合、额度 3/2、四项 Allow、准入正反例和初始空态通过。TestM4A4 通过，含人工核验等待共 275.66 秒。

| 检查点 | 首源端口 | WAN 实收 | 设备与保护 |
| --- | ---: | --- | --- |
| before | 48010 | 空 | revision 2，0/0。首次调度没有返回观察结果，未推进检查点，只计本次新端口的完整结果。 |
| partial | 48030 | BC | revision 9，PartialSuccess。B、C 版本为 6、3。D 已接纳，映射版本 9，尚无端点。A 未接纳。四项共用第 1 代 Reserved。 |
| promoted | 48050 | BD | 保留外部端口 56302。revision 15，B 版本、标签和成功时间不变，D 保留版本 9，端点版本 13，Ready。 |
| held | 48070 | BD | 失效后仍为第 1 代 Invalidated，两项日志保留并进入清理。仅在原 LB 后端恢复并验证后发流。两项标签不变。 |
| renewed | 48090 | BD | 换号前独立读回 revision 18，无声明和风险。原 Claim UID 第 2 代 Reserved。重建后 revision 24，B、D 版本为 19、22。 |
| single | 48110 | D | 移除 .2，revision 27，D 版本、成功时间、标签和第 2 代保护不变。 |
| empty | 48130 | 空 | revision 30，最后一项已撤净。收到第 3 代 Released，映射、日志和 Claim 均消失。 |

共 35 条 WAN 新流，9 条应通全部实收，26 条阻断，包括 7 条直达 VIP。Pod 另有 3 条初始直测和 1 条恢复直测，合计 13 条收据。两次缩减过程中分别观察到短暂的 ProtectionUnknown 和 GatewayUnknown，均自行收敛到 Ready。单项的观察前后又复读 Ready，保留项版本未变化。未单独测定状态波动的根因和时长。

### 失效与换号

仅在临时项目执行。让测试程序移除临时 NAT 管理 CA 配置并等待 ConnectionInvalid。停在 invalidate 时暂停发流。核对集群、项目、网络、原 Service 和 LB 归属、唯一监听、第 1 代 Reserved 及其绑定。另设同命名空间、无 selector、无 EndpointSlice、无监听进程的临时 NodePort Service。只改变临时 OVN 后端的目标端口，从本轮 30303 改为该空端口 31852，保留原归属和保护标记。使用 If-Match 和受限身份，超时只允许回退仍与故障快照相同的对象。禁止触碰常驻 VIP 或改写 Claim 和回执。

正式 LB 报告 Invalidated / ProtectionInterrupted，自主恢复原端口，取消未触发的回退计时器。原 Service UID 和 VIP 保持，旧请求仍为 Invalidated。先核实原后端直达回显，再核对 held。恢复管理 CA 后，在 Manager 提交换号前从独立客户端核实旧回执、原 Secret、实际承接者的待续约记录、删除完成和完整空态。最后一项保护沿用[释放前观察](../internal/controller/m4a1_release_test.go)。这些检查只覆盖单网关、单节点和本轮共享组合。

## 收尾

确认 4i 的 NATMapping、映射日志和 Claim 已清空，正常删除两个临时 Service，核实临时 OVN LB 为空。Gateway 和确认记录随专用控制面销毁，未强拆 Finalizer。回收临时授权、证书与信任、回退计时器、两台一次性网关的磁盘、WAN、转发、临时节点、上联、项目和工作目录。

前后均核实常驻 lab/k3s Ready、LB 1/1、lab-hold 为 `10.90.0.40 Confirmed Protected`、echo 为 80/TCP 和原 NodePort 30530，回显 `lab-A`。保留 lab0、LABUP、labnet 及历史 m3-20261227 和 dual040 目录。
