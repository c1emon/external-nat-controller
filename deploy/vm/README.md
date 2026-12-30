# 在独立 Linux VM 上运行

默认部署一台，使用同版 Linux 二进制和[集群侧配置示例](../../config/examples/vm-values.yaml)。先按[运维说明](../../docs/operations.md#集群外-vm-安装与运行)安装 CRD、配置命名空间、策略快照、权限和准入。保留已有快照、历史映射和未决记录。指定 `webhook.url` 后，Chart 不创建 Deployment。控制面需能通过该固定 HTTPS 入口访问 VM 的 9443 端口。

## 首次安装

先准备专用的无登录系统用户和同名组 `external-nat`。按[附件安装步骤](../../docs/install.md#从发布附件安装)校验同版 Linux 包。若另行传输，在 VM 上再次核对压缩包摘要。下例在只放入该包的空目录中解压，amd64 机器替换对应文件名。确认程序版本与集群侧 Chart 的 appVersion 一致。

```sh
set -eu
tar -xzf controller-linux-arm64.tar.gz
./controller --version
binary=./controller
```

归档根目录直接包含 `controller`，另有 `deploy/vm/controller.env.example`、`deploy/vm/external-nat-controller.service` 和供集群管理员修改的 `config/examples/vm-values.yaml`。若使用源码，在仓库根目录运行 `make linux ARCH=arm64` 并设 `binary=bin/linux-arm64/controller`，跳过解压。

以 root 在解压目录或仓库根目录执行以下首次安装命令。确认没有需要保留的环境文件或单元。

```sh
install -m 0755 "$binary" /usr/local/bin/controller
install -d -o root -g external-nat -m 0750 /etc/external-nat /etc/external-nat/tls
install -m 0600 deploy/vm/controller.env.example /etc/external-nat/controller.env
install -m 0644 deploy/vm/external-nat-controller.service /etc/systemd/system/
```

1. 安全分发 `/etc/external-nat/kubeconfig`、`/etc/external-nat/tls/tls.crt` 和 `/etc/external-nat/tls/tls.key`，文件属主和组用 `root:external-nat`，权限用 `0640`。单元固定设置 `KUBECONFIG=/etc/external-nat/kubeconfig`，主目录不可访问。建议内嵌集群 CA 和客户端凭据。证书 SAN 覆盖入口主机名，按[证书说明](../../docs/webhook-tls.md)配置 CA 和续签分发。
2. 执行 `kubectl --kubeconfig=/etc/external-nat/kubeconfig auth whoami`。在 `controller.env` 将 `CONTROLLER_USER` 和 Chart 的 `controllerUser` 均设为返回的用户名。填写 `GATEWAY` 为唯一受管 NATGateway 名，`NAMESPACE` 与发布命名空间一致。空网关或空身份会导致启动失败。
3. 独立模式保持 `CLAIM_ACCESS=false`。启用协作前先按[Claim 初始化](../../docs/operations.md#claim-访问与初始化)配置 LB 依赖和授权，使用完整的 ServiceAccount 用户名，并同时启用 Chart 的 `claimAccess` 与 `CLAIM_ACCESS=true`。两种模式均拒绝名为 `default` 的 ServiceAccount。旧 VM 使用该身份时，先按[升级说明](../../docs/install.md#升级和重装)完成交接。

待[集群侧安装](../../docs/install.md#首次安装)、证书分发和 CA 注入或自备信任配置完成后再启动。

```sh
systemctl daemon-reload
systemctl enable --now external-nat-controller.service
systemctl status external-nat-controller.service
curl -fsS http://127.0.0.1:8081/healthz
curl -fsS http://127.0.0.1:8081/readyz
```

健康检查和指标只监听本机回环地址。用本机采集器抓取 `http://127.0.0.1:8080/metrics`，主备分别采集，按[告警示例](../../config/examples/prometheus-rules.yaml)统一分组标签。Chart 在 VM 模式下不创建指标 Service 或 ServiceMonitor。

就绪失败时分别查 `/readyz/cache`、`/readyz/tls` 和 `/readyz/admission`。主备部署在第二台 VM 重复安装，使用相同集群、命名空间、网关、认证身份和 Claim 配置。两个实例共享 HTTPS 入口和同一个写入 Lease，备用实例也提供准入。入口应允许已同步缓存且 TLS 正常的实例接收准入流量，若等待完整准入往返通过才转发，冷启动可能阻塞。

升级时按[运维说明](../../docs/operations.md)先更新集群资源，逐台停止服务、替换二进制并启动，检查就绪后再处理下一台。单元允许 90 秒停机排空。修改单元后执行 `systemctl daemon-reload`，修改环境文件后重启服务。升级时保留现有配置与身份。

## 本地校验

在仓库根目录运行 `make build && deploy/vm/check.sh`，使用本机程序的 `--help` 校验单元参数和示例变量。已安装二进制的 Linux 主机可额外运行 `systemd-analyze verify /etc/systemd/system/external-nat-controller.service`。这些检查不覆盖控制面到 VM 的实际连接。
