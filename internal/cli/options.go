// Package cli implements the kubectl ext-nat plugin.
package cli

import (
	"io"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"external-nat.clemon.icu/controller/internal/claim"

	"github.com/spf13/pflag"
	"k8s.io/apimachinery/pkg/util/validation"
)

type options struct {
	resource, verb, name, namespace, output                 string
	kubeconfig, kubeContext, controllerNamespace, requester string
	group, confirmationID, entry                            string
	incidents                                               []string
	all, expand, yes, firewall, wait, help                  bool
	timeout                                                 time.Duration
}

const usage = `kubectl ext-nat <资源> <命令> [名称] [选项]
kubectl ext-nat --version
  gateway|mapping|claim|action list
  gateway|mapping|claim|action describe NAME
  claim status [--controller-namespace NAME] [--requester USER]
  gateway confirm-capabilities|freeze|unfreeze NAME [--confirmation-id ID --yes]
  gateway resume|retire|confirm-isolation NAME [--incident-id ID --yes]
  mapping confirm-cleanup NAME --entry ENTRY
  mapping confirm-cleanup NAME --incident-id ENTRY=ID [--incident-id ENTRY=ID ...] --yes

查询和操作支持 -o table|json|yaml、--kubeconfig FILE、--context NAME。
mapping 支持 -n NAMESPACE，mapping list 支持 -A 和 --expand。
claim 使用 --requester 指定控制器 ServiceAccount 用户名。
claim status 只展示退出相关观察，不能据此撤权。默认使用指定命名空间的 external-nat-controller。
freeze 和 unfreeze 可指定 --group NAME 或 --firewall，省略时作用于整个网关。
清理确认可用 --controller-namespace 指定记录所在命名空间。
变更默认在终端交互确认，非交互必须指定对应 ID 和 --yes。
默认等待 2m，可用 --timeout 5m 或 --wait=false。超时后先用 action describe 核实原操作。
`

func validID(s string) bool {
	return s != "" && len(s) <= 128 && utf8.ValidString(s) && !strings.Contains(s, "*") && strings.IndexFunc(s, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }) < 0
}
func (o options) claimStatus() bool { return o.resource == "claim" && o.verb == "status" }
func (o options) readOnly() bool    { return o.verb == "list" || o.verb == "describe" || o.claimStatus() }

// Reject accidental overrides, especially of the context and freeze scope.
type singleFlag struct {
	pflag.Value
	seen bool
}

func (f *singleFlag) Set(value string) error {
	if f.seen {
		return problem("选项不能重复")
	}
	f.seen = true
	return f.Value.Set(value)
}

