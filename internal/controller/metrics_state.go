package controller

import (
	"math"
	"slices"
	"sync/atomic"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/mapping"
	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/apimachinery/pkg/api/meta"
)

// A scrape sees one immutable batch, never a reset followed by partial counts.
// No object, journal or device response is retained for collection.
type stateMetrics struct {
	current atomic.Pointer[stateSnapshot]
}

type stateSnapshot struct {
	uid, connection                                                      string
	ready, paused, pending, retiring, retired, isolation, round          bool
	all, firewall, groups                                                float64
	states                                                               map[string]float64
	conflicts, operations, cleanup, retries                              float64
	compatibility                                                        string
	denied, observed, emergency, violations, devicePaused, failed, risks float64
	maxMappings, maxEndpoints, mappings, endpoints                       float64
}

func newStateMetrics(r prometheus.Registerer) *stateMetrics {
	if r == nil {
		return nil
	}
	m := &stateMetrics{}
	r.MustRegister(m)
	return m
}

func (*stateMetrics) Describe(ch chan<- *prometheus.Desc) {
	// The live collector has no samples before the first selected batch.
	var sample stateMetrics
	sample.current.Store(&stateSnapshot{})
	prometheus.DescribeByCollect(&sample, ch)
}

func (m *stateMetrics) Collect(ch chan<- prometheus.Metric) {
	if s := m.current.Load(); s != nil {
		s.collect(ch)
	}
}

func (m *stateMetrics) clear() {
	if m != nil {
		m.current.Store(nil)
	}
}

// Keep the previous counts for diagnosis if recovery failed before a
// complete batch was available. Never carry Ready across that failure.
func (m *stateMetrics) invalidate(g *api.NATGateway) {
	last := m.current.Load()
	if last == nil {
		return
	}
	if g == nil || last.uid != string(g.UID) || last.connection != connection(g.Spec) {
		m.clear()
		return
	}
	s := *last
	s.ready = false
	m.current.Store(&s)
}

func (m *stateMetrics) observe(c *cycle, failure error) {
	if m == nil || c == nil {
		return
	}
	g := c.batch.Gateway
	if g == nil {
		m.clear()
		return
	}
	st := &g.Status
	s := &stateSnapshot{
		uid: string(g.UID), connection: st.Connection,
		paused: st.Paused, pending: st.ConfirmedBy == "" || st.GatewayUID != string(g.UID) || st.Connection != connection(g.Spec),
		retiring: st.RetirementInProgress(), retired: st.Retired,
		isolation: st.Isolation != nil && st.Isolation.ConfirmedBy == "", round: st.PendingRound != "",
		states: make(map[string]float64),
	}
	// Some paths return before updateManagement. A previous Ready must
	// not mask a newly persisted pause, pending round or changed binding.
	condition := meta.FindStatusCondition(st.Conditions, "Ready")
	s.ready = failure == nil && condition != nil && condition.Status == "True" && condition.ObservedGeneration == g.Generation &&
		c.retryErr == nil && g.DeletionTimestamp == nil && !s.pending && !s.paused && !s.retiring && !s.retired && !s.isolation && !s.round
	for _, scope := range st.Frozen {
		switch scope {
		case "*":
			s.all = 1
		case "Firewall":
			s.firewall = 1
		default:
			s.groups++
		}
	}
	for i := range c.batch.Mappings {
		a := &c.batch.Mappings[i]
		if a.DeletionTimestamp == nil && a.Generation == a.Status.ObservedGeneration {
			s.countMappings(&a.Status)
		}
	}
	now := time.Now()
	for _, r := range c.db {
		if r.Gateway != c.batch.Name {
			continue
		}
		for _, v := range r.Entries {
			if v.Cleaning {
				s.cleanup++
			}
			if v.RetryAfter.After(now) || v.Op != nil && v.Op.RetryAfter.After(now) {
				s.retries++
			}
			for _, op := range []*operation{v.Op, v.CreateOp} {
				if op != nil && op.Pending {
					s.operations++
				}
			}
		}
	}
	if prev := m.current.Load(); prev != nil && prev.uid == s.uid && prev.connection == s.connection {
		s.observed = prev.observed
	}
	s.plugin(c.input.Facts, c.observedAt)
	m.current.Store(s)
}

