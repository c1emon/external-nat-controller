package mapping

func scopeWidth(choices []Choice) int {
	n := 1
	for n < len(choices) && choices[0].scope != nil && choices[n].scope == choices[0].scope {
		n++
	}
	return n
}

func (a *planner) collectCandidates(fits func(RequestPlan) bool) map[string]RequestPlan {
	start := len(a.out)
	ends := make([]int, 0, len(a.in.Requests))
	for _, r := range a.in.Requests {
		a.collectRequest(r)
		ends = append(ends, len(a.out))
	}
	// Build indexes only after the last append, so pointers remain valid
	// as the arbitration pass updates decisions in place.
	requests := make(map[string]RequestPlan, len(ends))
	for i, end := range ends {
		q := IndexRequest(a.in.Requests[i], a.out[start:end])
		if q.Reason == "" && !q.OverLimit && fits != nil && !fits(q) {
			q.OverLimit = true
		}
		requests[string(q.App.UID)] = q
		for j := range q.Rows {
			p := &q.Rows[j]
			// Resolve duplicate ownership using the original selection result first.
			if p.Reason == "Unknown" && p.choice.Reason == "" && len(p.choice.Options) > 0 && len(p.Depends) == 0 {
				p.Reason = a.unknownCheck()
			}
			if p.Reason != "" || p.Mapping.MappingID == "" {
				continue
			}
			if q.OverLimit {
				p.Reason = "CapacityExceeded"
			} else {
				a.contend = append(a.contend, start+j)
			}
		}
		start = end
	}
	kept := a.unknown[:0]
	for _, c := range a.unknown {
		if !requests[c.Owner.MappingUID].OverLimit {
			kept = append(kept, c)
		}
	}
	a.unknown = kept
	return requests
}

func (a *planner) collectRequest(r Request) {
	if r.Reason != "" {
		p := a.in.base(r)
		p.Reason = r.Reason
		a.out = append(a.out, p)
		return
	}
	for choices := r.Choices; len(choices) > 0; {
		n := scopeWidth(choices)
		for _, choice := range a.selectScope(r, choices[:n]) {
			a.out = append(a.out, a.planChoice(r, choice))
		}
		choices = choices[n:]
	}
}

// WithPlanCounts applies the VIP selection used for the plan to the
// admission-time lower bound. Use this copy for storage and status checks.
func (r Request) WithPlanCounts(plans []Plan) Request {
	return IndexRequest(r, plans).Request
}

// CapacityBounds computes the possible widths from authorized choices
// and known mapping IDs with their declaration indices. Direct has width
// one, DNAT uses all authorized members. This never grants admission.
func (r Request) CapacityBounds(members map[string]int) (int64, int64) {
	if len(r.Choices) == 0 {
		return r.LogicalCount, r.LogicalCount
	}
	low, high := int64(len(r.Choices)), int64(len(r.Choices))
	for choices := r.Choices; len(choices) > 0; {
		n := scopeWidth(choices)
		scope := choices[:n]
		choices = choices[n:]
		if !scope[0].variableWidth {
			continue
		}
		// The first member carries both the Direct alternative and every
		// DNAT VIP. A retained sibling can also establish the DNAT width.
		mode := ""
		for _, ch := range scope {
			for _, o := range ch.Options {
				if i, ok := members[o.Mapping.MappingID]; ok && i == ch.Index {
					mode = o.Mapping.Mode
				}
			}
		}
		if mode != "DNAT" {
			low -= int64(n - 1)
		}
		if mode == "Firewall" {
			high -= int64(n - 1)
		}
	}
	return low, high
}

// A missing check can block either the whole VIP selection or one member.
// Keep explicit local decisions and the ownership/competition logic independent.
func (a *planner) unknownCheck() string {
	switch a.in.Facts.Reason {
	case "ProtectionUnknown", "GatewayHealthUnknown", "GatewayHealthDegraded":
		return a.in.Facts.Reason
	}
	return "Unknown"
}

