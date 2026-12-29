# 安装、升级与重装

当前为本地构建流程，尚无首版正式镜像和发行包。[发布手册](release.md)说明双架构候选制品和校验方法。以下命令从仓库根目录运行。安装会注册失败关闭的准入规则，选中的网关满足接入条件后可收到真实请求。操作前核实目标集群、命名空间、身份及设备。每个集群只安装一套，集群级资源使用固定名称。

## 准备构建和配置

- 集群内复制[集群示例](../config/examples/cluster-values.yaml)为自己的 values 文件，替换 `gateway` 为唯一网关名，填写节点可获取的 `image.repository` 和唯一的 `image.tag`。默认 `dev` 仅作占位。默认两个副本，单实例设 `replicaCount: 1`。Pod 以 65532 运行，根文件系统和证书目录只读。
- VM 使用 [VM 示例](../config/examples/vm-values.yaml)，填写实际 `controllerUser` 和 API Server 可达的 `webhook.url`（仅 HTTPS 源地址，使用合法 DNS 名、IPv4 或带方括号的 IPv6，不带路径）。每台 VM 另行指定同一个网关。Chart 不创建 ServiceAccount、Service 或 Deployment。先准备好[服务文件和身份](../deploy/vm/README.md)，待集群侧资源和证书就绪后启动。
- 两种方式默认关闭 Claim。启用前完成 [LB 依赖、共享准入和身份核验](operations.md#claim-访问与初始化)，设 `claimAccess: true`，VM 同步设置环境文件。
- 按[证书手册](webhook-tls.md)准备 cert-manager、cainjector 和已有签发者（默认同命名空间的 Issuer `external-nat-webhook-ca`）。自备证书时在 values 中设置 `webhook.certManager.enabled: false` 和 `webhook.caBundle` 的 PEM 多行文本，另行配置同命名空间的 TLS Secret `external-nat-webhook-tls` 或 VM 文件。私钥不得写入 values。使用 cert-manager 的 VM 需要分发和续签同步。

本机构建示例，按目标选择 amd64 或 arm64。镜像每次构建一个架构。为网关的 `@system` 校验指定审核过的公开 CA 包，默认路径为 `/etc/ssl/certs/ca-certificates.crt`，macOS 默认路径为 `/etc/ssl/cert.pem`，可用 `CA_BUNDLE` 覆盖。根证书更新后重建镜像。构建只产生本地制品。

```sh
make linux ARCH=amd64
make image ARCH=arm64 IMAGE=local/external-nat-controller:review1 CA_BUNDLE=/etc/ssl/cert.pem
make manifests VALUES=./site-values.yaml
```

`make manifests` 调用 Helm，默认使用发布名 `external-nat` 和命名空间 `external-nat-system`。可通过 `NAT_NAMESPACE` 和 `MANIFEST_DIR` 覆盖命名空间和输出目录。检查 `bin/manifests/install.yaml` 中的身份、镜像、网关和证书配置。它由同目录的 `crds.yaml` 与 `resources.yaml` 顺序合并。渲染失败时不要使用上次产物。

集群内默认启用独立 HTTP 指标端点，部署前请按[监控手册](monitoring.md)限制抓取来源或关闭指标。ServiceMonitor 默认关闭。VM 默认仅允许本机采集。

## 仅全新环境初始化一次

先确认不存在历史设备责任、映射、Claim 或未决操作。若有历史或来源不明，转入[恢复流程](operations.md#claim-访问与初始化)，禁止重新初始化。创建专用命名空间，若已预建则核对后跳过第一行。

```sh
kubectl create namespace external-nat-system
kubectl -n external-nat-system create configmap external-nat-policy --from-file=policy.yaml=config/examples/policy.yaml
kubectl -n external-nat-system create configmap external-nat-policy-snapshot --from-literal=claimRequester=none
```

[初始策略](../config/examples/policy.yaml)只指定默认 IPv4，不授权任何 VIP 类。管理员独立维护[源策略](api.md#策略-configmap)，仅对已保证端点不会提前复用的类显式授权 Independent。策略收窄可能导致撤权和清理。生效快照由 Controller 独占更新。两份 ConfigMap 均在安装清单之外，避免升级或重装重置授权。

## 首次安装

选择一种资源管理方式，保留完整 values 和所用版本。

**Helm** 会创建缺失的自有 CRD。已有 CRD 先按下节核对和更新。

```sh
helm install external-nat charts/external-nat-controller -n external-nat-system -f ./site-values.yaml
```

**原生 YAML** 使用拆分清单，在 CRD 生效后再安装其余资源。

```sh
kubectl apply --server-side -f bin/manifests/crds.yaml
kubectl wait --for=condition=Established --timeout=90s -f bin/manifests/crds.yaml
kubectl apply -f bin/manifests/resources.yaml
```

任一步失败先停止处理后续步骤，检查冲突和权限。核对 CA 注入或自备信任链。集群内执行 `kubectl -n external-nat-system rollout status deployment/external-nat-controller`。VM 按[服务说明](../deploy/vm/README.md)启动并检查每个实例的 `/readyz`。确认[准入往返](operations.md#准入状态和故障处置)、写入 Lease 与策略快照正常后再接入业务。

## 升级和重装

1. 核对原命名空间、网关 UID、认证身份、Claim 请求者、未决轮次与备份。用目标版本及复核过的完整 values 重新渲染，比较变更。禁止覆盖源策略、快照、映射 Secret 或清空状态。
2. 两种方式都先执行上面的 CRD 应用与等待命令。仅更新三个自有 CRD。发生字段所有权冲突先核查，禁止强制接管。Helm 升级不会自动升级 CRD。
3. 执行 `helm upgrade external-nat charts/external-nat-controller -n external-nat-system -f ./site-values.yaml` 或重新应用目标版 `resources.yaml`。VM 逐台替换程序。检查就绪、旧主排空、未决记录和既有映射。失败时保留责任记录，核对兼容性后再回退程序，勿盲目降级 CRD。
4. 临时停机保留准入注册和权限，注意受保护操作可能阻塞。重装沿用原命名空间、身份和策略，跳过初始化。不要删除命名空间、CRD、共享 Claim 资源或对完整清单执行批量删除。卸载会移除准入与权限，不能代替网关退役和撤权。

切换部署方式前核实身份的生命周期。Helm 从集群内切到 VM 会移除原先管理的 ServiceAccount，不能直接切换并假设旧凭据继续有效。先保证原身份独立存续，或按[协作退出流程](operations.md#claim-访问与初始化)核清旧责任后再换身份。原生 YAML 的 apply 会留下目标清单已移除的资源。切换时停用旧实例并复核残留授权。退出 Claim 后确认快照标记回到 `none`，核对并撤销遗留的 `external-nat-claim-consumer` ClusterRoleBinding 和专用 ClusterRole。
