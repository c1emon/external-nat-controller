# Webhook 证书与轮换

[控制器](../cmd/controller/main.go)在 9443 端口提供 HTTPS。每个副本通过 `--cert-dir=/etc/external-nat/tls` 读取 `tls.crt`（PEM 叶证书在前，后接中间证书）和匹配的 `tls.key`。限制私钥读取权限，仅向控制器和负责更新的身份开放。不要把私钥放进 Helm values、仓库或日志。

## 确定证书身份

| [Chart](../charts/external-nat-controller/values.yaml) 配置 | API Server 访问方式 | 服务端证书 SAN |
| --- | --- | --- |
| 留空 `webhook.url` | Service 443 转发至 9443 | DNS 名 `external-nat-webhook.<发布命名空间>.svc` |
| `webhook.url=https://admission.example.test:9443` | 直连指定入口，Chart 追加 `/validate` | DNS 名 `admission.example.test`。使用 IP 地址时填写 IP SAN |

所有副本应使用同一套证书和信任配置。确认证书在有效期内，允许服务端认证。VM 模式还需设置与实际认证身份相符的 `controllerUser`。

## 选择证书来源

- **cert-manager**。默认使用发布命名空间中已有的 `Issuer/external-nat-webhook-ca`，可用 `webhook.certManager.issuerKind` 和 `issuerName` 指定其他签发者。Chart 声明 `Certificate/external-nat-webhook-tls`，由 cert-manager 维护同名 Secret。需要签发者提供可注入的 CA，且 cainjector 已运行。确认 Certificate 就绪、注册对象 `external-nat-webhook` 的每个 `clientConfig.caBundle` 均已注入预期信任链。不要同时设定 `webhook.caBundle`。
- **自备证书**。使用 `--set webhook.certManager.enabled=false --set-file webhook.caBundle=ca.pem`，提供 PEM 信任根，Chart 负责编码。管理员另行准备服务端证书和私钥。集群内可使用独立维护的 TLS Secret，VM 可直接使用本地文件。

Pod 将 Secret **整目录只读挂载**到证书目录，避免 `subPath` 固定旧文件。VM 由运维系统安全分发文件，先在同一文件系统暂存并核对证书对，再分别重命名覆盖，或原子切换版本目录软链接。使用 cert-manager 的 VM 也需安排每次续签后的分发。Chart 不负责向 VM 传输私钥。

## 签发权限与启动顺序

Controller 通过文件使用叶证书私钥。当前[命名空间 Role](operations.md#controller-权限边界)同时允许读写同命名空间的所有 Secret，元数据监听和只读挂载都不会收窄 API 权限。不要把签发 CA 私钥放在这里。使用外部签发者，或将专用 [CA ClusterIssuer](https://cert-manager.io/docs/configuration/ca/) 的私钥保存在受保护的集群资源命名空间（默认 `cert-manager`，核实实际配置）。

先准备 cert-manager、cainjector 和签发限制，再启用签发者。限制 Certificate 和 CertificateRequest 的创建、修改及审批权限，核实其他命名空间不能使用该签发者，并约束允许的服务身份、SAN 和叶证书用途。仅指定 ClusterIssuer 名称不能限制签发范围，参见[请求审批](https://cert-manager.io/docs/policy/approval/)。

确认签发者就绪后配置 `webhook.certManager.issuerKind: ClusterIssuer` 和实际 `issuerName`，再安装 Chart。依次核对 Certificate、叶证书投影、CA 注入、各副本就绪和 API Server 准入往返，之后再开放业务。期间保留 `failurePolicy: Fail`。

## 续签和 CA 迁移

controller-runtime v0.25.3 默认监听文件事件并每 10 秒轮询。初次加载缺失或错配的证书对会阻止启动。运行中读取或配对失败时继续使用上次成功加载的证书对，修正文件后新连接可切换。仅更新中间链而保留相同叶证书和密钥可能无法触发替换，更新链时一并重签叶证书。轮询间隔不包括 Secret 投影、分发或注册传播时间。

同一 CA 续签时，提前分发并逐副本验证即可。更换 CA 时按以下顺序操作。

1. 保留旧证书对和旧 CA，先让所有注册项同时信任新旧 CA。自备模式将两份 PEM 合并后更新 `webhook.caBundle`。自动注入模式先确认注入源能持续提供双 CA，避免直接修改会被覆盖的注册字段。若签发者不能提供重叠信任，先安排独立管理的证书与信任来源并保留原 Secret，再迁移。不要直接切换签发者或删除仍在使用的 Certificate。
2. 确认信任更新已传播，再分发新证书对。逐端点用新连接和仅含新 CA 的信任文件检查，确认每个副本实际提供新证书，检查 API Server 准入往返。失败时保留双 CA，恢复仍有效的旧证书对并复核。
3. 所有副本和入口都完成切换且不再需要旧证书回退后，移除旧 CA，再次检查实际准入往返。

## 核验与边界

本机 `StartedChecker` 确认 TLS 可以握手，跳过证书信任校验。能够加载的密钥对仍可能已过期、SAN 错误或不受信任。API Server dry-run 可能命中另一副本或复用已有连接。即使探测成功，也要从可达位置逐个核验每个副本及统一入口。

例如，将 `endpoint` 设为单个副本地址和端口，将 `host` 设为期望的 Service DNS 名或 URL 主机名，`ca.pem` 使用目标信任根。

```sh
openssl s_client -connect "$endpoint" -servername "$host" \
  -verify_hostname "$host" -verify_return_error -CAfile ca.pem </dev/null
```

使用 IP SAN 时去掉 `-servername` 并将 `-verify_hostname` 换为 `-verify_ip`。检查命令退出状态、验证结果、证书身份和有效期。

本地执行 `go test -count=1 -tags=integration -run '^TestWebhookTLS$' ./internal/controller`。该测试用回环 TLS 和临时文件模拟投影目录切换与 VM 文件替换，覆盖冷启动错配、运行中错配、无重启恢复、双 CA、错误主机名和客户端时钟前移后的过期拒绝。

[M5A 原候选](m5a.md)在隔离环境验证了集群内双副本和 VM 入口的准入往返，并确认轮换自备 TLS Secret 后两个原 Pod 都提供了新证书。该记录未覆盖 cert-manager 自动签发与 CA 注入，也不代表后续制品已联验。
