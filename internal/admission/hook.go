package admission

import (
	"context"
	"encoding/json"
	"errors"
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	m "external-nat.clemon.icu/controller/internal/mapping"
	v1 "k8s.io/api/admission/v1"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"reflect"
	"sigs.k8s.io/controller-runtime/pkg/client"
	a "sigs.k8s.io/controller-runtime/pkg/webhook/admission"
	"strings"
)

var errChanged = errors.New("dependency changed")

type Hook struct {
	Capacity   func(context.Context, *api.NATMapping, int64) bool
	Reader     client.Reader
	Policy     func(context.Context) *m.Policy
	Controller string
	Protect    func(context.Context, a.Request) bool
}

func Historical(ctx context.Context, r client.Reader, o client.Object, kind string) (bool, error) {
	var u unstructured.Unstructured
	u.SetGroupVersionKind(api.GroupVersion.WithKind(kind))
	if e := r.Get(ctx, client.ObjectKeyFromObject(o), &u); e != nil {
		return false, e
	}
	if u.GetUID() != o.GetUID() || u.GetResourceVersion() != o.GetResourceVersion() {
		return false, errChanged
	}
	raw, e := u.MarshalJSON()
	return e == nil && Valid(raw, kind), e
}
func (h Hook) Handle(ctx context.Context, r a.Request) a.Response {
	if r.SubResource == "status" || h.allow(ctx, r) {
		return a.Allowed("")
	}
	return a.Denied("invalid or protected external NAT resource")
}
func owned(o unstructured.Unstructured) []string {
	var out []string
	for _, v := range o.GetFinalizers() {
		if strings.HasPrefix(v, api.GroupVersion.Group+"/") {
			out = append(out, v)
		}
	}
	return out
}
func (h Hook) allow(ctx context.Context, r a.Request) bool {
	kind := r.Kind.Kind
	if r.Operation == v1.Delete {
		if kind == "NATGateway" || kind == "NATGatewayAction" {
			return h.Protect != nil && h.Protect(ctx, r)
		}
		return true
	}
	var cur, old unstructured.Unstructured
	if cur.UnmarshalJSON(r.Object.Raw) != nil || r.Operation == v1.Update && old.UnmarshalJSON(r.OldObject.Raw) != nil {
		return false
	}
	same := reflect.DeepEqual(cur.Object["spec"], old.Object["spec"])
	trusted := h.Controller != "" && r.UserInfo.Username == h.Controller
	for _, key := range []string{api.GroupVersion.Group + "/term", api.GroupVersion.Group + "/release", api.GroupVersion.Group + "/released", api.GroupVersion.Group + "/mapping"} {
		x, xc := cur.GetAnnotations()[key]
		y, yc := old.GetAnnotations()[key]
		if x != y || xc != yc {
			if !trusted || kind != "VIPReservation" {
				return false
			}
		}
	}
	if !reflect.DeepEqual(owned(cur), owned(old)) {
		if !trusted {
			return false
		}
		if r.Operation == v1.Create {
			return kind == "VIPReservation" && Valid(r.Object.Raw, kind) && len(r.Object.Raw) < 1<<20-32768
		}
		for _, obj := range []*unstructured.Unstructured{&cur, &old} {
			var rest []string
			for _, f := range obj.GetFinalizers() {
				if f != api.GroupVersion.Group+"/protection" {
					rest = append(rest, f)
				}
			}
			obj.SetFinalizers(rest)
			obj.SetManagedFields(nil)
		}
		return reflect.DeepEqual(cur.Object, old.Object)
	}
	if same && len(r.Object.Raw) <= len(r.OldObject.Raw) {
		return true
	}
	if !same && !Valid(r.Object.Raw, kind) {
		return false
	}
	// Conservative envelope leaves room for bounded decisions and cleanup markers.
	reserve := int64(32 << 10)
	switch kind {
	case "NATMapping":
		var n, o api.NATMapping
		if json.Unmarshal(r.Object.Raw, &n) != nil {
			return false
		}
		if r.Operation == v1.Update && json.Unmarshal(r.OldObject.Raw, &o) != nil {
			return false
		}
		var g api.NATGateway
		var live unstructured.Unstructured
		live.SetGroupVersionKind(api.GroupVersion.WithKind("NATGateway"))
		valid := false
		if e := h.Reader.Get(ctx, client.ObjectKey{Name: string(n.Spec.Gateway)}, &live); e == nil {
			raw, err := live.MarshalJSON()
			if err != nil || json.Unmarshal(raw, &g) != nil {
				return false
			}
			valid = Valid(raw, "NATGateway")
		} else if client.IgnoreNotFound(e) != nil {
			return false
		}
		if r.Operation == v1.Create && (g.DeletionTimestamp != nil || g.Status.Retiring || g.Status.DeviceRetiring || g.Status.Retired) {
			return false
		}
		p := h.Policy(ctx)
		limit := 256
		if p != nil {
			limit = p.Limit
		}
		count := m.Count(n.Spec, p)
		prior := m.Count(o.Spec, p)
		ns := string(n.Spec.ServiceRef.Namespace)
		if ns == "" {
			ns = n.Namespace
		}
		if g.UID != "" && p.Reference(n.Namespace, ns) {
			if valid && count <= m.MaxChoices {
				var svc core.Service
				if err := h.Reader.Get(ctx, client.ObjectKey{Namespace: ns, Name: string(n.Spec.ServiceRef.Name)}, &svc); err == nil {
					count = Expanded(&n, &g, &svc, p)
					if o.UID != "" {
						prior = Expanded(&o, &g, &svc, p)
					}
				} else if client.IgnoreNotFound(err) != nil {
					return false
				}
			}
		}
		if count > int64(limit) && count > prior {
			return false
		}
		reserve += min(count, 1<<30) * 1024
		if !same && prior > count && len(r.Object.Raw) <= len(r.OldObject.Raw) {
			return true
		}
		if h.Capacity != nil && !h.Capacity(ctx, &n, count) {
			return false
		}
	case "NATGatewayAction":
		var obj api.NATGatewayAction
		if json.Unmarshal(r.Object.Raw, &obj) != nil {
			return false
		}
		reserve += int64(len(obj.Spec.Entries)) * 2048
	case "NATGateway":
		if !same && (h.Protect == nil || !h.Protect(ctx, r)) {
			return false
		}
	}
	return int64(len(r.Object.Raw))+reserve <= 1<<20
}

func Expanded(x *api.NATMapping, g *api.NATGateway, s *core.Service, p *m.Policy) int64 {
	r := m.Request{App: x, Gateway: g, Service: s, Policy: p}
	r.Resolve()
	return Size(r)
}
func Size(r m.Request) int64 {
	counts := make([]int64, len(r.App.Spec.Mappings))
	for _, c := range r.Choices {
		counts[c.Index] += int64(c.Count)
	}
	var n int64
	for i, v := range r.App.Spec.Mappings {
		n += max(counts[i], m.Count(api.NATMappingSpec{Mappings: []api.MappingGroup{v}}, r.Policy))
	}
	return n
}