// A family's VIP selection precedes expansion across static addresses.
// The gateway may deny a different VIP on each member. Choosing locally per
// address in that case would split one request across two different targets.
func (a *planner) selectScope(r Request, choices []Choice) []Choice {
	if len(choices) < 2 || !choices[0].variableWidth && (len(choices[0].Options) < 2 || choices[0].Reason != "") {
		return choices
	}
	var all Choice
	for _, ch := range choices {
		all.Options = append(all.Options, ch.Options...)
	}
	unresolved := func(reason string) []Choice {
		if choices[0].variableWidth {
			// There is no selected mode yet. Reserve a single unresolved
			// result and carry all alternatives for the common diagnosis.
			c := choices[0]
			c.ExternalAddress, c.TargetAddress, c.Options, c.Reason = "", "", all.Options, reason
			return []Choice{c}
		}
		if reason == "" {
			return choices
		}
		out := append([]Choice(nil), choices...)
		for i := range out {
			out[i].Reason = reason
			out[i].TargetAddress = ""
		}
		return out
	}
	if choices[0].Reason != "" {
		return unresolved(choices[0].Reason)
	}
	decisions, _ := a.decisions(all, &Plan{})
	possible := map[string]bool{}
	allowed := map[string]bool{}
	held := map[string]bool{}
	for _, c := range all.Options {
		vip, id := c.Mapping.TargetAddress, c.Mapping.MappingID
		if a.old[id] != nil {
			held[vip] = true
		}
		if decisions[id] != "Deny" {
			possible[vip] = true
		}
		if decisions[id] == "Allow" {
			allowed[vip] = true
		}
	}
	if len(possible) > 1 || len(held) > 1 {
		reason := "AmbiguousVIP"
		if len(allowed) < 2 && len(held) < 2 {
			reason = a.unknownCheck()
			for _, c := range all.Options {
				if decisions[c.Mapping.MappingID] != "Deny" && a.in.gate(r, c) == "" {
					a.unknown = append(a.unknown, c)
				}
			}
		}
		return unresolved(reason)
	}
	if len(held) != 0 {
		// A denied or unsupported original retains its responsibility.
		// Its other addresses cannot silently switch to another VIP.
		possible = held
	}
	if len(possible) == 0 {
		return unresolved("")
	}
	out := make([]Choice, 0, len(choices))
	for _, ch := range choices {
		for _, c := range ch.Options {
			if possible[c.Mapping.TargetAddress] {
				ch.variableWidth = false
				ch.TargetAddress, ch.ExternalAddress = c.Mapping.TargetAddress, c.Mapping.ExternalAddress
				ch.Options = []Candidate{c}
				out = append(out, ch)
				break
			}
		}
	}
	return out
}

func (a *planner) planChoice(r Request, choice Choice) Plan {
	p := a.in.base(r)
	p.Index = choice.Index
	p.choice = choice
	c, why := a.selectCandidate(r, choice, &p)
	// Preserve one locally authorized existing identity for publication
	// only. Keep the failure so it cannot qualify or contend.
	switch why {
	case "Unknown", "Denied", "UnsupportedProfile", "InterfaceNotReady", "StaticAddressUnavailable":
		if len(choice.Options) == 1 && a.old[choice.Options[0].Mapping.MappingID] != nil {
			c = choice.Options[0]
		}
	}

	if id := c.Mapping.MappingID; id != "" {
		a.counts[id]++
		// Project an owned ID only once. Extra copies get a decision, not
		// the original's evidence or a second claim on its eligibility.
		// For new IDs arbitration still rejects every copy.
		if old := a.old[id]; old != nil {
			if old.shown >= 0 {
				previous := &a.out[old.shown]
				// The hint may break a tie only between equivalent decisions.
				// A display-only failure cannot displace a selected identity.
				replace := why == "" && !previous.Selected
				if previous.Candidate == c && (why == "" && previous.Selected || why == previous.Reason) {
					replace = preferSource(old.source, choice.Source, previous.choice.Source)
				}
				if !replace {
					p.Reason = "Duplicate"
					return p
				}
				previous.Candidate = Candidate{Owner: Owner{MappingUID: c.Owner.MappingUID}}
				previous.Reason, previous.Selected = "Duplicate", false
			}
			old.shown = len(a.out)
		}
		p.Candidate = c
		p.Selected = why == ""
		switch {
		case p.Selected && a.old[id] != nil:
			why = "Existing"
		case why == "":
			why = a.in.gate(r, c)
			if why == "" {
				why = a.heldConflict(&p)
			}
		}
	}
	p.Reason = why
	return p
}