func portConflict(reason string) bool {
	return reason == "Conflict" || reason == "EntryConflict" || reason == "AdminConflict"
}

// Use the public summary rules per logical row. A Decision accompanying a
// result is its explanation, and waiting addresses are not separate mappings.
func (s *stateSnapshot) countMappings(status *api.NATMappingStatus) {
	seen := make(map[string]bool, len(status.Mappings))
	for i := range status.Mappings {
		r := &status.Mappings[i]
		seen[r.MappingID] = true
		s.states[assess(&api.NATMappingStatus{Mappings: status.Mappings[i : i+1]}).State]++
		if portConflict(r.Reason) || slices.ContainsFunc(r.Waiting, func(w api.WaitingEntry) bool { return portConflict(w.Reason) }) {
			s.conflicts++
		}
	}
	for i, d := range status.Decisions {
		if d.MappingID != "" && seen[d.MappingID] {
			continue
		}
		s.states[assess(&api.NATMappingStatus{Decisions: status.Decisions[i : i+1]}).State]++
		if portConflict(d.Reason) {
			s.conflicts++
		}
	}
}

func stateFlag(v bool) float64 {
	if v {
		return 1
	}
	return 0
}

// Unknown device counts must never imply recovery. Keep the time of the
// last complete observation across failed reads, scoped to this binding.
func (s *stateSnapshot) plugin(f mapping.Facts, now time.Time) {
	unknown := math.NaN()
	s.denied, s.emergency, s.violations = unknown, unknown, unknown
	s.devicePaused, s.failed, s.risks = unknown, unknown, unknown
	s.maxMappings, s.maxEndpoints, s.mappings, s.endpoints = unknown, unknown, unknown, unknown
	s.compatibility = "Unknown"
	cap := f.Capabilities
	switch cap.Compatibility {
	case "Full", "CleanupOnly", "Unsupported":
		s.compatibility = cap.Compatibility
		s.denied = stateFlag(!slices.Contains(cap.Permissions, "Read"))
	}
	o := f.Observation
	p, q := f.Status.Protection, o.Protection
	if p.EmergencyDisabled != nil && *p.EmergencyDisabled || q.EmergencyDisabled != nil && *q.EmergencyDisabled {
		s.emergency = 1
	} else if p.EmergencyDisabled != nil && q.EmergencyDisabled != nil && p.Complete && q.Complete {
		s.emergency = 0
	}
	if p.Complete && q.Complete || len(p.Incidents)+len(q.Incidents) > 0 {
		events := map[string]bool{}
		for _, incident := range p.Incidents {
			events[incident.EventID] = true
		}
		for _, incident := range q.Incidents {
			events[incident.EventID] = true
		}
		s.violations = float64(len(events))
	}
	if f.InvalidatedRead || f.Revision == "" || s.denied != 0 {
		return
	}
	if cap.Revision != nil && *cap.Revision == f.Revision && f.Status.Revision != nil && *f.Status.Revision == f.Revision && cap.Limits == f.Status.Limits {
		s.maxMappings, s.maxEndpoints = float64(cap.Limits.MaxMappings), float64(cap.Limits.MaxEndpoints)
		if n := f.Status.Usage.Mappings; n != nil {
			s.mappings = float64(*n)
		}
		if n := f.Status.Usage.Endpoints; n != nil {
			s.endpoints = float64(*n)
		}
	}
	if o.Revision == nil || *o.Revision != f.Revision {
		return
	}
	paused, failed := 0, 0
	for _, d := range o.Mappings {
		if d.Phase == "Paused" {
			paused++
		}
		for _, ep := range d.Endpoints {
			if ep.Commit.Result == "Failed" {
				failed++
			}
		}
	}
	complete := mapping.CompleteCoverage(o.Coverage)
	if complete || paused > 0 {
		s.devicePaused = float64(paused)
	}
	if complete || failed > 0 {
		s.failed = float64(failed)
	}
	if complete || len(o.Risks) > 0 {
		s.risks = float64(len(o.Risks))
	}
	if complete && p.Complete && q.Complete && !now.IsZero() {
		s.observed = float64(now.Unix())
	}
}

