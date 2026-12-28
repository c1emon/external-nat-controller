package mapping

import (
	"cmp"
	"net/netip"
	"slices"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	core "k8s.io/api/core/v1"
)

// Reduction proves that the new request only removes declarations. Compare
// paired ports, not the two lists independently, and count duplicate requests.
// Gateway members are common to both specs and need not be materialized.
func Reduction(old, next api.NATMappingSpec, p *Policy, svc *core.Service) bool {
	if old.Gateway != next.Gateway || old.ServiceRef != next.ServiceRef {
		return false
	}
	// Compare implicit protocols symbolically first. An unrelated explicit
	// group must not force a whole range to expand into individual listeners.
	if reducedSelectors(old, next, p, svc, nil) {
		return true
	}
	// Narrowing inferred protocols to an explicit subset needs Service facts.
	explicit := func(g api.MappingGroup) bool { return len(g.Protocols) > 0 }
	if svc == nil || !slices.ContainsFunc(next.Mappings, explicit) || Count(old, p) > MaxChoices {
		return false
	}
	return reducedSelectors(old, next, p, svc, indexPorts(svc))
}

func reducedSelectors(old, next api.NATMappingSpec, p *Policy, svc *core.Service, ports servicePorts) bool {
	type scope struct {
		family   api.Family
		ip       netip.Addr
		group    api.GroupName
		protocol api.Protocol
		offset   int
	}
	type edge struct{ port, change int }
	ranges := make(map[scope][]edge)
	budget, remaining, mismatches := 2*MaxChoices, 0, 0
	add := func(d selectors, length, sign int) bool {
		protocols := d.protocols
		if len(protocols) == 0 {
			protocols = []api.Protocol{""}
		}
		for family, ip := range d.targets() {
			key := scope{family: family, ip: ip, offset: int(d.external.port) - int(d.service.port)}
			if ref := groupRef(d.raw, family); ref != nil {
				key.group = *ref
			}
			for _, protocol := range protocols {
				if budget == 0 {
					return false
				}
				budget--
				key.protocol = protocol
				remaining += sign * length
				start := int(d.service.port)
				ranges[key] = append(ranges[key], edge{start, sign}, edge{start + length, -sign})
			}
		}
		return true
	}
	collect := func(spec api.NATMappingSpec, sign int) bool {
		for _, g := range spec.Mappings {
			d := parseSelectors(g, p, svc)
			if d.mismatchedPorts() {
				mismatches += sign
				continue
			}
			if ports != nil && len(g.Protocols) == 0 {
				for pair := range d.pairs(ports) {
					if !add(pair, 1, sign) {
						return false
					}
				}
				continue
			}
			for run := range d.runs() {
				d.service.port, d.external.port = run.service, run.external
				if !add(d, run.n, sign) {
					return false
				}
			}
		}
		return true
	}
	if !collect(old, 1) || !collect(next, -1) || mismatches < 0 || remaining+mismatches <= 0 {
		return false
	}
	// Sweep each set of paired runs. At every port the old multiplicity
	// must cover the new one, including adjacent and overlapping ranges.
	for _, edges := range ranges {
		slices.SortFunc(edges, func(a, b edge) int {
			return cmp.Or(cmp.Compare(a.port, b.port), cmp.Compare(b.change, a.change))
		})
		balance := 0
		for _, e := range edges {
			balance += e.change
			if balance < 0 {
				return false
			}
		}
	}
	return true
}
