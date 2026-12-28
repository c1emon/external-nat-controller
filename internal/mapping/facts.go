package mapping

import "external-nat.clemon.icu/controller/internal/gateway"

type Facts struct {
	InvalidatedRead    bool
	Additional         *gateway.Observation
	Failed, WriteRetry bool
	Capabilities       gateway.Capabilities
	Status             gateway.Status
	Observation        gateway.Observation
	Decisions          map[string]string
	Revision, Reason   string
	Interfaces         map[gateway.Query]gateway.Snapshot
}

// Direct targets the Service VIP, which need not be held by the WAN.
func InterfaceQuery(m gateway.Mapping) (gateway.Query, bool) {
	return gateway.Query{Interface: m.Interface, Family: m.Family}, m.Mode == "DNAT"
}

// CheckBlock only determines whether to ask for a device decision. Neither
// address readiness nor its loss says anything about ownership or withdrawal.
func (f Facts) CheckBlock(m gateway.Mapping) string {
	if f.InvalidatedRead || f.Revision == "" {
		return "Unknown"
	}
	if f.Capabilities.Compatibility == "Full" && !f.Capabilities.Supports(m) {
		return "UnsupportedProfile"
	}
	switch {
	case m.Mode == "Firewall" && m.AddressType == "Direct":
		return ""
	case m.Mode == "DNAT" && m.AddressType == "Dynamic":
		// The gateway checks logical authorization even without an address.
		return ""
	case m.Mode != "DNAT" || m.AddressType != "Static":
		return "UnsupportedProfile"
	}
	q, _ := InterfaceQuery(m)
	s := f.Interfaces[q]
	switch s.State {
	case "NotReady":
		return "InterfaceNotReady"
	case "Ready":
		for _, a := range s.Addresses {
			if a.State == "Available" && sameAddress(a.Address, m.ExternalAddress) {
				return ""
			}
		}
		return "StaticAddressUnavailable"
	default:
		return "Unknown"
	}
}

// CheckCandidates preserves the gateway-wide unknown result when every
// candidate depends on an untrusted read. A known neighbour stays independent.
func (f Facts) CheckCandidates(candidates []gateway.Mapping) ([]gateway.Mapping, bool) {
	known := len(candidates) == 0
	var checks []gateway.Mapping
	for _, m := range candidates {
		block := f.CheckBlock(m)
		known = known || block != "Unknown"
		if block == "" {
			checks = append(checks, m)
		}
	}
	return checks, known
}

// CompleteCoverage applies the same reason-code boundary as Inspect.
func CompleteCoverage(c gateway.Coverage) bool {
	return c.Declarations && c.Runtime && c.Risks && !unknownCoverage(c)
}
