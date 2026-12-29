package admission

import (
	"context"
	"encoding/json"
	"errors"
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	m "external-nat.clemon.icu/controller/internal/mapping"
	v1 "k8s.io/api/admission/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"reflect"
	"sigs.k8s.io/controller-runtime/pkg/client"
	a "sigs.k8s.io/controller-runtime/pkg/webhook/admission"
	"strings"
)

var errChanged = errors.New("dependency changed")

const ProtectedFinalizer meta.CauseType = "ExternalNATProtectedFinalizer"

type Hook struct {
	ManagedGateway string
	Capacity       func(context.Context, *api.NATMapping, int64) bool
	Reader         client.Reader
	Policy         func(context.Context) *m.Policy
	Controller     string
	Protect        func(context.Context, a.Request) bool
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
	resp := a.Denied("invalid or protected external NAT resource")
	// Report the precise rejection only for dry-run creates. This never
	// bypasses admission, even for the authenticated controller.
	if r.Operation == v1.Create && r.Kind.Kind == "NATMapping" && r.DryRun != nil && *r.DryRun {
		var n api.NATMapping
		if json.Unmarshal(r.Object.Raw, &n) == nil && n.Name == r.Name && reflect.DeepEqual(n.Finalizers, []string{api.GroupVersion.Group + "/protection"}) {
			resp.Result.Details = &meta.StatusDetails{Name: n.Name, Causes: []meta.StatusCause{{Type: ProtectedFinalizer, Field: "metadata.finalizers"}}}
		}
	}
	return resp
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
	for _, key := range []string{api.GroupVersion.Group + "/term", api.GroupVersion.Group + "/release", api.GroupVersion.Group + "/mapping"} {
		x, xc := cur.GetAnnotations()[key]
		y, yc := old.GetAnnotations()[key]
		if x != y || xc != yc {
			return false
		}
	}
	if !reflect.DeepEqual(owned(cur), owned(old)) {
		if !trusted || r.Operation != v1.Update || (kind != "NATMapping" && kind != "NATGateway") {
			return false
		}
		markers := 0
		for _, obj := range []*unstructured.Unstructured{&cur, &old} {
			var rest []string
			for _, f := range obj.GetFinalizers() {
				if f != api.GroupVersion.Group+"/protection" {
					rest = append(rest, f)
				} else {
					markers++
				}
			}
			obj.SetFinalizers(rest)
			obj.SetManagedFields(nil)
		}
		return markers == 1 && reflect.DeepEqual(cur.Object, old.Object)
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
		if r.Operation == v1.Update && (n.Spec.Gateway != o.Spec.Gateway || n.Spec.ServiceRef != o.Spec.ServiceRef) {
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
		limit := p.MappingLimit()
		count := m.Count(n.Spec, p)
		prior := m.Count(o.Spec, p)
		var service *core.Service
		ns := string(n.Spec.ServiceRef.Namespace)
		if ns == "" {
			ns = n.Namespace
		}
		if g.UID != "" && p.Reference(n.Namespace, ns) {
			if valid && (count <= m.MaxChoices || prior > 0 && prior <= m.MaxChoices) {
				var svc core.Service
				if err := h.Reader.Get(ctx, client.ObjectKey{Namespace: ns, Name: string(n.Spec.ServiceRef.Name)}, &svc); err == nil {
					service = &svc
					count = Expanded(&n, &g, &svc, p)
					if o.UID != "" {
						prior = Expanded(&o, &g, &svc, p)
					}
				} else if client.IgnoreNotFound(err) != nil {
					return false
				}
			}
		}
		fits := func(app *api.NATMapping, raw []byte, slots int64) bool {
			return int64(len(raw))+reserve+slots*1024 <= 1<<20 &&
				(h.Capacity == nil || h.Capacity(ctx, app, slots))
		}
		if (same || count <= int64(limit)) && fits(&n, r.Object.Raw, count) {
			return true
		}
		// When expansion is blocked, a strict subset needs only the existing
		// responsibilities and their cleanup space. The spec may serialize to
		// more bytes (e.g. a range with a hole). Keep checking the entire
		// object including metadata, and the actual bound Secret.
		if same || o.UID == "" || n.UID != o.UID || prior <= m.MaxChoices && count >= prior ||
			!m.Reduction(o.Spec, n.Spec, p, service) {
			return false
		}
		// A previously fitting request may not introduce a byte overage by
		// combining a reduction with a large metadata update.
		if prior <= int64(limit) && fits(&o, r.OldObject.Raw, prior) {
			return false
		}
		return fits(&n, r.Object.Raw, 0)
	case "NATGatewayAction":
		var obj api.NATGatewayAction
		if json.Unmarshal(r.Object.Raw, &obj) != nil {
			return false
		}
		if r.Operation == v1.Create && h.ManagedGateway != "" && string(obj.Spec.Gateway) != h.ManagedGateway {
			return false
		}
		return ActionFits(len(r.Object.Raw), len(obj.Spec.Entries))
	case "NATGateway":
		if !same && (h.Protect == nil || !h.Protect(ctx, r)) {
			return false
		}
	}
	return int64(len(r.Object.Raw))+reserve <= 1<<20
}

// ActionFits reserves space for the terminal status and per-entry results.
// Admission checks the actual encoded object even after CLI preflight.
func ActionFits(size, entries int) bool {
	return int64(size)+(32<<10)+int64(entries)*2048 <= 1<<20
}

func Expanded(x *api.NATMapping, g *api.NATGateway, s *core.Service, p *m.Policy) int64 {
	r := m.Request{App: x, Gateway: g, Service: s, Policy: p}
	r.Resolve()
	return Size(r)
}
func Size(r m.Request) int64 {
	if r.LogicalCount != 0 {
		return r.LogicalCount
	}
	return m.Count(r.App.Spec, r.Policy)
}
