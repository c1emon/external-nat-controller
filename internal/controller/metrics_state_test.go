package controller

import (
	"math"
	"strings"
	"testing"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	"github.com/prometheus/client_golang/prometheus"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func gatheredState(t *testing.T, r *prometheus.Registry) map[string]float64 {
	t.Helper()
	families, err := r.Gather()
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]float64)
	for _, family := range families {
		for _, metric := range family.Metric {
			key := strings.TrimPrefix(family.GetName(), "external_nat_")
			for _, label := range metric.Label {
				if strings.Contains(label.GetValue(), "private") {
					t.Fatal("unbounded label")
				}
				key += "/" + label.GetValue()
			}
			got[key] = metric.GetGauge().GetValue()
		}
	}
	return got
}

func checkStateGauges(t *testing.T, got, want map[string]float64) {
	t.Helper()
	for key, v := range want {
		if n, ok := got[key]; !ok || n != v && !(math.IsNaN(n) && math.IsNaN(v)) {
			t.Errorf("%s = %v (present=%v), want %v", key, n, ok, v)
		}
	}
}

func TestStateMetricsProjection(t *testing.T) {
	r := prometheus.NewPedanticRegistry()
	m := newStateMetrics(r)
	if len(gatheredState(t, r)) != 0 {
		t.Fatal("reported without observation")
	}
	g := &api.NATGateway{Status: api.NATGatewayStatus{
		Paused: true, PendingRound: "private", Isolation: &api.Isolation{ID: "private"},
		Frozen: []string{"*", "Firewall", "private-group", "private-other"},
	}}
	c := &cycle{batch: Batch{Name: "private", Gateway: g}}
	ep := api.EndpointResult{Eligible: "True", ConfigSynced: "True", Applied: "True", RuntimeVerified: "True", LastCheckedAt: "2026-01-01T00:00:00Z", LastAppliedAt: "2026-01-01T00:00:00Z"}
	a := api.NATMapping{Status: api.NATMappingStatus{
		Mappings: []api.MappingResult{
			{MappingID: "private-a", Eligible: "True", ConfigSynced: "True", Endpoints: []api.EndpointResult{ep, ep}},
			{MappingID: "private-b", Eligible: "True", ConfigSynced: "True", Endpoints: []api.EndpointResult{ep}, Waiting: []api.WaitingEntry{{Reason: "AdminConflict"}, {Reason: "EntryConflict"}}},
		},
		Decisions: []api.Decision{{MappingID: "private-a"}, {MappingID: "private-b"}, {Reason: "Conflict"}, {Reason: "WaitingVIP"}, {Reason: "RevisionConflict"}},
	}}
	c.batch.Mappings = []api.NATMapping{a}
	entry := &responsibility{Cleaning: true, RetryAfter: time.Now().Add(time.Minute), Op: &operation{Pending: true, RetryAfter: time.Now().Add(time.Minute)}, CreateOp: &operation{Pending: true}}
	c.db = inventory{
		"private": {journal: journal{Gateway: "private", Entries: map[string]*responsibility{"one": entry}}},
		"other":   {journal: journal{Gateway: "other", Entries: map[string]*responsibility{"two": entry}}},
	}
	m.observe(c, nil)
	m.observe(c, nil)
	checkStateGauges(t, gatheredState(t, r), map[string]float64{
		"gateway_paused": 1, "gateway_pending_confirmation": 1, "gateway_isolation_required": 1, "gateway_pending_round": 1,
		"gateway_frozen/all": 1, "gateway_frozen/firewall": 1, "gateway_frozen/group": 2,
		"mappings/Ready": 1, "mappings/PartialSuccess": 1, "mappings/Failed": 1, "mappings/Pending": 1, "mappings/Degraded": 1,
		"port_conflicts": 2, "pending_operations": 2, "cleanup_blocked": 1, "retrying_mappings": 1,
	})
	c.batch.Mappings[0].DeletionTimestamp = &metav1.Time{Time: time.Now()}
	c.db = inventory{}
	g.Status = api.NATGatewayStatus{}
	m.observe(c, nil)
	checkStateGauges(t, gatheredState(t, r), map[string]float64{
		"gateway_paused": 0, "gateway_pending_round": 0, "gateway_frozen/group": 0, "port_conflicts": 0,
		"pending_operations": 0, "cleanup_blocked": 0, "retrying_mappings": 0, "mappings/Ready": 0,
	})
	c.batch.Gateway = nil
	m.observe(c, nil)
	if len(gatheredState(t, r)) != 0 {
		t.Fatal("reported deleted gateway")
	}
	var disabled *stateMetrics
	disabled.observe(c, nil)
	disabled.clear()
}