func (a *planner) selectCandidate(r Request, choice Choice, p *Plan) (Candidate, string) {
	if choice.Reason != "" {
		return Candidate{}, choice.Reason
	}
	decisions, unsupported := a.decisions(choice, p)
	if unsupported > 0 && unsupported == len(choice.Options) {
		return Candidate{}, "UnsupportedProfile"
	}
	c, why := choice.Select(decisions)
	// A family choice grants one VIP. Losing a profile or a device check
	// does not retire its existing declaration, even when another VIP has
	// a different external address and would pass both collision checks.
	if why == "" && a.old[c.Mapping.MappingID] == nil {
		var retained Candidate
		for _, o := range choice.Options {
			id := o.Mapping.MappingID
			if a.old[id] == nil {
				continue
			}
			if a.cleaning[id] {
				p.Depends = append(p.Depends, id)
				return c, "CleanupPending"
			}
			if retained.Mapping.MappingID != "" {
				return Candidate{}, "AmbiguousVIP"
			}
			retained = o
		}
		if id := retained.Mapping.MappingID; id != "" {
			switch {
			case a.in.Facts.CheckBlock(retained.Mapping) == "UnsupportedProfile":
				return retained, "UnsupportedProfile"
			case a.in.Facts.Decisions[id] == "Deny":
				return retained, "Denied"
			default:
				return Candidate{}, "Conflict"
			}
		}
	}
	if why == "Denied" && len(p.Depends) > 0 {
		why = "Conflict"
	}
	if why == "Unknown" {
		// An unknown alternative can affect the whole choice. Only retain
		// conflict scope for candidates that can contend in their own scope.
		block := ""
		for _, o := range choice.Options {
			decision := decisions[o.Mapping.MappingID]
			if decision == "Deny" {
				continue
			}
			if a.in.gate(r, o) == "" {
				a.unknown = append(a.unknown, o)
			}
			if decision != "Allow" {
				reason := a.in.Facts.CheckBlock(o.Mapping)
				if reason == "" || block != "" && block != reason {
					reason = "Unknown"
				}
				block = reason
			}
		}
		if block != "" {
			why = block
		}
	}
	return c, why
}

func (a *planner) decisions(choice Choice, p *Plan) (map[string]string, int) {
	decisions := map[string]string{}
	unsupported := 0
	for _, o := range choice.Options {
		id := o.Mapping.MappingID
		// No correlated read means neither a usable check nor proof that
		// an existing shared target has lost its profile. Do not infer a
		// conflict with its other holders from an empty capability set.
		if a.in.Facts.Revision == "" || a.in.Facts.InvalidatedRead {
			decisions[id] = "Unknown"
			continue
		}
		block := a.in.Facts.CheckBlock(o.Mapping)
		// Capability loss suspends restoration of the whole affected
		// endpoint without revoking any declaration or claim.
		if block == "UnsupportedProfile" || a.old[id] != nil && !a.shared[targetKey(o.Mapping)].allowed(a.in.Facts.Capabilities) {
			decisions[id] = "Deny"
			unsupported++
			continue
		}
		decisions[id] = a.in.Facts.Decisions[id]
		if block != "" && a.in.Facts.Interfaces != nil {
			decisions[id] = "Unknown"
		}
		if decisions[id] != "Deny" && a.in.uncertainConflict(o) {
			decisions[id] = "Unknown"
		}
		for _, h := range a.held {
			if h.Mapping.MappingID == id && a.old[id] == nil {
				decisions[id] = "Unknown"
				continue
			}
			if h.Owner.MappingUID != o.Owner.MappingUID && a.conflictsWithHeld(o, h) {
				decisions[id] = "Deny"
				p.Depends = append(p.Depends, h.Mapping.MappingID)
			}
		}
	}

	return decisions, unsupported
}

