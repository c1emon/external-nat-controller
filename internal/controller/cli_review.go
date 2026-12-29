package controller

import (
	"context"
	"slices"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	core "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// RestrictedReview is the operator projection for a selected cleanup entry.
// Do not expose the journal, operation payloads, source annotations or metadata.
type RestrictedReview struct {
	api.CleanupReview
	Interface, Family, Mode, AddressType, Version, EndpointVersion string
	History                                                        []string
}

// ReadCleanupReviews reads one journal without enumerating unrelated Secrets.
func ReadCleanupReviews(ctx context.Context, reader client.Reader, ns string, a *api.NATMapping, g *api.NATGateway, selected map[api.ActionID]bool) (map[api.ActionID]RestrictedReview, error) {
	if ns == "" || a.Status.StartedUID != string(a.UID) || a.Status.StartBinding == "" {
		return nil, errSync
	}
	var s core.Secret
	if err := reader.Get(ctx, client.ObjectKey{Namespace: ns, Name: prefix + string(a.UID)}, &s); err != nil {
		return nil, err
	}
	r, err := decode(&s)
	if err != nil || r.App != client.ObjectKeyFromObject(a) || r.AppUID != string(a.UID) || r.binding() != a.Status.StartBinding || r.Gateway != g.Name || r.GatewayUID != string(g.UID) {
		return nil, errSync
	}
	out := make(map[api.ActionID]RestrictedReview)
	for _, v := range r.Entries {
		if v.Review == nil || !selected[api.ActionID(v.Review.EntryID)] {
			continue
		}
		id := api.ActionID(v.Review.EntryID)
		if _, duplicate := out[id]; duplicate || v.Review.ConfirmedBy != "" || !v.reviewable() || v.entryID() != v.Review.EntryID {
			return nil, errSync
		}
		m := v.Mapping
		d := RestrictedReview{
			CleanupReview: api.CleanupReview{
				CleanupEntry: api.CleanupEntry{EntryID: id, IncidentID: api.ActionID(v.Review.IncidentID)},
				Protocol:     m.Protocol, Address: m.ExternalAddress, Port: int32(m.ExternalPort), Target: m.TargetAddress, TargetPort: int32(m.TargetPort),
			},
			Interface: m.Interface, Family: m.Family, Mode: m.Mode, AddressType: m.AddressType, Version: v.Version, EndpointVersion: v.EndpointVersion,
		}
		for _, h := range v.History {
			d.History = append(d.History, h.Address.String()+"@"+h.EndpointVersion)
		}
		for _, h := range v.CompactedExits {
			d.History = append(d.History, h.Address.String()+"@"+h.Version)
		}
		slices.Sort(d.History)
		out[id] = d
	}
	return out, nil
}
