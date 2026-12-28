package controller

import (
	"cmp"
	"encoding/json"
	"slices"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
)

// Keep the last known addresses for an unknown query only on NATGateway.
// Never feed this diagnostic cache back into planning or business results.
func interfaceStatus(previous []api.GatewayInterface, f mapping.Facts) []api.GatewayInterface {
	c := f.Capabilities
	if c.Compatibility != "" && !slices.Contains(c.Permissions, "Read") {
		return nil
	}
	if f.Revision == "" || f.InvalidatedRead || f.Interfaces == nil {
		out := slices.Clone(previous)
		for i := range out {
			out[i].State, out[i].Stale, out[i].Reasons = "Unknown", true, nil
		}
		return out
	}

	old := make(map[gateway.Query]api.GatewayInterface, len(previous))
	for _, item := range previous {
		old[gateway.Query{Interface: item.Interface, Family: item.Family}] = item
	}
	var out []api.GatewayInterface
	for key, snapshot := range f.Interfaces {
		row := api.GatewayInterface{Interface: key.Interface, Family: key.Family, State: snapshot.State}
		for _, code := range snapshot.Reasons {
			switch code {
			case "LinkDown", "NoAddress", "NoEligibleAddress", "AddressStabilizing", "ObservationFailed":
				row.Reasons = append(row.Reasons, code)
			}
		}
		if snapshot.State == "Unknown" {
			row.Stale = true
			row.Addresses, row.ObservedAt = old[key].Addresses, old[key].ObservedAt
		} else {
			if snapshot.ObservedAt != nil {
				row.ObservedAt = snapshot.ObservedAt.UTC().Format(time.RFC3339Nano)
			}
			for _, a := range snapshot.Addresses {
				row.Addresses = append(row.Addresses, api.GatewayAddress{
					Address: gateway.ParseAddress(a.Address).String(), State: a.State, Category: a.Category,
				})
			}
			slices.SortFunc(row.Addresses, func(a, b api.GatewayAddress) int { return cmp.Compare(a.Address, b.Address) })
		}
		out = append(out, row)
	}
	slices.SortFunc(out, func(a, b api.GatewayInterface) int {
		return cmp.Or(cmp.Compare(a.Interface, b.Interface), cmp.Compare(a.Family, b.Family))
	})
	// Diagnostic lists must leave space for the round, ownership and
	// incident markers. Never publish a partial enumeration as complete.
	if data, err := json.Marshal(out); err != nil || len(data) > 256<<10 {
		return nil
	}
	return out
}