func TestStateMetricsPluginReadFailure(t *testing.T) {
	r := prometheus.NewPedanticRegistry()
	m := newStateMetrics(r)
	c := &cycle{batch: Batch{Gateway: &api.NATGateway{}}}
	h := gateway.Header{Revision: new("42")}
	c.observedAt = time.Unix(1700000000, 0)
	limits := gateway.Limits{MaxMappings: 9, MaxEndpoints: 10}
	p := gateway.Protection{Complete: true, EmergencyDisabled: new(true), Retiring: new(false), Incidents: []gateway.Incident{{EventID: "private-incident"}}}
	c.input.Facts = mapping.Facts{
		Revision:     "42",
		Capabilities: gateway.Capabilities{Header: h, Compatibility: "Full", Permissions: []string{"Read"}, Limits: limits},
		Status:       gateway.Status{Header: h, Protection: p, Limits: limits, Usage: gateway.Usage{Mappings: new(uint64(2))}},
		Observation: gateway.Observation{Header: h, Protection: p, Coverage: gateway.Coverage{Declarations: true, Runtime: true, Risks: true},
			Risks:    []gateway.Risk{{Reason: "private-risk"}},
			Mappings: []gateway.Declaration{{Phase: "Paused", Endpoints: []gateway.Endpoint{{Commit: gateway.Commit{Result: "Failed"}}}}},
		},
	}
	m.observe(c, nil)
	got := gatheredState(t, r)
	checkStateGauges(t, got, map[string]float64{
		"plugin_capacity/limit/mappings": 9, "plugin_capacity/used/mappings": 2, "plugin_capacity/used/endpoints": math.NaN(),
		"plugin_compatibility/Full": 1, "plugin_read_denied": 0, "plugin_emergency_disabled": 1, "plugin_violations": 1,
		"plugin_paused_mappings": 1, "plugin_failed_commits": 1, "plugin_cleanup_risks": 1,
	})
	last := got["plugin_last_observation_timestamp_seconds"]
	if last != 1700000000 {
		t.Fatal("missing observation time")
	}
	c.input.Facts = mapping.Facts{Failed: true, Capabilities: gateway.Capabilities{Compatibility: "private-mode"}}
	m.observe(c, nil)
	checkStateGauges(t, gatheredState(t, r), map[string]float64{
		"plugin_last_observation_timestamp_seconds": last, "plugin_compatibility/Unknown": 1,
		"plugin_read_denied": math.NaN(), "plugin_emergency_disabled": math.NaN(), "plugin_violations": math.NaN(),
		"plugin_capacity/used/mappings": math.NaN(), "plugin_cleanup_risks": math.NaN(),
	})
	c.batch.Gateway.UID = "new"
	c.input.Facts.Capabilities.Compatibility = "CleanupOnly"
	m.observe(c, nil)
	checkStateGauges(t, gatheredState(t, r), map[string]float64{
		"plugin_last_observation_timestamp_seconds": 0, "plugin_read_denied": 1,
	})
}

func TestStateMetricsReadyRequiresCurrentBinding(t *testing.T) {
	r := prometheus.NewPedanticRegistry()
	m := newStateMetrics(r)
	g := &api.NATGateway{ObjectMeta: metav1.ObjectMeta{UID: "gateway", Generation: 2}}
	g.Status = api.NATGatewayStatus{ConfirmedBy: "confirmation", Connection: connection(g.Spec), GatewayUID: string(g.UID),
		Conditions: []metav1.Condition{{Type: "Ready", Status: metav1.ConditionTrue, ObservedGeneration: g.Generation}}}
	c := &cycle{batch: Batch{Gateway: g}}
	m.observe(c, nil)
	checkStateGauges(t, gatheredState(t, r), map[string]float64{"gateway_ready": 1, "gateway_pending_confirmation": 0})
	m.invalidate(g)
	checkStateGauges(t, gatheredState(t, r), map[string]float64{"gateway_ready": 0})
	m.observe(c, errSync)
	checkStateGauges(t, gatheredState(t, r), map[string]float64{"gateway_ready": 0})
	g.Status.Paused = true
	m.observe(c, nil)
	checkStateGauges(t, gatheredState(t, r), map[string]float64{"gateway_ready": 0, "gateway_paused": 1})
	g.Status.Paused = false
	g.Generation++
	m.observe(c, nil)
	checkStateGauges(t, gatheredState(t, r), map[string]float64{"gateway_ready": 0})
}

func TestRetirementGauges(t *testing.T) {
	r := prometheus.NewPedanticRegistry()
	m := newStateMetrics(r)
	g := &api.NATGateway{}
	c := &cycle{batch: Batch{Gateway: g}}
	g.Status.DeviceRetiring = true
	m.observe(c, nil)
	checkStateGauges(t, gatheredState(t, r), map[string]float64{"gateway_retiring": 1, "gateway_retired": 0})
	g.Status.Retired = true
	m.observe(c, nil)
	checkStateGauges(t, gatheredState(t, r), map[string]float64{"gateway_retiring": 0, "gateway_retired": 1})
}
