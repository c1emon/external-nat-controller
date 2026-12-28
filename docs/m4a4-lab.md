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
