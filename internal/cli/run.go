package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/claim"
	"external-nat.clemon.icu/controller/internal/journal"

	auth "k8s.io/api/authorization/v1"
	core "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Only these local messages may be emitted verbatim. Kubernetes errors can
// include request bodies, admission responses and credential file paths.
type problem string

func (p problem) Error() string { return string(p) }
func diagnostic(err error) error {
	var p problem
	switch {
	case err == nil:
		return nil
	case errors.As(err, &p):
		return p
	case apierrors.IsForbidden(err):
		return problem("权限不足，请检查调用者对目标资源的 Kubernetes 权限")
	case apierrors.IsUnauthorized(err):
		return problem("Kubernetes 身份认证失败")
	case apierrors.IsNotFound(err):
		return problem("未找到目标资源，请核对名称和命名空间")
	case meta.IsNoMatchError(err):
		return problem("未注册所需的资源类型，请检查 CRD")
	case apierrors.IsInvalid(err), apierrors.IsBadRequest(err):
		return problem("API 拒绝了请求，请核对参数、确认范围和准入条件")
	case errors.Is(err, context.Canceled):
		return problem("操作已中断")
	case errors.Is(err, context.DeadlineExceeded), apierrors.IsTimeout(err):
		return problem("Kubernetes 请求超时")
	default:
		return problem("请求失败，请检查集群连接、权限和资源状态")
	}
}

func connect(o *options) (client.Client, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	rules.ExplicitPath = o.kubeconfig
	raw, err := rules.Load()
	if err != nil {
		return nil, problem("无法读取 kubeconfig")
	}
	// Never fall back to the Pod identity when a caller's context is missing.
	if o.kubeContext != "" {
		raw.CurrentContext = o.kubeContext
	}
	if raw.CurrentContext == "" || raw.Contexts[raw.CurrentContext] == nil {
		return nil, problem("找不到 kubeconfig 上下文")
	}
	config := clientcmd.NewNonInteractiveClientConfig(*raw, raw.CurrentContext, &clientcmd.ConfigOverrides{}, rules)
	if o.resource == "mapping" && !o.all && o.namespace == "" {
		o.namespace, _, err = config.Namespace()
		if err != nil || len(validation.IsDNS1123Label(o.namespace)) != 0 {
			return nil, problem("当前命名空间无效")
		}
	}
	cfg, err := config.ClientConfig()
	if err != nil {
		return nil, problem("kubeconfig 客户端配置无效")
	}
	cfg.Timeout = 15 * time.Second
	cfg.WarningHandler = rest.NoWarnings{}
	s := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{core.AddToScheme, auth.AddToScheme, api.AddToScheme} {
		if err := add(s); err != nil {
			return nil, err
		}
	}
	claim.AddToScheme(s)
	return client.New(cfg, client.Options{Scheme: s})
}

type Runner struct {
	ReadCleanupReviews journal.ReadReviews
}

func (r Runner) Run(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer, interactive bool) error {
	o, err := parse(args)
	if err != nil {
		return err
	}
	if o.help {
		_, err = fmt.Fprint(out, usage)
		return diagnostic(err)
	}
	if !o.readOnly() && !o.yes && !interactive {
		return problem("非交互操作必须显式提供对应的确认 ID 或异常 ID 和 --yes")
	}
	c, err := connect(&o)
	if err != nil {
		return diagnostic(err)
	}
	if o.readOnly() {
		return diagnostic(query(ctx, c, o, out))
	}
	return diagnostic(r.submit(ctx, c, o, in, out, stderr))
}
