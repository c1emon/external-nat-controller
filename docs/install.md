# 安装、升级与重装

从 [1.1.0 正式版](https://github.com/c1emon/external-nat-controller/releases/tag/v1.1.0)下载发行包。镜像和 Helm OCI Chart 地址见[发布手册](release.md)。可使用同版发布附件或从源码构建，选择一种入口后在同一终端继续。安装会注册失败关闭的准入规则，选中的网关满足接入条件后可收到真实请求。操作前核实目标集群、命名空间、身份及设备。每个集群只安装一套，集群级资源使用固定名称。

## 从发布附件安装

无需源码。在空目录放入同一版的 `SHA256SUMS`、Chart 包和需要的其他附件。以下示例使用 1.1.0，请从[发布记录](release.md#controller-110)核对 `SHA256SUMS` 文件自身的摘要。其他版本须同时更换版本号、附件和摘要。在使用每份附件前核验，任一步失败立即停止。

```sh
set -eu
version=1.1.0
APPROVED_SHA256=5cde4fdd91dd2933c209c52911b81e455ac6bb80fe7b075dbdc59ce0ed499988
chart=external-nat-controller-$version.tgz
printf '%s  SHA256SUMS\n' "${APPROVED_SHA256:?}" | sha256sum -c -
verify_asset() {
    actual=$(sha256sum -- "$1")
    grep -Fxq -- "$actual" SHA256SUMS
}
verify_asset "$chart"
helm show chart "$chart"
```

核对 Chart 的 `version` 和带 v 的 `appVersion`。按部署位置准备一份 `site-values.yaml`。

- **集群内** 执行 `printf 'gateway: edge\n' > site-values.yaml`，将 edge 改为实际网关名。包内已指定同版 GHCR 镜像，确认节点可以拉取。未公开的候选或离线环境先用 `verify_asset controller-image.oci.tar` 校验，再将双架构镜像按原标签导入节点可访问的仓库，并设置 `image.repository`。
- **集群外 VM** 另取目标架构的 Linux 包，按下例提取集群侧配置，再替换 `controllerUser` 和 `webhook.url`。将同一份已核验的压缩包安全传到 VM，按[服务安装说明](../deploy/vm/README.md#首次安装)准备程序与身份。VM 的网关名在环境文件中指定。

```sh
# 仅 VM，arm64 主机改用 controller-linux-arm64.tar.gz
archive=controller-linux-amd64.tar.gz
verify_asset "$archive"
tar -xOzf "$archive" config/examples/vm-values.yaml > site-values.yaml
```

按下节核实配置与证书，跳过源码构建。在附件目录渲染实际配置，供安装前检查、原生 YAML 安装或升级 CRD 使用。若直接采用下文的预渲染清单，跳过此代码块。

```sh
manifests=./render
mkdir "$manifests"
helm show crds "$chart" > "$manifests/crds.yaml"
helm template external-nat "$chart" -n external-nat-system -f ./site-values.yaml > "$manifests/resources.yaml"
```

**预渲染清单仅供集群内默认配置使用**。执行 `verify_asset crds.yaml` 和 `verify_asset resources.yaml`，在新建的 `render` 目录放入这两个文件的副本，设 `manifests=./render`。它们不会读取 `site-values.yaml`，须直接检查并修改副本中的 `--gateway=edge` 和镜像地址。核实下节的默认设置后，继续执行[初始化](#仅全新环境初始化一次)及[首次安装](#首次安装)。

## 核实部署配置

- 集群内将 `gateway` 设为唯一网关名，确认节点能获取指定版本的镜像。默认两个副本，单实例设 `replicaCount: 1`。Pod 以 65532 运行，根文件系统和证书目录只读。
- VM 填写实际 `controllerUser` 和 API Server 可达的 `webhook.url`（仅 HTTPS 源地址，使用合法 DNS 名、IPv4 或带方括号的 IPv6，不带路径）。每台 VM 另行指定同一个网关。Chart 不创建 ServiceAccount、Service 或 Deployment。先准备好[服务文件和身份](../deploy/vm/README.md)，待集群侧资源和证书就绪后启动。
- 两种方式默认关闭 Claim。启用前完成 [LB 依赖、共享准入和身份核验](operations.md#claim-访问与初始化)，设 `claimAccess: true`，VM 同步设置环境文件。
- 按[证书手册](webhook-tls.md)准备 cert-manager、cainjector 和已有签发者（默认同命名空间的 Issuer `external-nat-webhook-ca`，不要在此存放 CA 签发私钥，使用本地 CA 时建议改用专用 ClusterIssuer）。自备证书时在 values 中设置 `webhook.certManager.enabled: false` 和 `webhook.caBundle` 的 PEM 多行文本，另行配置同命名空间的 TLS Secret `external-nat-webhook-tls` 或 VM 文件。私钥不得写入 values。使用 cert-manager 的 VM 需要分发和续签同步。

集群内默认启用独立 HTTP 指标端点，部署前请按[监控手册](monitoring.md)限制抓取来源或关闭指标。ServiceMonitor 默认关闭。VM 默认仅允许本机采集。

### 集群内调度与身份

以下调度及 `serviceAccount` 字段适用于 1.1.0 Chart。已发布的 1.0.0 Chart 会忽略它们，升级前请在目标 Chart 的渲染结果中核实实际配置。

双副本默认按发布名和应用标签优先分散到不同主机。单节点仍可调度，单副本不添加默认偏好。可按需填写 Pod 的 `nodeSelector`、`tolerations`、`topologySpreadConstraints`、容器的 `resources` 和 Deployment 的 `strategy`。VM 不生成 Deployment，这些字段不控制 VM。

Chart 根据 Helm **合并后**的 `affinity` 决定是否添加默认偏好。空对象 `{}` 关闭默认偏好，非空对象按原生配置渲染。叠加多个 `-f` 时，后层的 `affinity: {}` 不会清除前层已有的硬反亲和。若已加载双节点示例，使用 `affinity: null` 恢复双副本默认软偏好，或用 `affinity: {podAntiAffinity: null}` 移除示例的 Pod 反亲和。更新策略独立合并，切换时一并核对渲染出的 `spec.strategy` 和 `spec.template.spec.affinity`。

**只有两台合适节点且要求硬反亲和时**，将[双节点示例](../config/examples/two-node-values.yaml)合入现场 values，替换选择器中的发布名。核实两台节点均满足标签、污点和资源需求。默认滚更会尝试先加一个 Pod，可能因没有第三台主机而停滞。示例允许先减少一个副本（`maxSurge: 0`、`maxUnavailable: 1`），更新期间将短暂只剩一个 Webhook 端点，可能换主。此时避免同时维护另一节点。需要维持两个可用副本时预留额外可调度节点。单副本不要照搬此策略。检查 Pod 所在节点、调度事件、准入往返和[主备接管](operations.md#多副本与故障接管)。

若要从前层的滚动更新切换到 `Recreate`，在后层写入 `strategy: {type: Recreate, rollingUpdate: null}`，显式清除继承的滚动参数。仅修改类型会保留旧参数，Chart 将拒绝渲染。`Recreate` 会先停止旧副本，期间 Webhook 可能没有可用端点，受保护的请求会被拒绝。

默认创建发布命名空间中的 `external-nat-controller`。自定义 `serviceAccount.name` 可改用其他专用名称。**首次安装即使用外管身份**时，先独立创建并核对同命名空间的专用 SA，再配置：

```yaml
serviceAccount:
  create: false
  name: nat-writer
```

Chart 仍管理权限绑定，渲染不会检查 SA 是否存在。外管 SA 须允许 Kubernetes 自动挂载 API 凭据。安装前检查 `kubectl -n external-nat-system get sa nat-writer -o jsonpath='{.automountServiceAccountToken}'`（按实际名称替换）。命令成功且字段为空表示采用默认行为。若为 `false`，当前 Chart 不会覆盖该设置，Pod 缺少集群内凭据将无法启动。请改用允许挂载的专用 SA，并核实准入策略未禁用 Pod 的凭据挂载。

核对 Pod、启动参数、Webhook 条件和所有绑定中的身份，并同步调整 LB 消费者准入和 CLI 的 `--requester`。VM 保持 `serviceAccount` 默认值，只设实际 `controllerUser`。切勿直接将上例用于接管已有 Helm SA，见下文。

### 仅源码构建

将[集群示例](../config/examples/cluster-values.yaml)或 [VM 示例](../config/examples/vm-values.yaml)复制为 `site-values.yaml`，按上节修改。集群内还须填写 `image.repository` 和唯一的 `image.tag`，源码默认的 `dev` 仅作占位。

从仓库根目录运行，按目标选择 amd64 或 arm64。镜像每次构建一个架构。为网关的 `@system` 校验指定审核过的公开 CA 包，默认路径为 `/etc/ssl/certs/ca-certificates.crt`，macOS 默认路径为 `/etc/ssl/cert.pem`，可用 `CA_BUNDLE` 覆盖。根证书更新后重建镜像。构建只产生本地制品。

```sh
chart=charts/external-nat-controller
manifests=bin/manifests
make linux ARCH=amd64
make image ARCH=arm64 IMAGE=local/external-nat-controller:review1 CA_BUNDLE=/etc/ssl/cert.pem
make manifests VALUES=./site-values.yaml
```

`make manifests` 调用 Helm，默认使用发布名 `external-nat` 和命名空间 `external-nat-system`。可通过 `NAT_NAMESPACE` 和 `MANIFEST_DIR` 覆盖命名空间和输出目录。检查 `bin/manifests/install.yaml` 中的身份、镜像、网关和证书配置。它由同目录的 `crds.yaml` 与 `resources.yaml` 顺序合并。渲染失败时不要使用上次产物。

## 仅全新环境初始化一次

先确认不存在历史设备责任、映射、Claim 或未决操作。若有历史或来源不明，转入[恢复流程](operations.md#claim-访问与初始化)，禁止重新初始化。创建专用命名空间，若已预建则核对后跳过第一行。

```sh
kubectl create namespace external-nat-system
kubectl -n external-nat-system create configmap external-nat-policy --from-literal='policy.yaml=defaultFamilies: [IPv4]'
kubectl -n external-nat-system create configmap external-nat-policy-snapshot --from-literal=claimRequester=none
```

[初始策略](../config/examples/policy.yaml)只指定默认 IPv4，不授权任何 VIP 类。管理员独立维护[源策略](api.md#策略-configmap)，仅对已保证端点不会提前复用的类显式授权 Independent。策略收窄可能导致撤权和清理。生效快照由 Controller 独占更新。两份 ConfigMap 均在安装清单之外，避免升级或重装重置授权。

## 首次安装

选择一种资源管理方式，保留完整 values 和所用版本。

**Helm** 会创建缺失的自有 CRD。已有 CRD 先按下节核对和更新。

```sh
helm install external-nat "$chart" -n external-nat-system -f ./site-values.yaml
```

**原生 YAML** 使用拆分清单，在 CRD 生效后再安装其余资源。

```sh
kubectl apply --server-side -f "$manifests/crds.yaml"
kubectl wait --for=condition=Established --timeout=90s -f "$manifests/crds.yaml"
kubectl apply -f "$manifests/resources.yaml"
```

任一步失败先停止处理后续步骤，检查冲突和权限。核对 CA 注入或自备信任链。集群内执行 `kubectl -n external-nat-system rollout status deployment/external-nat-controller`。VM 按[服务说明](../deploy/vm/README.md)启动并检查每个实例的 `/readyz`。确认[准入往返](operations.md#准入状态和故障处置)、写入 Lease 与策略快照正常后再接入业务。

## GitOps 管理边界

| 资源 | 管理方与删除影响 |
|---|---|
| Deployment、Service、Webhook、RBAC、可选 Certificate | 由 Helm 或清单管理方维护。删除 HelmRelease 可能触发卸载，停止上层 prune 不能保护被直接删除的 Release。 |
| Namespace、外管 SA、设备凭据、签发 CA | 独立供应和保护。删除命名空间会连同未列入 Chart 的运行记录一起删除。 |
| 源策略 ConfigMap、NATGateway、NATMapping | 管理员或业务方按授权声明，撤销声明前评估清理和设备影响。 |
| 策略快照、责任 Secret、Lease | 初始快照只创建一次，其后由 Controller 维护。排除在持续覆盖、prune 和重装清理之外。 |
| LB Claim CRD 和共享准入 | 由 LB 管理方维护。Chart 开启 Claim 后管理专属消费者 RBAC，勿重复应用同名授权清单。 |

先准备身份、策略及证书依赖，再安装 Controller，待准入和身份核验通过后开放业务。Helm 默认将发布历史写入同命名空间的 Secret，也会落入[控制器权限范围](operations.md#controller-权限边界)。Flux 新装可独立设置 [storageNamespace](https://fluxcd.io/flux/components/helm/helmreleases/#storage-namespace)。已有 Release 改存储位置可能触发卸载重装，不作为普通升级操作。

## 升级和重装

**从 1.0.0 升级前检查身份**。1.1.0 Chart 和 Controller 均拒绝任意命名空间中名为 `default` 的 ServiceAccount，独立模式和 Claim 模式均适用。`default` 命名空间内的专用 SA 仍可使用。旧 VM 若使用默认 SA，先保留旧版本、原身份及权限，按[协作退出流程](operations.md#claim-访问与初始化)核清历史责任，完成身份交接后再升级。无法核清时暂停升级，禁止直接替换 requester 或重置快照。

1. 核对原命名空间、网关 UID、认证身份、Claim 请求者、未决轮次与备份。用目标版本及复核过的完整 values 重新渲染，比较变更。禁止覆盖源策略、快照、映射 Secret 或清空状态。
2. 两种方式都先执行上面的 CRD 应用与等待命令。仅更新三个自有 CRD。发生字段所有权冲突先核查，禁止强制接管。Helm 升级不会自动升级 CRD。
3. 执行 `helm upgrade external-nat "$chart" -n external-nat-system -f ./site-values.yaml` 或重新应用目标版 `resources.yaml`。VM 逐台替换程序。检查就绪、旧主排空、未决记录和既有映射。失败时保留责任记录，核对兼容性后再回退程序，勿盲目降级 CRD。
4. 临时停机保留准入注册和权限，注意受保护操作可能阻塞。重装沿用原命名空间、身份和策略，跳过初始化。不要删除命名空间、CRD、共享 Claim 资源或对完整清单执行批量删除。卸载会移除准入与权限，不能代替网关退役和撤权。

切换部署方式前核实身份的生命周期。Helm 从集群内切到 VM 会移除原先管理的 ServiceAccount，不能直接切换并假设旧凭据继续有效。先保证原身份独立存续，或按[协作退出流程](operations.md#claim-访问与初始化)核清旧责任后再换身份。原生 YAML 的 apply 会留下目标清单已移除的资源。切换时停用旧实例并复核残留授权。退出 Claim 后确认快照标记回到 `none`，核对并撤销遗留的 `external-nat-claim-consumer` ClusterRoleBinding 和专用 ClusterRole。

**身份移交**。修改 SA 名称或从创建切到引用时，Helm 可能删除旧对象。同名重建会改变 UID 并影响关联令牌，SelfSubjectReview 核对用户名不能证明 UID 连续。Chart 不自动移交所有权。需要保留原身份时先核实旧清单的删除行为、对象归属、UID 和凭据存续，无法保证时保持原方式。VM 转回集群内也须先核实实际 SA 所在命名空间、身份、权限和证书入口，已有外管 SA 使用引用方式。切换期间停止新申请、排空并隔离旧实例，沿用原 Lease 与责任记录，逐项复核接管。

撤销试点业务时按正常流程删除对应 Mapping 并等待设备清理与 Claim 释放。临时停机、升级回退和部署方式切换均保留恢复依据。永久退役不可逆，完整卸载前须另行确认设备退役、残余责任、旧主和授权清理。