func parse(args []string) (o options, err error) {
	if len(args) == 0 || args[0] == "help" {
		o.help = true
		return
	}
	f := pflag.NewFlagSet("ext-nat", pflag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.BoolVarP(&o.help, "help", "h", false, "")
	f.StringVar(&o.kubeconfig, "kubeconfig", "", "")
	f.StringVar(&o.kubeContext, "context", "", "")
	f.StringVarP(&o.output, "output", "o", "table", "")
	f.StringVarP(&o.namespace, "namespace", "n", "", "")
	f.BoolVarP(&o.all, "all-namespaces", "A", false, "")
	f.BoolVar(&o.expand, "expand", false, "")
	f.StringVar(&o.controllerNamespace, "controller-namespace", "external-nat-system", "")
	f.StringVar(&o.requester, "requester", "system:serviceaccount:external-nat-system:external-nat-controller", "")
	f.StringVar(&o.group, "group", "", "")
	f.BoolVar(&o.firewall, "firewall", false, "")
	f.StringVar(&o.entry, "entry", "", "")
	f.StringVar(&o.confirmationID, "confirmation-id", "", "")
	f.StringArrayVar(&o.incidents, "incident-id", nil, "")
	f.BoolVar(&o.yes, "yes", false, "")
	f.BoolVar(&o.wait, "wait", true, "")
	f.DurationVar(&o.timeout, "timeout", 2*time.Minute, "")
	f.VisitAll(func(flag *pflag.Flag) {
		if flag.Name != "incident-id" {
			flag.Value = &singleFlag{Value: flag.Value}
		}
	})
	if f.Parse(args) != nil {
		return o, problem("参数无法解析，请查看 --help")
	}
	if o.help {
		return o, nil
	}
	o.resource, o.verb, o.name = f.Arg(0), f.Arg(1), f.Arg(2)
	bad := problem("命令、名称或参数组合无效，请查看 --help")
	switch o.resource {
	case "gateway", "mapping", "claim", "action":
	default:
		return o, bad
	}
	if o.verb == "list" || o.claimStatus() {
		if f.NArg() != 2 {
			return o, bad
		}
	} else if f.NArg() != 3 || len(validation.IsDNS1123Subdomain(o.name)) != 0 {
		return o, bad
	}
	if o.output != "table" && o.output != "json" && o.output != "yaml" {
		return o, bad
	}
	if f.Changed("context") && o.kubeContext == "" || f.Changed("kubeconfig") && o.kubeconfig == "" {
		return o, bad
	}
	if f.Changed("namespace") && (o.resource != "mapping" || o.all || len(validation.IsDNS1123Label(o.namespace)) != 0) {
		return o, bad
	}
	if (f.Changed("all-namespaces") || f.Changed("expand")) && (o.resource != "mapping" || o.verb != "list") {
		return o, bad
	}
	if f.Changed("requester") && (o.resource != "claim" || !claim.ValidRequester(o.requester)) {
		return o, bad
	}
	cleanup := o.resource == "mapping" && o.verb == "confirm-cleanup"
	if f.Changed("entry") && !cleanup || f.Changed("controller-namespace") && !cleanup && !o.claimStatus() || len(validation.IsDNS1123Label(o.controllerNamespace)) != 0 {
		return o, bad
	}
	if o.claimStatus() && !f.Changed("requester") {
		o.requester = "system:serviceaccount:" + o.controllerNamespace + ":external-nat-controller"
	}
	if (f.Changed("group") || f.Changed("firewall")) && (o.verb != "freeze" && o.verb != "unfreeze" || f.Changed("group") && (f.Changed("firewall") || len(validation.IsDNS1123Label(o.group)) != 0) || f.Changed("firewall") && !o.firewall) {
		return o, bad
	}
	if o.readOnly() {
		for _, k := range []string{"yes", "wait", "timeout", "incident-id", "confirmation-id"} {
			if f.Changed(k) {
				return o, bad
			}
		}
		return o, nil
	}
	if o.timeout <= 0 || (!cleanup && o.resource != "gateway") {
		return o, bad
	}
	switch o.verb {
	case "confirm-capabilities", "freeze", "unfreeze":
		if len(o.incidents) != 0 || f.Changed("confirmation-id") != o.yes || o.yes && !validID(o.confirmationID) {
			return o, problem("非交互操作必须同时指定 --confirmation-id ID 和 --yes")
		}
	case "resume", "retire", "confirm-isolation":
		if f.Changed("confirmation-id") || len(o.incidents) > 1 || len(o.incidents) == 1 && !validID(o.incidents[0]) || o.yes && len(o.incidents) != 1 {
			return o, problem("非交互操作必须同时指定 --incident-id ID 和 --yes")
		}
	case "confirm-cleanup":
		if !cleanup {
			return o, bad
		}
		if len(o.incidents) > 256 {
			return o, problem("每次最多确认 256 项，请拆批")
		}
		if f.Changed("confirmation-id") || o.yes && (f.Changed("entry") || len(o.incidents) == 0) || !o.yes && (len(o.incidents) > 0 || !validID(o.entry)) {
			return o, problem("交互确认请指定 --entry，批量确认请使用 --incident-id 入口=异常 --yes")
		}
	default:
		return o, bad
	}
	return o, nil
}
