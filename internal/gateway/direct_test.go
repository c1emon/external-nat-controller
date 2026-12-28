package gateway

import "testing"

func TestDirectDoesNotAdvertiseEntrySharing(t *testing.T) {
	c := Capabilities{Compatibility: "Full", PlatformVersion: "test", PluginVersion: "test", Limits: Limits{MaxBatch: 1, MaxRequestBytes: 1024},
		Profiles: []Profile{{Mode: "Firewall", AddressType: "Direct", Family: "IPv6", Protocol: "TCP"}}}
	if !c.valid() {
		t.Fatal("valid Direct profile rejected")
	}
	for _, kind := range []string{"Addresses", "Ports", "Combined"} {
		c.Profiles[0].MultipleExternalEntries = []string{kind}
		if c.valid() {
			t.Fatal("accepted sharing on a Direct profile", kind)
		}
	}
}

func directMapping() Mapping {
	return Mapping{MappingID: "direct", Interface: "wan", Family: "IPv6", Mode: "Firewall", Protocol: "TCP",
		AddressType: "Direct", ExternalAddress: "2600:0:0:0:0:0:0:1", TargetAddress: "2600::1", ExternalPort: 443, TargetPort: 443}
}

func TestDirectMapping(t *testing.T) {
	m := directMapping()
	for _, protocol := range []string{"TCP", "UDP"} {
		m.Protocol = protocol
		if !m.Valid() {
			t.Errorf("equivalent IPv6 literals rejected for %s", protocol)
		}
	}
	for name, change := range map[string]func(*Mapping){
		"IPv4": func(m *Mapping) {
			m.Family, m.ExternalAddress, m.TargetAddress = "IPv4", "192.0.2.1", "192.0.2.1"
		},
		"protocol": func(m *Mapping) { m.Protocol = "SCTP" },
		"DNAT":     func(m *Mapping) { m.Mode = "DNAT" },
		"Static":   func(m *Mapping) { m.AddressType = "Static" },
		"Dynamic":  func(m *Mapping) { m.AddressType, m.ExternalAddress = "Dynamic", "" },
		"address":  func(m *Mapping) { m.ExternalAddress = "2600::2" },
		"missing":  func(m *Mapping) { m.ExternalAddress = "" },
		"port":     func(m *Mapping) { m.ExternalPort++ },
		"zero":     func(m *Mapping) { m.ExternalPort, m.TargetPort = 0, 0 },
	} {
		bad := m
		change(&bad)
		if bad.Valid() {
			t.Errorf("invalid Direct mapping accepted: %s", name)
		}
	}
	for _, addr := range []string{
		"::", "::1", "::ffff:192.0.2.1", "fc00::1", "fd00::1", "fe80::1", "ff02::1", "2600::1%wan",
		"1fff::1", "2001::1", "2001:1ff::1", "2001:db8::1", "2002::1", "3fff:fff::1", "4000::1",
	} {
		m.ExternalAddress, m.TargetAddress = addr, addr
		if m.Valid() {
			t.Errorf("ineligible Direct address accepted: %s", addr)
		}
	}
	for _, addr := range []string{"2000::1", "2001:200::1", "2001:db9::1", "2003::1", "3fff:1000::1"} {
		m.ExternalAddress, m.TargetAddress = addr, addr
		if !m.Valid() {
			t.Errorf("eligible Direct address rejected: %s", addr)
		}
	}
}

func TestDirectObservationPreservesDrift(t *testing.T) {
	wrong := "fd00::1"
	o := Observation{Mappings: []Declaration{{
		Mapping: directMapping(), BaseRevision: "1", MappingVersion: "2", Phase: "Stopped",
		Endpoints: []Endpoint{{Address: wrong, Category: "ULA", EndpointVersion: "2",
			Commit: Commit{Result: "Unknown"}, Runtime: Runtime{Result: "Unknown"}}},
		Deviations: []Deviation{{Address: &wrong, Withdrawal: "Pending"}},
	}}}
	if !o.Valid() {
		t.Fatal("ineligible actual address must remain observable")
	}
}