func (s *stateSnapshot) collect(ch chan<- prometheus.Metric) {
	gauge := func(name, help string, labels ...string) func(float64, ...string) {
		desc := prometheus.NewDesc("external_nat_"+name, help, labels, nil)
		return func(value float64, values ...string) {
			ch <- prometheus.MustNewConstMetric(desc, prometheus.GaugeValue, value, values...)
		}
	}
	gauge("gateway_ready", "Whether the current gateway is ready without a pending management restriction.")(stateFlag(s.ready))
	gauge("gateway_paused", "Whether the controller has paused new mappings.")(stateFlag(s.paused))
	gauge("gateway_pending_confirmation", "Whether the gateway binding needs confirmation.")(stateFlag(s.pending))
	frozen := gauge("gateway_frozen", "Frozen scopes by type, counting groups without their names.", "scope")
	frozen(s.all, "all")
	frozen(s.firewall, "firewall")
	frozen(s.groups, "group")
	gauge("gateway_retiring", "Whether retirement is in progress on either side.")(stateFlag(s.retiring))
	gauge("gateway_retired", "Whether the gateway has retired.")(stateFlag(s.retired))
	gauge("gateway_isolation_required", "Whether isolation awaits confirmation.")(stateFlag(s.isolation))
	gauge("gateway_pending_round", "Whether a management round remains unverified.")(stateFlag(s.round))
	gauge("pending_operations", "Journal operations awaiting a definitive result.")(s.operations)
	gauge("cleanup_blocked", "Mapping responsibilities still awaiting cleanup completion.")(s.cleanup)
	gauge("retrying_mappings", "Mapping responsibilities in retry backoff at the last reconciliation.")(s.retries)
	rows := gauge("mappings", "Current published logical mapping rows by state.", "state")
	for _, state := range []string{"Ready", "Pending", "PartialSuccess", "Failed", "Degraded"} {
		rows(s.states[state], state)
	}
	gauge("port_conflicts", "Logical mapping rows blocked by public entry conflicts.")(s.conflicts)
	mode := gauge("plugin_compatibility", "Reported plugin compatibility mode.", "mode")
	for _, v := range []string{"Full", "CleanupOnly", "Unsupported", "Unknown"} {
		mode(stateFlag(s.compatibility == v), v)
	}
	gauge("plugin_read_denied", "Whether plugin capabilities lack Read permission.")(s.denied)
	gauge("plugin_last_observation_timestamp_seconds", "Controller time of last complete plugin observation, zero before the first.")(s.observed)
	gauge("plugin_emergency_disabled", "Whether the plugin is emergency disabled.")(s.emergency)
	gauge("plugin_violations", "Distinct incident IDs reported by plugin protection.")(s.violations)
	gauge("plugin_paused_mappings", "Plugin declarations in Paused phase.")(s.devicePaused)
	gauge("plugin_failed_commits", "Plugin endpoints currently reporting a failed commit.")(s.failed)
	gauge("plugin_cleanup_risks", "Risk records in the plugin observation.")(s.risks)
	capacity := gauge("plugin_capacity", "Plugin usage and limits by resource.", "resource", "kind")
	capacity(s.maxMappings, "mappings", "limit")
	capacity(s.maxEndpoints, "endpoints", "limit")
	capacity(s.mappings, "mappings", "used")
	capacity(s.endpoints, "endpoints", "used")
}
