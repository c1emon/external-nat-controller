//go:build integration

package controller

import (
	"testing"
	"time"

	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
)

func TestClaimDrainRisks(t *testing.T) {
	e, g, _ := emptyDeviceWithClaims(t, true)
	ctx := t.Context()
	if !drained(t, e, nil) {
		t.Fatal("empty deployment")
	}
	broken := withTestWriter(e, e.Writer)
	broken.Reader = missingClaimRoute{e.Reader}
	if ok, err := broken.claimsDrained(ctx, nil); ok || err == nil {
		t.Fatal("API failure treated as normal wait")
	}
	f := mapping.Facts{Observation: gateway.Observation{Risks: []gateway.Risk{{Scope: "Gateway", Reason: "SaveFailed"}}}}
	g.Status.PendingRound, g.Status.RoundTerm = fresh(), e.writer.term
	must(t, e.Client.Status().Update(ctx, g))
	if drained(t, e, nil) {
		t.Fatal("gateway probe in flight")
	}
	e.closing.Store(g.Status.PendingRound, closure{observed: &f})
	if drained(t, e, nil) {
		t.Fatal("unpersisted gateway risk")
	}
	e.closing.Delete(g.Status.PendingRound)
	g.Status.PendingRound, g.Status.RoundTerm = "", ""
	trackUnsafe(g, f)
	trackUnsafe(g, mapping.Facts{InvalidatedRead: true})
	must(t, e.Client.Status().Update(ctx, g))
	if drained(t, e, nil) || !locked(g.Status) {
		t.Fatal("unscoped gateway risk without journals")
	}
	rev := "3"
	trackUnsafe(g, mapping.Facts{Revision: rev, Observation: gateway.Observation{
		Header: gateway.Header{Revision: &rev}, Coverage: gateway.Coverage{Declarations: true, Runtime: true, Risks: true},
		Protection: gateway.Protection{Complete: true},
	}})
	must(t, e.Client.Status().Update(ctx, g))
	if !drained(t, e, nil) {
		t.Fatal("verified clean gateway")
	}
	for _, key := range []string{"*", "vipr-obsolete", "ext-nat-631b71ced4ed8c9c028f48a8467be54f6abaad2f44da2755a7770c6e"} {
		g.Status.UnsafeEndpoints = []string{key}
		must(t, e.Client.Status().Update(ctx, g))
		if drained(t, e, nil) {
			t.Fatal("unbounded risk", key)
		}
	}
}

func TestClaimDrainIndependentRisk(t *testing.T) {
	e, g, a, db, p, _ := unpreparedFixture(t, "Cooperative", nil)
	ctx := t.Context()
	p = mixedIndependentPlan(t, e, p)
	must(t, e.prepareReservation(ctx, db, a, p, func() bool { return true }))
	key := endpointName(p.Candidate)
	r := db[string(a.UID)]
	v := r.Entries[p.Mapping.MappingID]
	deviations := []gateway.Deviation{{TargetAddress: &v.Mapping.TargetAddress, Protocol: &v.Mapping.Protocol, TargetPort: &v.Mapping.TargetPort, Withdrawal: "Pending"}}
	rev := "3"
	f := mapping.Facts{Revision: rev, Observation: gateway.Observation{
		Header:     gateway.Header{Revision: &rev},
		Coverage:   gateway.Coverage{Declarations: true, Runtime: true, Risks: true},
		Protection: gateway.Protection{Complete: true},
		Mappings:   []gateway.Declaration{{Mapping: v.Mapping, Deviations: deviations}},
	}}
	trackUnsafe(g, f)
	must(t, e.Client.Status().Update(ctx, g))
	v.checkRisk(f, true)
	if !v.risky() {
		t.Fatal("lost device risk")
	}
	must(t, e.persist(ctx, r))
	db, err := e.recover(ctx)
	must(t, err)
	r = db[string(a.UID)]
	v = r.Entries[p.Mapping.MappingID]
	if !drained(t, e, db) || e.endpointSafe(ctx, key) {
		t.Fatal("scoped risk must block reuse but not withdrawal of Claim access")
	}
	other := v.Mapping.TargetPort + 1
	peer := v.Candidate
	peer.Mapping.TargetPort = other
	deviations[0].TargetPort = &other
	v.checkRisk(f, true)
	clean := f
	clean.Observation.Mappings = nil
	clean.Observation.Protection.EmergencyDisabled = new(bool)
	clean.Observation.Protection.Retiring = new(bool)
	trackUnsafe(g, clean)
	must(t, e.Client.Status().Update(ctx, g))
	v.Base, v.Version = rev, "4"
	v.checkRisk(clean, true)
	must(t, e.persist(ctx, r))
	if drained(t, e, db) || !affectsEndpoint(v, endpointName(peer)) {
		t.Fatal("gateway index cleared before journal risk")
	}
	if _, ok := db.share(peer); ok {
		t.Fatal("peer reused a misdirected endpoint")
	}
	v.Base, v.Version = "", ""
	v.checkRisk(clean, true)
	must(t, e.persist(ctx, r))
	if !drained(t, e, db) || affectsEndpoint(v, endpointName(peer)) {
		t.Fatal("journal risk failed to clear")
	}
	for range 17 {
		other++
		v.checkRisk(f, true)
	}
	if !v.Unscoped || !v.RiskUnknown || !affectsEndpoint(v, key) {
		t.Fatal("overflow must block all endpoints")
	}
	v.checkRisk(clean, true)
	v.Op = &operation{Kind: "Create", ID: fresh(), Term: e.writer.term, Round: fresh(), Expected: rev, Pending: true}
	v.Base = rev
	v.recordReceipt(gateway.Receipt{Risks: []gateway.Risk{{Scope: "Gateway", Reason: "SaveFailed"}}}, nil, time.Now())
	must(t, e.persist(ctx, r))
	if drained(t, e, db) {
		t.Fatal("unscoped gateway receipt allowed withdrawal")
	}
	v.Risks = nil
	v.RiskUnknown = true
	v.checkRisk(f, true)
	must(t, e.persist(ctx, r))
	if drained(t, e, db) {
		t.Fatal("unknown risk allowed withdrawal")
	}
}

func drained(t *testing.T, e *Engine, db inventory) bool {
	t.Helper()
	ok, err := e.claimsDrained(t.Context(), db)
	must(t, err)
	return ok
}
