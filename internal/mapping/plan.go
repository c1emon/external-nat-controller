package mapping

import (
	"slices"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
)

type Prior struct {
	Source         string // Optional display hint, independent of intent and evidence.
	Pending        bool
	ReservationUID string
	Candidate
	Intent   Intent
	Evidence Evidence
	Cleaning bool
}

type Input struct {
	Gateway       *api.NATGateway
	PolicyVersion string
	Current       bool
	Requests      []Request
	Old           []Prior
	Facts         Facts
	Now           time.Time
}

type Plan struct {
	Candidate
	// Keep the resolved choice with its decision. Index names the public
	// group, which can contain several independently missing VIPs.
	choice Choice
	// Selection can survive a blocked action. Conversely an unselected
	// candidate can carry an existing identity for display alone.
	Selected                                                        bool
	Index                                                           int
	Generation                                                      int64
	GatewayUID, Connection, PolicyVersion, Revision, ServiceVersion string
	// Only Add proposes a new write, still subject to live checks.
	Action, Reason string
	Evidence       Evidence
	Depends        []string
}

const (
	Keep    = "Keep"
	Add     = "Add"
	Wait    = "Wait"
	Cleanup = "Cleanup"
)

func (in Input) base(r Request) Plan {
	p := Plan{Index: -1, PolicyVersion: in.PolicyVersion, Revision: in.Facts.Revision, Action: Wait}
	if r.App != nil {
		p.Generation = r.App.Generation
		p.Owner.MappingUID = string(r.App.UID)
	}
	if r.Service != nil {
		p.ServiceVersion = r.Service.ResourceVersion
	}
	if g := in.Gateway; g != nil {
		p.GatewayUID = string(g.UID)
		p.Connection = g.Status.Connection
	}
	return p
}

func (in Input) gate(r Request, c Candidate) string {
	g := in.Gateway
	if r.App.DeletionTimestamp != nil {
		return "Withdrawn"
	}
	if r.OverLimit {
		return "CapacityExceeded"
	}
	if !in.Current {
		return "PolicyPending"
	}
	if g == nil || g.DeletionTimestamp != nil {
		return "WaitingGateway"
	}
	s := g.Status
	if s.Paused || s.DeviceRetiring || s.Retired || s.Retiring || s.PendingRound != "" {
		return "GatewayBlocked"
	}
	if s.ConfirmedBy == "" || s.GatewayUID != string(g.UID) {
		return "Unconfirmed"
	}
	if s.WriteUntil != nil && s.WriteUntil.Time.After(in.Now) || s.AllUntil != nil && s.AllUntil.Time.After(in.Now) {
		return "Backoff"
	}
	if in.Facts.Reason != "" {
		return in.Facts.Reason
	}
	if in.Facts.Revision == "" {
		return "Unknown"
	}
	scope := string(c.Group)
	if c.Mapping.Mode == "Firewall" {
		scope = "Firewall"
	}
	if slices.Contains(s.Frozen, "*") || slices.Contains(s.Frozen, scope) {
		return "Frozen"
	}
	return ""
}

// Plans keeps prior responsibilities first, then emits one result per
// unresolved request or choice. Only the final pass may grant an Add.
func (in Input) Plans() []Plan {
	plans, _ := in.PlanRequests(nil)
	return plans
}

// RequestPlan is valid for one planning pass. Rows excludes prior journal
// entries. A missing or duplicate ID cannot establish a unique selection.
type RequestPlan struct {
	Request
	Rows []Plan
	ByID map[string]*Plan
}

func IndexRequest(r Request, rows []Plan) RequestPlan {
	q := RequestPlan{Request: r, Rows: rows, ByID: make(map[string]*Plan, len(rows))}
	var count int64
	lower := false
	for i := range rows {
		p := &rows[i]
		if p.Index < 0 || p.Owner.MappingUID != string(r.App.UID) {
			continue
		}
		count++
		lower = lower || p.choice.variableWidth
		id := p.Mapping.MappingID
		if id == "" {
			continue
		}
		if _, seen := q.ByID[id]; seen {
			q.ByID[id] = nil
		} else {
			q.ByID[id] = p
		}
	}
	if r.Reason == "" && count >= r.LogicalCount {
		q.LogicalCount, q.CountLowerBound = count, lower
		q.OverLimit = r.OverLimit || count > int64(r.Policy.MappingLimit())
	}
	return q
}

// PlanRequests checks storage after VIP selection has settled the logical
// width, before any new member can compete. Rows reference the final
// decisions in the ordered plan, including any changes from arbitration.
func (in Input) PlanRequests(fits func(RequestPlan) bool) ([]Plan, map[string]RequestPlan) {
	a := planner{in: in, old: map[string]*original{}, cleaning: map[string]bool{}, counts: map[string]int{}}
	a.collectPrior()
	requests := a.collectCandidates(fits)
	a.arbitrate()
	a.inspectPrior()
	return a.out, requests
}

