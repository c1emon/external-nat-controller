# M4A.5 新流观察

## 5h 正式 LB 差异

使用同一观察器和串口工具，限定在一次性 m4a2 项目内。测试节点为 m6k3s，Service 为 lb-test/dual。设置 `ENAT_M4A5=isolated` 后，观察器按 dual-a 的 `a:` 前缀和持久 TCP 回显协议核对，pf-console 从该 Pod 读取收据。接管后另设 `ENAT_M4A5_TAKEOVER=1`，同时读取原 dual-a 和新 dual-b，原公网入口应全部阻断。两 Pod 都须保留到结束，另行直测 VIP 确认接管。日志读取失败时不得将其作为无收据。接管前后都要检查 Pod 未重启、批次前后收据前缀和两侧规则一致。

按[临时双栈拓扑](../../docs/lab-host.md#复建双栈-lb-冒烟环境) 新建双栈环境，WAN 换成 [PPP 上游](../../../opnsense-external-nat/tests/m4a5/pppoe/README.md)。仅允许 en6gw 内来自本轮 WAN 的 10.40.0.1、3ffe:6e61:7404::1 到对应 VIP 的 56301 TCP/UDP，按族转换为 en6up 地址。管理转发仅供临时节点访问。NAT Controller 独占声明写入。

从仓库根目录编译以下入口，在新集群中按[实验室手册](../../docs/lab-host.md#复建双栈-lb-冒烟环境) 预备 RBAC、准入和 /run/m4a2。使用 [5h 设备夹具](../../../opnsense-external-nat/tests/m4a5/lb.php) 的专用 CA 和 API 账户。仅在节点的 /run/m4a2/internal/controller 启动测试程序。

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go test -mod=readonly \
  -tags=integration,m2,m4a2,m4a4,m4a5 -c -o bin/m4a5.test ./internal/controller
# 在一次性节点执行
ENAT_M4A5=isolated /srv/m4a2-nat/m4a5.test -test.run '^TestM4A5$' -test.v -test.timeout=5h
```

每次检查 /run/m4a2/stage 和独立证据，只在检查通过后将对应阶段名以 0600 文件原子改名为 continue。before 要求无声明和空规则。waiting 时 Manager 已停止，须完成双栈获址、同址重拨、换址及多址验证，最后只保留 .3、::3。reconnected 后核对版本，invalidate 时仅对临时 IPv4 TCP 监听按 [4i](../../docs/m4a-acceptance.md#m4a4) 注入失效。held 等原监听恢复后才恢复管理。renewed 后复查换号，offline 观察离线撤权，tcp 复核 UDP 已释放，empty 最后验证换主。每次独立检查都使用新的源端口。

## 5g 固定后端

仅用于已授权的一次性隔离环境。管理机在 Controller 仓库根目录构建，核对摘要后放到 lab-host。目录和程序均为 0700。

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -mod=readonly -trimpath -o bin/m4a5-observe ./experiments/m4a5
# bin/m4a5-observe           → /srv/lab/m4a5-wan/observe
# experiments/m4a5/pf-console → /srv/lab/m4a5-gw/pf-console
```

在隔离 OPNsense 来宾内，按[后端入口](../../../opnsense-external-nat/tests/m4a5/backend.sh)从插件仓库根目录执行 `ENAT_DISPOSABLE_LAB=1 sh tests/m4a5/backend.sh`。先核对 vtnet1、转发和候选包版本。m4back 需在 10.92.0.40 和 3ffe:6e61:7403::40 各监听 TCP、UDP 56301。沿用 [3g 回显](../../../opnsense-external-nat/tests/m4a3/echo.php)和 /tmp/m4a3.receipts。预设回程覆盖 10.40.0.0/24、fd40::/64，切换链路或源地址时另核回程。

在 lab-host 使用 /srv/lab/m4a5-gw/console 串口套接字，来宾已进入 shell。观察器自动进入 en6wan，要求两族均无默认路由，指定源到目标经 wan0 或 pppN。每个检查点需另核实际下一跳、后端可用性及原生 PF 规则。尤其要把旧址 /32 和 /128 经新 PPP 链路送达网关，并核实选中的设备，避免上游撤路掩盖残留。

```sh
# 示例。按实际检查点选择预期结果，串行执行。
/srv/lab/m4a5-wan/observe tcp 10.40.0.1 40000 10.40.0.2 56301 open
/srv/lab/m4a5-wan/observe batch <<'FLOWS'
tcp 10.40.0.1 40001 10.40.0.2 56302 blocked
udp fd40::1 40002 3ffe:6e61:7404::2 56301 open
udp fd40::1 40003 3ffe:6e61:7404::3 56301 blocked
FLOWS
```

单条参数或批量每行均为 `tcp|udp 源IP 新源端口 目的IP 目的端口 open|blocked [标记]`。两端使用同族 IP 字面量。源端口 40000–59999，跨批次及重试也须换新，工具只检查同批重复。默认随机标记，可指定 15 个不含空格的可见 ASCII 字符，自动追加换行。

观察器要求前后规则输出相同、原收据仍在、当前标记从未出现在收据中。应通须精确回显且后端有且仅有一条同协议同族收据。应阻须在 TCP 建连阶段或 UDP 读取阶段得到超时或拒绝，且无对应收据。TCP 未建连时不会发送标记，无法据此判断 SYN 是否抵达。可用 `/srv/lab/m4a5-gw/pf-console rules` 或 `empty` 核对具体规则或空 Anchor。规则前后相同只能验证两个采样点一致。

[快速重拨复测](../../../opnsense-external-nat/tests/m4a5/pppoe/README.md#g11-快速同址重拨回归)另核对入口到包、端点版本、撤销时序和后端收据。原入口持续匹配与撤净后重建须分开记录。若探测晚于撤销，或规则变化导致观察器拒绝判定，后续稳定检查点不能替代首包证据。按[正常换址边界](../../docs/external-addresses.md#匹配方式与换址)分开记录撤净前的实际目标和撤净后的阻断。固定后端只能验证收件，真实 Claim 保护另验。
