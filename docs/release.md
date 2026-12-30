# 制品与发布手册

## Controller 1.1.0

2026-12-30，[Controller 1.1.0](https://github.com/c1emon/external-nat-controller/releases/tag/v1.1.0) 正式发布，标签指向 `e136c76b26384caef56509c6ddaac781616b7d09`。沿用 [OPNsense 插件 1.0.0](https://github.com/c1emon/opnsense-external-nat/releases/tag/v1.0.0) 和 LB v0.4.0。升级前请先[核对身份与清理责任](install.md#升级和重装)。

| 制品 | SHA256 |
| --- | --- |
| `SHA256SUMS` 文件 | `5cde4fdd91dd2933c209c52911b81e455ac6bb80fe7b075dbdc59ce0ed499988` |
| 镜像索引 `ghcr.io/c1emon/external-nat-controller:v1.1.0` | `663ba23556ba9da2c99804bdf87d6f9e35d021dc3f811a09f4aca3c3c6dda7d2` |
| Helm OCI Manifest `oci://ghcr.io/c1emon/charts/external-nat-controller` 版本 `1.1.0` | `da9255f96e145145375d38541333fabb981b247d0ea32eb25af3b01fac76c93c` |

[发布工作流](https://github.com/c1emon/external-nat-controller/actions/runs/52720265169)复用[定向验收](m5a.md#controller-110)通过的原制品。发布后核对了 13 份附件的 ID、名称及摘要。匿名读取的 linux/amd64、linux/arm64 镜像索引与公开 OCI 归档内的索引逐字节一致，匿名拉取的 Chart 包与验收摘要一致。固定仓库版本时使用上表的索引或 Manifest 摘要，校验下载文件时使用 `SHA256SUMS` 中对应文件的摘要。

## Controller 1.0.0

2026-12-30，[Controller 1.0.0](https://github.com/c1emon/external-nat-controller/releases/tag/v1.0.0) 正式发布，配对 [OPNsense 插件 1.0.0](https://github.com/c1emon/opnsense-external-nat/releases/tag/v1.0.0)。13 份公开附件与 [M5A 定向补验](m5a.md)制品一致。已匿名拉取并核对以下 GHCR 制品。

- 镜像 `ghcr.io/c1emon/external-nat-controller:v1.0.0`，支持 linux/amd64 和 linux/arm64。
- Helm Chart `oci://ghcr.io/c1emon/charts/external-nat-controller`，版本 `1.0.0`。

[本次工作流](https://github.com/c1emon/external-nat-controller/actions/runs/52651968792)完成镜像和 Chart 发布后，更新 GitHub Release 时收到 HTTP 403。维护者随后通过本地 GitHub CLI 公开原草稿，未重新构建。该次运行保留失败状态。

## 版本核对

[工作流](../.github/workflows/release.yml)仅供默认分支手动触发。下文用 1.1.0 演示本地打包。正式版本已发布，后续发布须选择未使用的新版本并更新 Chart 和发行说明模板。

[Gateway API v1](gateway-api.md) 定版提交为 `f993a8e04e46499668cffcdb8cef836fcb0897e0`，与首版使用的 v1-d2 线上兼容。两端独立发布。协议未变时可沿用已发布的插件包，记录其版本、摘要、配对 Controller 及实际验证范围，无需重建插件。

仓库中的[英文发行说明](release-notes.md)是 `prepare` 使用的草稿模板，必须保留 `Pending M5A`。验收通过后只在 GitHub 草稿正文中替换占位符。各版本的最终说明见对应的 GitHub Release。

源 Chart.version 指定基础版本 1.1.0。打包输入为 v1.1.0 或 v1.1.0-rc.N，其他基线在编译前拒绝。版本参数写入镜像标签、Chart appVersion、Krew 清单和两端二进制。Chart 包版本不带 v。源码直接构建的二进制和默认镜像标签保留 dev。

无需集群凭据即可运行 `controller --version` 和 `kubectl ext-nat --version`。打包时检查本机能直接运行的归档程序。在 Linux amd64 发布作业核对两种程序，其他架构按实际运行环境复核。版本号不替代 SHA256 和配对记录。

## 本地制品

在仓库根目录使用 go.mod 指定的 Go、Bash、tar、Helm（本地验证 4.3.3）、Docker Buildx、OpenSSL、jq、skopeo 和 sha256sum。使用干净的公共 CA 证书集合，必要时指定 CA_BUNDLE。以下命令只生成本地制品，不创建远程草稿。请使用全新的输出目录，先核对当前源码和工作树状态。

```sh
set -eu
tag=v1.1.0
bash hack/release.sh "$tag" dist
bash hack/image.sh dist dist/controller-image.oci.tar
(cd dist && sha256sum controller-image.oci.tar >> SHA256SUMS)
digest=$(sha256sum dist/SHA256SUMS | cut -d' ' -f1)
bash hack/verify-release.sh dist "$tag" "$digest"
```

| 附件 | 用法 |
| --- | --- |
| controller-linux-{amd64,arm64}.tar.gz | 解压对应架构的 controller、systemd 单元、环境文件样例和 VM values，按[部署说明](install.md)核实路径与权限 |
| controller-image.oci.tar | 从上述两份程序构建，含两个 Linux 平台。供候选验证及原样推送，使用支持 OCI 索引的工具读取 |
| kubectl-ext_nat-{linux,darwin}-{amd64,arm64}.tar.gz、ext-nat.yaml | 解压到 PATH 或使用本地 Krew 清单。正式公开前用下列离线参数 |
| external-nat-controller-1.1.0.tgz | Helm Chart 版本去掉 v，镜像标签保留 v。集群内指定 gateway。VM 模式将 Chart 的 gateway 留空，在每台 VM 的 controller.env 中设置 GATEWAY |
| crds.yaml、resources.yaml、install.yaml | 三个自有 CRD、示例资源、二者合并清单。默认双副本、cert-manager、独立模式。务必替换示例网关 edge 并核实准入与证书。升级先单独处理 CRD |
| SHA256SUMS | 其余 12 份附件的摘要。批准前另核对工作流摘要中的 SHA256SUMS 自身摘要 |

只使用发布附件时，按[集群与 VM 安装步骤](install.md#从发布附件安装)校验所选文件、配置集群资源和初始化策略。VM 的 Controller 位于压缩包根目录，按[服务安装步骤](../deploy/vm/README.md#首次安装)安装。

在同一平台分别使用独立 PATH 和 KREW_ROOT 进行安装，避免已有插件影响结果。以下以 macOS arm64 为例，需已安装 kubectl 和 Krew。

```sh
tmp=$(mktemp -d)
tar -xzf dist/kubectl-ext_nat-darwin-arm64.tar.gz -C "$tmp" kubectl-ext_nat
PATH="$tmp:$PATH" kubectl ext-nat --help
export KREW_ROOT="$tmp/krew"
kubectl krew install --no-update-index --manifest=dist/ext-nat.yaml --archive=dist/kubectl-ext_nat-darwin-arm64.tar.gz
PATH="$KREW_ROOT/bin:$PATH" kubectl ext-nat --help
```

## 准备草稿

1. 确认仓库为 c1emon/external-nat-controller，默认分支受保护。LB 与插件均从公开仓库按提交检出，使用 Actions 默认只读权限，不另配跨仓令牌。固定 LB v0.4.0（9094364）的 config/claims 和相邻 config/examples。PHP 联测固定插件 `a038648`。运行前确认该提交在插件远程仓库可读，与配对插件包的源码一致。若插件配对有变化，更新工作流固定提交并重新核对。仅在需要发布新插件时，才按插件仓独立发布手册生成 pkg 草稿。
2. 在 GitHub 的 `release` 环境中仅允许分支 `main`，不允许同名标签。单人维护时将仓库所有者 `c1emon` 设为必需审批人，关闭 Prevent self-review，禁止管理员绕过环境保护。维护者可以手动批准自己发起的 `publish` 作业。生成草稿的 `prepare` 流程不使用此环境。
3. 环境分支限制与仓库的 `main` 分支保护分别配置。核实 Actions 对两个 GHCR 包的写入权限，确保只有受信发布作业写入，禁止并发人工改写。两仓发布作业使用干净、无额外登录行为的交互式 zsh。
4. 选择 prepare 和 vX.Y.Z 或 vX.Y.Z-rc.N，主版本从 1 开始。测试作业只读，运行单测、竞态检测、vet、[VM 启动参数检查](../deploy/vm/check.sh)、envtest 和六项单列 PHP 联测（含 Resume），生成制品。独立草稿作业复验摘要，检查同名标签和 Release，再上传附件。记录运行、提交、草稿数字 ID 和摘要。上传失败时人工检查可能残留的草稿。
5. 从草稿下载到空目录，使用独立记录的摘要执行 verify-release.sh，确认内容和同平台两种 CLI 安装。申请 M5A 授权，用同一批候选完成联合验收。按[英文发行说明模板](release-notes.md)逐项替换 `Pending M5A`，写入实际插件配对、平台、环境、限制、升级恢复步骤和验收记录。发布作业在下载和公开前都会拒绝保留该标记的草稿。保持默认分支提交不变，若已前进则重新准备并评估复验范围。

## 经批准后发布

1.0.0 曾特许草稿指向 `5fb8a39`，发布时默认分支已到 `676e00b`，两者的 `.github/workflows/release.yml` 不同。按 [GitHub 更新 Release 的权限规则](https://docs.github.com/en/rest/releases/releases#update-a-release)，这种目标需要工作流写权限，内置 `GITHUB_TOKEN` 无法获得该权限。省略 PATCH 的目标字段仍会检查草稿原目标。

现已移除旧提交例外。创建草稿前核对默认分支和触发提交。下载和公开时均要求草稿目标、触发提交与实时默认分支 HEAD 相同。若目标已过期，停止发布，先核清已有草稿、标签和 GHCR 制品。已有公开制品时保留原版本，改用新补丁版本重新准备和验收。禁止直接把旧制品改指新提交。

- M5A 通过且另获正式发布授权后，选择 publish，输入相同 tag、draft_id 和 approved_sha256（已验收的 SHA256SUMS 文件摘要）。环境审批人复核提交、摘要、配对及授权。作业下载指定草稿，复验附件和 GitHub 记录的摘要，不重新构建。
- 同时检查 ghcr.io/c1emon/external-nat-controller 和 ghcr.io/c1emon/charts/external-nat-controller 的版本。仅明确不存在才推送，已有内容须与候选一致。回读镜像索引及 Chart，重新核对草稿再公开 GitHub Release。仅发布新版插件时才需其负责人单独批准。复用已发布的插件时，核对版本和包摘要即可，无需重新发布插件。
- 每次写入镜像、Chart 以及公开 Release 前，作业通过 GitHub GraphQL 查询当前默认分支名与 HEAD，分别比对发布触发时的 `GITHUB_REF` 和 `GITHUB_SHA`。查询失败、结果不完整或不匹配均停止。查询与写入之间仍可发生变化，审批至发布完成期间应暂停默认分支变更。可用 `bash hack/registry-test.sh` 离线回归这些检查。
- 两个包与 Release 无法原子发布。中断时记录已经公开的内容，排除权限或网络问题后仅重试原草稿。内容冲突、分支变化或已出现标签时停止并人工核对，禁止覆盖已有版本。已发布版本的问题用新补丁版本处理。
- 公开后核实标签实际指向、Release 状态、下载权限、全部附件摘要和两种安装。使用公开 URL 验证 Krew 下载，按正式地址拉取两个平台镜像及 Chart 并比对。记录结果和适用范围。