// A replacement must wait for the applicant's own cleanup before
// evaluating other held entries, including unowned declarations.
func (a *planner) heldConflict(p *Plan) string {
	c := p.Candidate
	// An excluded alternative can already have dependencies. Only
	// collisions with the selected candidate block it here.
	priorDeps := len(p.Depends)
	for _, h := range a.held {
		if !a.cleaning[h.Mapping.MappingID] || h.Owner.MappingUID != c.Owner.MappingUID || h.Mapping.Protocol != c.Mapping.Protocol || h.Mapping.Family != c.Mapping.Family {
			continue
		}
		if collision(h, c) || h.Mapping.ExternalPort == c.Mapping.ExternalPort && h.Mapping.TargetPort == c.Mapping.TargetPort {
			p.Depends = append(p.Depends, h.Mapping.MappingID)
		}
	}
	if len(p.Depends) > priorDeps {
		return "CleanupPending"
	}
	for _, h := range a.held {
		if h.Mapping.MappingID == c.Mapping.MappingID || a.conflictsWithHeld(c, h) {
			p.Depends = append(p.Depends, h.Mapping.MappingID)
		}
	}
	if len(p.Depends) > priorDeps {
		return "Conflict"
	}
	return ""
}

func (a *planner) arbitrate() {
	// Remove duplicates before testing external keys. An invalid newcomer
	// must not prevent an unrelated legal entry from sharing its target.
	external := map[listener]int{}
	uncertain := map[listener]bool{}
	for _, i := range a.contend {
		p := &a.out[i]
		if a.counts[p.Mapping.MappingID] > 1 {
			p.Reason = "Duplicate"
			continue
		}
		external[externalKey(p.Candidate)]++
	}
	for _, c := range a.unknown {
		uncertain[externalKey(c)] = true
	}

	groups := map[socket]sharing{}
	for _, i := range a.contend {
		p := &a.out[i]
		if p.Reason != "" {
			continue
		}
		key := externalKey(p.Candidate)
		switch {
		case external[key] > 1:
			p.Reason = "Conflict"
		case uncertain[key]:
			p.Reason = "Unknown"
		}
		// A first-time contender participates on both keys. Repeated
		// public sockets do not add a new address or port to the shape.
		target := targetKey(p.Mapping)
		s, ok := groups[target]
		if !ok {
			s = a.shared[target]
		}
		s.include(p.Candidate)
		groups[target] = s
	}
	// Evaluate all viable newcomers together, not in encounter order.
	// Unknowns only block peers when their presence could change eligibility.
	blocked := map[socket]string{}
	for key, s := range groups {
		if !s.allowed(a.in.Facts.Capabilities) {
			blocked[key] = "Conflict"
		}
	}
	for _, c := range a.unknown {
		key := targetKey(c.Mapping)
		if s, ok := groups[key]; ok && blocked[key] == "" {
			s.include(c)
			if !s.allowed(a.in.Facts.Capabilities) {
				blocked[key] = "Unknown"
			}
			groups[key] = s
		}
	}
	for _, i := range a.contend {
		p := &a.out[i]
		if p.Reason != "" {
			continue
		}
		if why := blocked[targetKey(p.Mapping)]; why != "" {
			p.Reason = why
			continue
		}
		p.Action, p.Reason = Add, "PendingProtection"
	}
}
