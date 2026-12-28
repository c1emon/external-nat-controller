// Package gatewaytest models static DNAT with a single endpoint per mapping.
package gatewaytest

import (
	"encoding/json/v2"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	g "external-nat.clemon.icu/controller/internal/gateway"
)

const maxMappings = 64

type Device struct {
	profiles                []g.Profile
	addresses               map[string]g.Address
	incidents               []g.Incident
	dropResume              bool
	mu                      sync.Mutex
	revision                int
	declarations            map[string]g.Declaration
	calls                   []string
	denied                  map[uint16]bool
	drop, partial, failRead bool
}

func New() *Device {
	return NewWithProtocols("TCP")
}
func NewWithProtocols(protocols ...string) *Device {
	return NewStatic([]string{"203.0.113.10"}, protocols...)
}

// NewStatic models a WAN with one address per family for each listed protocol.
func NewStatic(addresses []string, protocols ...string) *Device {
	d := &Device{revision: 10, declarations: map[string]g.Declaration{}, denied: map[uint16]bool{}, addresses: map[string]g.Address{}}
	for _, ip := range addresses {
		family := "IPv4"
		if netip.MustParseAddr(ip).Is6() {
			family = "IPv6"
		}
		d.addresses[family] = g.Address{Address: ip, Category: addressCategory(ip), State: "Available"}
		for _, protocol := range protocols {
			d.profiles = append(d.profiles, g.Profile{Family: family, Mode: "DNAT", Protocol: protocol, AddressType: "Static"})
		}
	}
	return d
}

func addressCategory(ip string) string {
	addr := netip.MustParseAddr(ip)
	switch {
	case netip.MustParsePrefix("100.64.0.0/10").Contains(addr):
		return "Shared"
	case addr.Is6() && addr.IsPrivate():
		return "ULA"
	case addr.IsPrivate():
		return "Private"
	}
	return "GlobalUnicast"
}
func (d *Device) Calls() []string { d.mu.Lock(); defer d.mu.Unlock(); return slices.Clone(d.calls) }
func (d *Device) Deny(port uint16) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.denied[port] = true
	d.revision++
}
func (d *Device) DropNextApply()   { d.mu.Lock(); defer d.mu.Unlock(); d.drop = true }
func (d *Device) Partial(v bool)   { d.mu.Lock(); defer d.mu.Unlock(); d.partial = v }
func (d *Device) FailNextObserve() { d.mu.Lock(); defer d.mu.Unlock(); d.failRead = true }
func (d *Device) Stop(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	m, ok := d.declarations[id]
	if !ok {
		return false
	}
	m.Phase = "Stopped"
	m.Endpoints = nil
	m.Reasons = []string{"RecoveryBlocked"}
	d.declarations[id] = m
	d.revision++
	return true
}

// TLS starts a loopback server with synthetic credentials.
func TLS(t testing.TB, h http.Handler) (g.Config, g.Credentials) {
	t.Helper()
	s := httptest.NewTLSServer(h)
	t.Cleanup(s.Close)
	addr := netip.MustParseAddrPort(s.Listener.Addr().String())
	b := g.Binding{Provider: "OPNsense", Host: addr.Addr().String(), Port: addr.Port(), CARef: "test-ca"}
	return g.Config{Binding: b, CAPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw})}, g.Credentials{Binding: b, Type: "kubernetes.io/basic-auth", Username: "test", Password: "test"}
}

