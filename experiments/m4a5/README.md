# M4A.5g 固定后端新流观察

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
