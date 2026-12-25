package controller

import (
	"context"
	"encoding/json"
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	check "external-nat.clemon.icu/controller/internal/admission"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	v1 "k8s.io/api/admission/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/uuid"
	"net/netip"
	"reflect"
	"sigs.k8s.io/controller-runtime/pkg/client"
	a "sigs.k8s.io/controller-runtime/pkg/webhook/admission"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Engine struct {
	writer  *writer
	serial  sync.Mutex
	closing sync.Map
	*Store
	Client client.Client
	Risk   func(string) bool
}

func connection(s api.NATGatewaySpec) string {
	source := string(s.SourceIP)
	if ip, e := netip.ParseAddr(source); e == nil {
		source = ip.String()
	}
	data, _ := json.Marshal([]string{s.Provider, Endpoint(s), source, strings.ToLower(strings.TrimSuffix(string(s.TLSServerName), ".")), string(s.CredentialsRef), string(s.CARef)})
	return string(data)
}
func unique(ctx context.Context, r client.Reader, g *api.NATGateway) bool {
	ok, err := endpointAvailable(ctx, r, g)
	return err == nil && ok
}
func endpointAvailable(ctx context.Context, r client.Reader, g *api.NATGateway) (bool, error) {
	var list api.NATGatewayList
	if err := r.List(ctx, &list); err != nil {
		return false, err
	}
	for _, other := range list.Items {
		if other.Name != g.Name && Endpoint(g.Spec) == Endpoint(other.Spec) {
			return false, nil
		}
	}
	return true, nil
}
func locked(s api.NATGatewayStatus) bool {
	now := time.Now()
	return s.PendingAction != "" || s.PendingRound != "" || s.Paused || s.Retiring || s.DeviceRetiring && !s.Retired || s.AllUntil != nil && s.AllUntil.Time.After(now) || s.WriteUntil != nil && s.WriteUntil.Time.After(now)
}
func groups(s api.NATGatewaySpec) map[api.GroupName]api.ExternalIPGroup {
	out := map[api.GroupName]api.ExternalIPGroup{}
	for _, g := range s.ExternalIPGroups {
		if g.Mode == "" {
			g.Mode = "Static"
		}
		if g.Interface == "" {
			g.Interface = s.Interface
		}
		out[g.Name] = g
	}
	return out
}
func (e *Engine) protect(ctx context.Context, r a.Request) bool {
	if r.Kind.Kind == "NATGatewayAction" {
		var x api.NATGatewayAction
		return json.Unmarshal(r.OldObject.Raw, &x) == nil && completed(x.Status)
	}
	var old, n api.NATGateway
	del := r.Operation == v1.Delete
	if !del && json.Unmarshal(r.Object.Raw, &n) != nil {
		return false
	}
	if r.Operation == v1.Create {
		return unique(ctx, e.Reader, &n)
	}
	if json.Unmarshal(r.OldObject.Raw, &old) != nil {
		return false
	}
	move := del || connection(n.Spec) != connection(old.Spec)
	if !del && Endpoint(old.Spec) != Endpoint(n.Spec) && !unique(ctx, e.Reader, &n) {
		return false
	}
	s := old.Status
	if !del && (move && s.Retired || frozenChange(old, n.Spec)) {
		return false
	}
	if move && (locked(s) || !del && (s.Connection != connection(old.Spec) || s.GatewayUID != string(old.UID))) {
		return false
	}
	before, after := groups(old.Spec), groups(n.Spec)
	for _, id := range s.ExternalIPGroups {
		if before[id.Name].Name == "" && after[id.Name].Name != "" {
			return false
		}
	}
	changed := map[api.GroupName]bool{}
	for k, g := range before {
		v := after[k]
		if v.Mode != g.Mode || v.Family != g.Family || v.Interface != g.Interface {
			changed[k] = true
		}
	}
	if !move && len(changed) == 0 {
		return true
	}
	if e.writer != nil {
		db, err := e.recover(ctx)
		if err != nil {
			return false
		}
		for _, r := range db {
			if r.Gateway == old.Name && len(r.Entries) > 0 {
				return false
			}
		}
	}
	if e.Risk != nil && e.Risk(old.Name) {
		return false
	}
	var acts api.NATGatewayActionList
	if e.Reader.List(ctx, &acts) != nil {
		return false
	}
	for _, x := range acts.Items {
		if string(x.Spec.Gateway) == old.Name && !completed(x.Status) {
			return false
		}
	}
	var list api.NATMappingList
	if e.Reader.List(ctx, &list) != nil {
		return false
	}
	p := e.Read(ctx).Policy
	for _, x := range list.Items {
		if string(x.Spec.Gateway) != old.Name {
			continue
		}
		if len(old.Spec.Policies) == 0 || p != nil && !p.Reference(x.Namespace, string(x.Spec.ServiceRef.Namespace)) {
			continue
		}
		if ok, err := check.Historical(ctx, e.Reader, &x, "NATMapping"); !ok || err != nil {
			return false
		}
		if !p.Reference(x.Namespace, string(x.Spec.ServiceRef.Namespace)) {
			if p == nil {
				return false
			}
			continue
		}
		var svc core.Service
		err := e.Reader.Get(ctx, target(&x), &svc)
		if client.IgnoreNotFound(err) != nil {
			return false
		}
		if err == nil {
			x.Spec.Mappings = possibleGroups(x, old, svc, p)
		}
		if references(x, old.Spec, p, move, changed) {
			return false
		}
	}
	return true
}
func references(x api.NATMapping, s api.NATGatewaySpec, p *mapping.Policy, move bool, changed map[api.GroupName]bool) bool {
	for _, g := range x.Spec.Mappings {
		var a = mapping.Access{Namespace: x.Namespace, Mode: "DNAT"}
		if len(g.Protocols) == 1 {
			a.Protocol = string(g.Protocols[0])
		}
		if g.ServicePorts != nil {
			if n, v, _ := mapping.Ports(g.ServicePorts.String()); n == 1 {
				a.Service = v
			}
		}
		if g.ExternalPorts == nil {
			a.External = a.Service
		} else if n, v, _ := mapping.Ports(g.ExternalPorts.String()); n == 1 {
			a.External = v
		}
		families := g.Families
		if len(families) == 0 && len(g.IPs) == 0 && p != nil {
			families = p.Families
		}
		if len(g.IPs) > 0 {
			for _, v := range g.IPs {
				a.VIP, _ = netip.ParseAddr(string(v))
				if a.VIP.Is4() {
					families = append(families, "IPv4")
				} else {
					families = append(families, "IPv6")
				}
			}
			if len(g.IPs) > 1 {
				a.VIP = netip.Addr{}
			}
		}
		if len(families) == 0 {
			families = []api.Family{"IPv4", "IPv6"}
		}
		for _, f := range families {
			if f == "IPv6" {
				if move {
					a.Mode = "Firewall"
					if a.Match(s.Policies) != mapping.Excluded {
						return true
					}
					a.Mode = "DNAT"
				}
				if !a.VIP.IsValid() && !move {
					continue
				}
			}
			group := mapping.Group(s, g, f)
			a.Group = string(group.Name)
			if (move || changed[group.Name]) && (move || group.Name != "") && a.Match(s.Policies) != mapping.Excluded {
				return true
			}
		}
	}
	return false
}
func completed(s api.NATGatewayActionStatus) bool {
	return s.Phase == "Completed" && s.FinishedAt != nil && (s.Result == "Failed" || s.Result == "Succeeded" || s.Result == "PartialSuccess")
}
func fresh() string { return string(uuid.NewUUID()) }
func identity(g *api.NATGateway) {
	s := &g.Status
	if s.GatewayUID != string(g.UID) || s.Connection != connection(g.Spec) {
		s.GatewayUID = string(g.UID)
		s.Connection = connection(g.Spec)
		s.ConfirmedBy = ""
		s.ConfirmationID = fresh()
	}
	ids := map[api.GroupName]string{}
	for _, v := range s.ExternalIPGroups {
		ids[v.Name] = v.GroupID
	}
	s.ExternalIPGroups = nil
	for _, v := range g.Spec.ExternalIPGroups {
		id := ids[v.Name]
		if id == "" {
			id = fresh()
		}
		s.ExternalIPGroups = append(s.ExternalIPGroups, api.GroupIdentity{Name: v.Name, GroupID: id})
	}
	s.ObservedGeneration = g.Generation
}
func (e *Engine) save(ctx context.Context, g *api.NATGateway, prev api.NATGatewayStatus) error {
	if reflect.DeepEqual(prev, g.Status) {
		return nil
	}
	if err := e.Client.Status().Update(ctx, g); err != nil {
		return err
	}
	var live api.NATGateway
	if err := e.Reader.Get(ctx, client.ObjectKeyFromObject(g), &live); err != nil {
		return err
	}
	if live.UID != g.UID || live.ResourceVersion != g.ResourceVersion {
		return errSync
	}
	*g = live
	return nil
}

// Persist the target transition before acknowledging the action. PendingAction
// prevents a second transition from destroying evidence of a lost reply.
func (e *Engine) actions(ctx context.Context, g *api.NATGateway, actions []api.NATGatewayAction, usable bool) error {
	// A completed action may have been deleted before the final status write.
	if g != nil && g.Status.PendingAction != "" && g.Status.PendingAction == g.Status.ConfirmedBy {
		var live api.NATGatewayActionList
		if err := e.Reader.List(ctx, &live); err != nil {
			return err
		}
		found := false
		for _, a := range live.Items {
			if string(a.UID) == g.Status.PendingAction {
				found = true
				break
			}
		}
		if !found {
			prev := g.Status
			g.Status.PendingAction = ""
			if err := e.save(ctx, g, prev); err != nil {
				return err
			}
		}
	}
	for i := range actions {
		x := &actions[i]
		id := string(x.UID)
		s := &x.Status
		adopted := g != nil && g.Status.ConfirmedBy == id && x.Spec.Action == "ConfirmCapabilities"
		if g != nil && g.Status.PendingAction == id && !adopted {
			if s.Phase != "Running" && !completed(*s) {
				s.Phase = "Running"
				s.Reason = "PendingVerification"
				if err := e.Client.Status().Update(ctx, x); err != nil {
					return err
				}
			}
			continue
		}
		if !completed(*s) {
			valid, err := check.Historical(ctx, e.Reader, x, "NATGatewayAction")
			if err != nil {
				return err
			}
			if !adopted && (s.Phase == "Running" || s.StartedAt != nil || len(s.Entries) > 0) {
				continue
			}
			result, reason := "Failed", "UnsupportedFeature"
			if !valid {
				reason = "InvalidSpec"
			} else if x.Spec.Action == "ConfirmCapabilities" {
				reason = "StaleConfirmation"
				if !adopted && usable && g != nil && g.DeletionTimestamp == nil && !g.Status.Retiring && !g.Status.Retired && !g.Status.DeviceRetiring && g.Status.PendingAction == "" && g.Status.ConfirmationID != "" && g.Status.ConfirmationID == string(x.Spec.ConfirmationID) {
					prev := g.Status
					g.Status.ConfirmedBy = id
					g.Status.PendingAction = id
					g.Status.ConfirmationID = fresh()
					if err := e.save(ctx, g, prev); err != nil {
						return err
					}
					adopted = true
				}
				if adopted {
					result = "Succeeded"
					reason = "Confirmed"
				}
			}
			now := meta.Now()
			*s = api.NATGatewayActionStatus{ObservedGeneration: x.Generation, StartedAt: &now, FinishedAt: &now, Phase: "Completed", Result: result, Reason: reason}
			for _, entry := range x.Spec.Entries {
				s.Entries = append(s.Entries, api.ActionEntry{CleanupEntry: entry, Result: result, Reason: reason})
			}
			if err := e.Client.Status().Update(ctx, x); err != nil {
				return err
			}
		}
		if adopted && g.Status.PendingAction == id {
			prev := g.Status
			g.Status.PendingAction = ""
			if err := e.save(ctx, g, prev); err != nil {
				return err
			}
		}
	}
	return nil
}
func (e *Engine) connect(ctx context.Context, s api.NATGatewaySpec, refs *authVersions) (*gateway.Client, error) {
	var sec core.Secret
	if err := e.Reader.Get(ctx, client.ObjectKey{Namespace: e.Namespace, Name: string(s.CredentialsRef)}, &sec); err != nil {
		return nil, gateway.ErrConfig
	}
	refs.secret = string(sec.UID) + "/" + sec.ResourceVersion
	annotation := func(n string) string { return sec.Annotations[api.GroupVersion.Group+"/"+n] }
	port, err := strconv.ParseUint(annotation("port"), 10, 16)
	if err != nil || port == 0 {
		return nil, gateway.ErrConfig
	}
	auth := gateway.Credentials{Binding: gateway.Binding{Provider: annotation("provider"), Host: annotation("host"), Port: uint16(port), TLSServerName: annotation("tls-server-name"), CARef: annotation("ca-ref")}, Type: string(sec.Type), Username: string(sec.Data["username"]), Password: string(sec.Data["password"])}
	cfg := gateway.Config{Binding: gateway.Binding{Provider: s.Provider, Host: string(s.Host), TLSServerName: string(s.TLSServerName), CARef: string(s.CARef)}, SourceIP: string(s.SourceIP)}
	if sec.DeletionTimestamp != nil {
		return nil, gateway.ErrConfig
	}
	if s.Port != nil {
		cfg.Port = uint16(*s.Port)
	}
	if s.Timeouts != nil {
		cfg.ReadTimeout, _ = time.ParseDuration(string(s.Timeouts.Read))
		cfg.WriteTimeout, _ = time.ParseDuration(string(s.Timeouts.Write))
	}
	if s.CARef != "" {
		var ca core.ConfigMap
		if e.Reader.Get(ctx, client.ObjectKey{Namespace: e.Namespace, Name: string(s.CARef)}, &ca) != nil || ca.DeletionTimestamp != nil {
			return nil, gateway.ErrConfig
		}
		refs.ca = string(ca.UID) + "/" + ca.ResourceVersion
		cfg.CAPEM = []byte(ca.Data["ca.crt"])
	}
	return gateway.New(cfg, auth)
}

type authVersions struct{ secret, ca string }

func (v authVersions) current(ctx context.Context, e *Engine, g *api.NATGateway) bool {
	if v.secret == "" {
		return true
	}
	check := func(kind string, name api.Name, version string) bool {
		obj := new(meta.PartialObjectMetadata)
		obj.SetGroupVersionKind(core.SchemeGroupVersion.WithKind(kind))
		return e.Reader.Get(ctx, client.ObjectKey{Namespace: e.Namespace, Name: string(name)}, obj) == nil && obj.DeletionTimestamp == nil && version == string(obj.UID)+"/"+obj.ResourceVersion
	}
	return check("Secret", g.Spec.CredentialsRef, v.secret) && (v.ca == "" || check("ConfigMap", g.Spec.CARef, v.ca))
}

func frozenChange(old api.NATGateway, next api.NATGatewaySpec) bool {
	frozen := old.Status.Frozen
	if len(frozen) == 0 {
		return false
	}
	all := slices.Contains(frozen, "*")
	blocked := func(group api.GroupName) bool {
		if all || slices.Contains(frozen, string(group)) {
			return true
		}
		for _, id := range old.Status.ExternalIPGroups {
			if id.Name == group && slices.Contains(frozen, id.GroupID) {
				return true
			}
		}
		return false
	}
	for _, family := range []api.Family{"IPv4", "IPv6"} {
		a := mapping.Group(old.Spec, api.MappingGroup{}, family)
		b := mapping.Group(next, api.MappingGroup{}, family)
		if b.Name != "" && a.Name != b.Name && blocked(b.Name) {
			return true
		}
	}
	if next.IPv6 == nil || old.Spec.IPv6 == nil {
		return false
	}
	for _, rule := range next.IPv6.Rules {
		denied := all || rule.Mode == "Firewall" && slices.Contains(frozen, "Firewall") || rule.Mode == "DNAT" && blocked(mapping.Group(next, api.MappingGroup{}, "IPv6").Name)
		if !denied {
			continue
		}
		for _, prior := range old.Spec.IPv6.Rules {
			if prior.Mode == rule.Mode {
				continue
			}
			for _, from := range prior.CIDRs {
				a, _ := netip.ParsePrefix(string(from))
				for _, to := range rule.CIDRs {
					b, _ := netip.ParsePrefix(string(to))
					if a.Overlaps(b) {
						return true
					}
				}
			}
		}
	}
	return false
}
