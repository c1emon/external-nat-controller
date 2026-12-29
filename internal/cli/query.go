package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"text/tabwriter"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/controller"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"
)

func addClaims(s *runtime.Scheme) {
	gv := schema.GroupVersion{Group: "incus-lb.clemon.icu", Version: "v1alpha1"}
	s.AddKnownTypes(gv, &controller.VIPReservationClaim{}, &controller.VIPReservationClaimList{})
	metav1.AddToGroupVersion(s, gv)
}

// Only projected fields enter a view. Never serialize Kubernetes objects,
// annotations, condition messages, incident evidence or controller bindings.
type view map[string]any

func query(ctx context.Context, c client.Client, o options, out io.Writer) error {
	var obj client.Object
	var list client.ObjectList
	var columns, namespace string
	switch o.resource {
	case "gateway":
		obj, list = &api.NATGateway{}, &api.NATGatewayList{}
		columns = "name ready stale compatibility paused retiring retired reason"
	case "action":
		obj, list = &api.NATGatewayAction{}, &api.NATGatewayActionList{}
		columns = "name gateway action phase result reason"
	case "mapping":
		obj, list = &api.NATMapping{}, &api.NATMappingList{}
		if !o.all {
			namespace = o.namespace
		}
		columns = "namespace name gateway service confirmed/attempted waiting status lastCheckedAt reason incomplete listed unexpanded lowerBound"
		if o.expand {
			columns = "namespace name requestGroup group family mode address protocol externalPort targetAddress targetPort kind eligible configSynced applied runtimeVerified previouslyConfirmed lastAppliedAt lastCheckedAt reason claimState reservationMode desiredMode decisionReason status incomplete listed unexpanded lowerBound"
		}
	case "claim":
		obj, list = &controller.VIPReservationClaim{}, &controller.VIPReservationClaimList{}
		columns = "name serviceUID vip protocol servicePort intent result reason"
	default:
		return problem("未知资源")
	}
	detail := o.verb == "describe"
	rows := []view{}
	project := func(x runtime.Object) error {
		switch v := x.(type) {
		case *api.NATGateway:
			rows = append(rows, gatewayView(v, detail))
		case *api.NATGatewayAction:
			rows = append(rows, actionView(v, detail))
		case *api.NATMapping:
			rows = append(rows, mappingViews(v, detail, o.expand)...)
		case *controller.VIPReservationClaim:
			if !controller.ClaimBelongsTo(v, o.requester) {
				if detail {
					return problem("该申请不属于当前消费者")
				}
				return nil
			}
			rows = append(rows, claimView(v, detail))
		}
		return nil
	}
	if detail {
		if err := c.Get(ctx, client.ObjectKey{Name: o.name, Namespace: namespace}, obj); err != nil {
			return err
		}
		if err := project(obj); err != nil {
			return err
		}
	} else {
		if err := c.List(ctx, list, client.InNamespace(namespace)); err != nil {
			return err
		}
		if err := meta.EachListItem(list, project); err != nil {
			return err
		}
	}
	return renderViews(out, o.output, columns, rows, detail)
}

func printAction(out io.Writer, format string, a *api.NATGatewayAction) error {
	return renderViews(out, format, "", []view{actionView(a, true)}, true)
}

func renderViews(out io.Writer, format, columns string, rows []view, detail bool) error {
	var data any = rows
	if detail {
		data = rows[0]
	}
	switch format {
	case "json":
		return json.NewEncoder(out).Encode(data)
	case "yaml":
		b, err := yaml.Marshal(data)
		if err != nil {
			return err
		}
		_, err = out.Write(b)
		return err
	}
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	if detail {
		keys := make([]string, 0, len(rows[0]))
		for k := range rows[0] {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if entries, ok := rows[0][k].([]view); ok && len(entries) > 0 {
				for i, entry := range entries {
					fmt.Fprintf(w, "%s[%d]\t%s\n", k, i, cell(entry))
				}
				continue
			}
			fmt.Fprintf(w, "%s\t%s\n", k, cell(rows[0][k]))
		}
	} else {
		keys := strings.Fields(columns)
		for i, k := range keys {
			if i > 0 {
				fmt.Fprint(w, "\t")
			}
			if k == "confirmed/attempted" {
				k = "confirmed"
			}
			fmt.Fprint(w, strings.ToUpper(camelBoundary.ReplaceAllString(k, "$1-$2")))
		}
		fmt.Fprintln(w)
		for _, r := range rows {
			for i, k := range keys {
				if i > 0 {
					fmt.Fprint(w, "\t")
				}
				v := r[k]
				if k == "confirmed/attempted" && r["confirmed"] != nil {
					v = fmt.Sprintf("%v/%v", r["confirmed"], r["attempted"])
				}
				fmt.Fprint(w, cell(v))
			}
			fmt.Fprintln(w)
		}
	}
	return w.Flush()
}

var camelBoundary = regexp.MustCompile("([a-z])([A-Z])")
var reasonPattern = regexp.MustCompile("^[A-Za-z][A-Za-z0-9_]{0,95}$")

func reasonCode(s string) string {
	if s != "" && !reasonPattern.MatchString(s) {
		return "Unknown"
	}
	return s
}

func cell(v any) string {
	if v == nil || v == "" {
		return "-"
	}
	b, _ := json.Marshal(v)
	return strings.Trim(string(b), "\"")
}
