# 验收索引

## 验收分层

首版聚焦单网关 OPNsense。先做本地回归，再按改动选择隔离联测，现场按实际部署核对[接入条件](operations.md#接入验证)。每类失败后果选一个代表性反例，记录哪些操作停止、哪些继续、如何恢复。替身结果只证明相应逻辑，历史联测仅覆盖当时的制品和环境。

## 阶段索引

[路线图](../ROADMAP.md#联合验收节点)按 M1 至 M5A 汇总各阶段结论和记录。M1 对照 Controller TLS 替身与设备探针，未直接联写。M2 起验证真实网关路径，M3 的跨网关交接仅在本地测试。

## 核心场景

- **接入与授权。** 验证实际网络路径、设备身份、受管范围独占和本地许可。未确认不得创建。检查[地址组和端口](external-addresses.md)按同族配对，越权、冲突或超限不得影响无关入口。
- **写入与恢复。** 核实[端点保护](vip-reservation.md)、写前登记和持久回执。超时或部分回复按原操作逐项读回，不盲目重发。不可读与明确删除分别处理，状态应区分已提交、运行已验证和未知。
- **撤销与复用。** 先删 Service 或撤权，保留旧 UID、Finalizer 和清理责任。核清旧入口、迟到写入及可恢复风险后，才交接最后一份保护。分别观察新流和存量流，误投、越权开放或提前释放均判失败。
- **运维与交付。** 检查[安装](install.md)、最小权限、准入、主备隔离、冻结与恢复、[监控](monitoring.md)、退役和[制品配对](release.md)。管理操作应可追查原结果，未决风险不能随重启消失。

## 本地回归

在仓库根目录运行基础检查。集成测试用独立 envtest 1.37.0，需同级 `incus-lb-controller/config/claims` 和同版 examples，可用 `LB_CLAIMS_DIR` 指定 claims 目录。

```sh
go test -mod=readonly -race -count=1 ./...
go vet -mod=readonly ./...
go build -mod=readonly ./...
make integration
```

涉及[网关协议](gateway-api.md)或插件联动时，另行运行以下命令。预置 `KUBEBUILDER_ASSETS` 指向本机 envtest 工具，同级放置匹配的 `opnsense-external-nat`。本机 Docker 需 Unix 套接字并已缓存 `php:8.3-cli-alpine`。禁网 PHP 进程使用临时 SQLite，接口、设备资格和 PF 由替身提供。

```sh
unset TEST_ASSET_KUBE_APISERVER TEST_ASSET_ETCD TEST_ASSET_KUBECTL
test -n "$KUBEBUILDER_ASSETS" && go test -timeout=25m -mod=readonly -race -count=1 \
  -tags=integration,m4a2 ./api/... ./internal/controller/...
```

M5A 后的 R1 本地检查通过 Go 单测、竞态、vet、全量 `make integration`、六项跨仓 PHP 联测及离线制品校验。联测使用 LB v0.4.0 的配置与插件 `405c57a` 对应的运行代码。未运行远程工作流、FreeBSD 新包构建或设备联验，见[修复待验范围](m5a.md#复审修复待验)。