func ptr[T any](v T) *T { return &v }
func (d *Device) header() g.Header {
	return g.Header{APIVersion: "v1", Revision: ptr(strconv.Itoa(d.revision))}
}
func (d *Device) next() string { d.revision++; return strconv.Itoa(d.revision) }
func (d *Device) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	path, ok := strings.CutPrefix(r.URL.Path, g.Root)
	if !ok {
		http.NotFound(w, r)
		return
	}
	d.calls = append(d.calls, path)
	send := func(status int, v any) {
		data, err := json.Marshal(v)
		if err != nil {
			panic(err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(data)
	}
	fail := func(status int, code string) {
		send(status, g.Failure{Header: d.header(), Error: g.FailureDetail{Code: code}})
	}
	u, p, auth := r.BasicAuth()
	if !auth || u != "test" || p != "test" {
		fail(401, "Unauthorized")
		return
	}
	method := "GET"
	if path == "resume" || path == "apply" || path == "check" || path == "interfaces" {
		method = "POST"
	}
	if r.Method != method {
		fail(405, "InvalidRequest")
		return
	}
	const maxBytes = 65536
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if err != nil || method == "GET" && len(body) > 0 {
		fail(400, "InvalidRequest")
		return
	}
	if len(body) > maxBytes {
		fail(413, "TooLarge")
		return
	}
	rev := strconv.Itoa(d.revision)
	switch path {
	case "resume":
		var in g.ResumeRequest
		if g.Decode(body, &in, true) != nil || in.ExpectedRevision != rev {
			fail(409, "RevisionConflict")
			return
		}
		d.incidents = slices.DeleteFunc(d.incidents, func(i g.Incident) bool { return i.EventID == in.EventID })
		d.next()
		if d.dropResume {
			d.dropResume = false
			panic(http.ErrAbortHandler)
		}
		send(200, g.ResumeResult{Header: d.header(), Protection: d.protection(), EventID: in.EventID, Outcome: "Resolved"})
	case "capabilities":
		send(200, g.Capabilities{Header: d.header(), PluginVersion: "test", PlatformVersion: "test", Compatibility: "Full", Permissions: []string{"Read", "Write"},
			Profiles: d.profiles,
			Limits:   g.Limits{MaxMappings: maxMappings, MaxEndpoints: maxMappings, MaxBatch: 64, MaxRequestBytes: maxBytes}})
	case "status":
		send(200, g.Status{Header: d.header(), ChangeToken: ptr("s" + rev), Health: "Ready", Limits: g.Limits{MaxMappings: maxMappings, MaxEndpoints: maxMappings, MaxBatch: 64, MaxRequestBytes: maxBytes}, Protection: d.protection()})
	case "interfaces":
		var in g.InterfaceRequest
		if g.Decode(body, &in, true) != nil {
			fail(400, "InvalidRequest")
			return
		}
		out := g.Interfaces{Header: d.header()}
		if len(in.Queries) == 0 {
			for _, family := range []string{"IPv4", "IPv6"} {
				if _, ok := d.addresses[family]; ok {
					in.Queries = append(in.Queries, g.Query{Interface: "wan", Family: family})
				}
			}
		}
		for _, q := range in.Queries {
			address, ok := d.addresses[q.Family]
			if !ok {
				fail(403, "LocalDenied")
				return
			}
			out.Interfaces = append(out.Interfaces, g.Snapshot{Query: q, State: "Ready", Addresses: []g.Address{address}, ObservedAt: ptr(time.Now().UTC())})
		}
		send(200, out)
	case "check":
		var in g.CheckRequest
		if g.Decode(body, &in, true) != nil || !in.Valid() {
			fail(400, "InvalidRequest")
			return
		}
		if len(in.Candidates) > 64 {
			fail(413, "TooLarge")
			return
		}
		if rev != in.ExpectedRevision {
			fail(409, "RevisionConflict")
			return
		}
		out := g.Checks{Header: d.header()}
		for _, m := range in.Candidates {
			result := g.Decision{MappingID: m.MappingID, Decision: "Allow"}
			if reason := d.denial(m); reason != "" {
				result.Decision = "Deny"
				result.Reason = &reason
			}
			out.Results = append(out.Results, result)
		}
		send(200, out)
	case "apply":
		var in g.ApplyRequest
		if g.Decode(body, &in, true) != nil || !in.Valid() {
			fail(400, "InvalidRequest")
			return
		}
		if len(in.Upsert)+len(in.Delete) > 64 {
			fail(413, "TooLarge")
			return
		}
		if rev != in.ExpectedRevision {
			fail(409, "RevisionConflict")
			return
		}
		out := d.apply(in)
		if d.drop {
			d.drop = false
			panic(http.ErrAbortHandler)
		}
		send(200, out)
	case "observe":
		if d.failRead {
			d.failRead = false
			fail(503, "Unavailable")
			return
		}
		out := g.Observation{Header: d.header(), ChangeToken: ptr("s" + rev),
			Coverage:   g.Coverage{Declarations: true, Runtime: true, Risks: true},
			Protection: d.protection()}
		if d.partial {
			out.ChangeToken = nil
			out.Coverage.Declarations = false
			out.Coverage.Runtime = false
			out.Coverage.Reasons = []string{"EvidenceIncomplete"}
		} else {
			for _, m := range d.declarations {
				out.Mappings = append(out.Mappings, m)
			}
			slices.SortFunc(out.Mappings, func(a, b g.Declaration) int { return strings.Compare(a.Mapping.MappingID, b.Mapping.MappingID) })
		}
		send(200, out)
	default:
		fail(404, "NotFound")
	}
}
func (d *Device) denial(m g.Mapping) string {
	if !(g.Capabilities{Profiles: d.profiles}).Supports(m) {
		return "UnsupportedProfile"
	}
	if d.denied[m.TargetPort] {
		return "LocalDenied"
	}
	return ""
}
func (d *Device) apply(in g.ApplyRequest) g.Receipt {
	out := g.Receipt{}
	for _, id := range in.Delete {
		r := g.Result{MappingID: id, Operation: "Delete", Outcome: "Deleted", Effects: []string{"RevisionAdvanced", "WithdrawalVerified"}}
		if old, ok := d.declarations[id]; ok {
			r.MappingVersion = &old.MappingVersion
			r.Effects = []string{"RecoveryBlocked", "WithdrawalVerified", "DeclarationRemoved", "RevisionAdvanced"}
			delete(d.declarations, id)
			d.next()
		}
		d.next()
		out.Results = append(out.Results, r)
	}
	conflicts := d.conflicts(in.Upsert)
	// Only uncontested new IDs can consume capacity. Allocate in byte order.
	ordered := slices.Clone(in.Upsert)
	slices.SortFunc(ordered, func(a, b g.Upsert) int { return strings.Compare(a.Mapping.MappingID, b.Mapping.MappingID) })
	for _, u := range ordered {
		if reason := conflicts[u.Mapping.MappingID]; reason != "" {
			out.Results = append(out.Results, g.Result{MappingID: u.Mapping.MappingID, Operation: u.Intent, Outcome: "Rejected", Reason: &reason})
			continue
		}
		out.Results = append(out.Results, d.create(in.ExpectedRevision, u))
	}
	out.Header = d.header()
	return out
}

// This fixture advertises only static DNAT and no endpoint sharing.
// Compare eligible newcomers before mutating state, after explicit deletes.
func (d *Device) conflicts(batch []g.Upsert) map[string]string {
	rejected := map[string]string{}
	var candidates []g.Mapping
	for _, u := range batch {
		m := u.Mapping
		if _, exists := d.declarations[m.MappingID]; exists || u.Intent != "Create" || d.denial(m) != "" {
			continue
		}
		for _, old := range d.declarations {
			if reason := conflict(m, old.Mapping); reason != "" {
				rejected[m.MappingID] = reason
				if reason == "EntryConflict" {
					break
				}
			}
		}
		if rejected[m.MappingID] == "" {
			candidates = append(candidates, m)
		}
	}
	for i, a := range candidates {
		for _, b := range candidates[i+1:] {
			if reason := conflict(a, b); reason != "" {
				for _, id := range []string{a.MappingID, b.MappingID} {
					if rejected[id] != "EntryConflict" {
						rejected[id] = reason
					}
				}
			}
		}
	}
	return rejected
}

func conflict(a, b g.Mapping) string {
	if a.Protocol != b.Protocol {
		return ""
	}
	if a.ExternalAddress == b.ExternalAddress && a.ExternalPort == b.ExternalPort {
		return "EntryConflict"
	}
	if a.TargetAddress == b.TargetAddress && a.TargetPort == b.TargetPort {
		return "UnsupportedProfile"
	}
	return ""
}

func (d *Device) create(base string, u g.Upsert) g.Result {
	m := u.Mapping
	r := g.Result{MappingID: m.MappingID, Operation: u.Intent, Outcome: "Rejected"}
	if u.Intent != "Create" && u.Intent != "Restore" {
		r.Reason = ptr("UnsupportedProfile")
		return r
	}
	if old, ok := d.declarations[m.MappingID]; ok {
		a, b := old.Mapping, m
		a.Metadata = nil
		b.Metadata = nil
		if a != b {
			r.Reason = ptr("IdMismatch")
			return r
		}
		if m.Metadata != nil && (old.Mapping.Metadata == nil || *m.Metadata != *old.Mapping.Metadata) {
			r.Reason = ptr("InvalidEntry")
			return r
		}
		if u.Intent == "Restore" && old.Phase == "Stopped" {
			if reason := d.denial(m); reason != "" {
				r.Reason = &reason
				return r
			}
			delete(d.declarations, m.MappingID)
			u.Intent = "Create"
			r = d.create(base, u)
			r.Operation = "Restore"
			return r
		}
		r.Outcome = "Unchanged"
		r.MappingVersion = &old.MappingVersion
		return r
	}
	if u.Intent == "Restore" {
		r.Reason = ptr("NotFound")
		return r
	}
	if reason := d.denial(m); reason != "" {
		r.Reason = &reason
		return r
	}
	if len(d.declarations) >= maxMappings {
		r.Reason = ptr("CapacityExceeded")
		return r
	}
	v := d.next()
	now := time.Now().UTC()
	ep := g.Endpoint{Address: m.ExternalAddress, Category: addressCategory(m.ExternalAddress), EndpointVersion: d.next(),
		Commit: g.Commit{Result: "Succeeded", AppliedAt: &now}, Runtime: g.Runtime{Result: "Match", CheckedAt: &now}}
	d.declarations[m.MappingID] = g.Declaration{Mapping: m, MappingVersion: v, BaseRevision: base, Phase: "Active", Endpoints: []g.Endpoint{ep}}
	d.next()
	r.Outcome = "Accepted"
	r.MappingVersion = &v
	r.Effects = []string{"MappingSaved", "OpeningStarted", "CommitSaved", "RevisionAdvanced"}
	return r
}