type planner struct {
	in  Input
	out []Plan
	// Include unowned device declarations in held, never in old.
	held     []Candidate
	shared   map[socket]sharing
	old      map[string]*original
	cleaning map[string]bool
	counts   map[string]int
	contend  []int
	unknown  []Candidate
}

type original struct {
	source string
	shown  int // index in out, or -1 until a declaration is selected
}

func (a *planner) collectPrior() {
	a.shared = map[socket]sharing{}
	apps := map[string]Request{}
	for _, r := range a.in.Requests {
		apps[string(r.App.UID)] = r
	}

	for _, v := range a.in.Old {
		a.held = append(a.held, v.Candidate)
		p := a.planPrior(apps[v.Owner.MappingUID], v)
		a.out = append(a.out, p)
		a.recordHolder(v.Candidate, v.ReservationUID, p.Action != Keep)
	}
	for _, d := range a.in.Facts.Observation.Mappings {
		if a.old[d.Mapping.MappingID] == nil {
			c := Candidate{Mapping: d.Mapping}
			a.held = append(a.held, c)
			a.recordHolder(c, "", true)
		}
	}
}

func (a *planner) planPrior(r Request, v Prior) Plan {
	in := a.in
	p := in.base(r)
	p.Candidate = v.Candidate
	p.Evidence = v.Evidence
	id := v.Mapping.MappingID
	mismatch := canonical(v.Intent.Mapping) != canonical(v.Mapping)
	for _, d := range in.Facts.Observation.Mappings {
		if d.Mapping.MappingID == id && (canonical(d.Mapping) != canonical(v.Mapping) || d.BaseRevision != v.Intent.BaseRevision || v.Intent.MappingVersion != "" && v.Intent.MappingVersion != d.MappingVersion) {
			mismatch = true
		}
	}

	if mismatch || id == "" || in.Gateway == nil || v.Owner.GatewayUID != p.GatewayUID || v.Intent.Mapping.MappingID != id {
		p.Reason = "OwnershipUnknown"
		return p
	}
	a.old[id] = &original{source: v.Source, shown: -1}
	if reason := in.invalid(r, v); reason != "" {
		p.Action, p.Reason = Cleanup, reason
		a.cleaning[id] = true
		return p
	}
	if v.Pending {
		p.Reason = "OperationUnknown"
		return p
	}
	p.Action, p.Reason = Keep, "Verify"
	return p
}

// Inspect the same selection that drives eligibility, including exclusions
// for other owners. Ambiguous or failed choices cannot advance runtime.
func (a *planner) inspectPrior() {
	f := a.in.Facts
	if f.Revision == "" || !f.Observation.Coverage.Declarations || len(a.in.Old) == 0 {
		return
	}
	selected := map[string]bool{}
	for _, p := range a.out[len(a.in.Old):] {
		id := p.Mapping.MappingID
		if p.Selected && a.old[id] != nil {
			selected[id] = true
		}
	}
	for i, v := range a.in.Old {
		if a.out[i].Action != Keep {
			continue
		}
		view := f.Observation
		view.Coverage.Runtime = view.Coverage.Runtime && selected[v.Mapping.MappingID]
		a.out[i].Evidence = Inspect(v.Intent, view, &v.Evidence)
	}
}

func Public(r Request, plans []Plan) api.NATMappingStatus {
	s := api.NATMappingStatus{ObservedGeneration: r.App.Generation, Reason: r.Reason}
	if r.Reason != "" || r.OverLimit {
		return s
	}
	for _, p := range plans {
		if decision, _, ok := p.DecisionFor(r); ok {
			s.Decisions = append(s.Decisions, decision)
		}
	}
	return s
}

// DeclarationSource is optional display metadata for a newly held ID.
func (p Plan) DeclarationSource() string { return p.choice.Source }

// DecisionFor excludes prior records and other applicants from both
// the read-only decision list and protected status projection.
func (p Plan) DecisionFor(r Request) (api.Decision, Choice, bool) {
	if r.Reason != "" || p.Index < 0 || p.Owner.MappingUID != string(r.App.UID) {
		return api.Decision{}, Choice{}, false
	}
	c := p.choice
	d := c.Decision()
	d.Index, d.Reason = int32(p.Index), p.Reason
	if p.Selected && p.Mapping.MappingID != "" {
		d.MappingID = p.Mapping.MappingID
		d.ReservationMode = p.Reservation
	}
	return d, c, true
}

// Decision contains only selectors visible after local authorization.
func (c Choice) Decision() api.Decision {
	return api.Decision{Index: int32(c.Index), Family: c.Family, Protocol: c.Protocol, Reason: c.Reason,
		ExternalAddress: c.ExternalAddress, TargetAddress: c.TargetAddress, ExternalPort: int32(c.ExternalPort), TargetPort: int32(c.TargetPort)}
}
