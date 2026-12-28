package mapping

func (a *planner) collectCandidates() {
	for _, r := range a.in.Requests {
		if r.Reason != "" {
			p := a.in.base(r)
			p.Reason = r.Reason
			a.out = append(a.out, p)
			continue
		}
		for _, choice := range r.Choices {
			p := a.planChoice(r, choice)
			if p.Reason == "" && p.Mapping.MappingID != "" {
				a.contend = append(a.contend, len(a.out))
			}
			a.out = append(a.out, p)
		}
	}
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
		if len(choice.Options) == 1 && a.old[choice.Options[0].Mapping.MappingID] {
			c = choice.Options[0]
		}
	}

	if id := c.Mapping.MappingID; id != "" {
		a.counts[id]++
		// Project an owned ID only once. Extra copies get a decision, not
		// the original's evidence or a second claim on its eligibility.
		// For new IDs arbitration still rejects every copy.
		if a.old[id] && a.counts[id] > 1 {
			p.Reason = "Duplicate"
			return p
		}
		p.Candidate = c
		p.Selected = why == ""
		switch {
		case p.Selected && a.old[id]:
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
	if why == "" && !a.old[c.Mapping.MappingID] {
		var retained Candidate
		for _, o := range choice.Options {
			id := o.Mapping.MappingID
			if !a.old[id] {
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
		block := a.in.Facts.CheckBlock(o.Mapping)
		if block == "UnsupportedProfile" {
			decisions[id] = "Deny"
			unsupported++
			continue
		}
		decisions[id] = a.in.Facts.Decisions[id]
		if block != "" && (a.in.Facts.InvalidatedRead || a.in.Facts.Interfaces != nil) {
			decisions[id] = "Unknown"
		}
		if decisions[id] != "Deny" && a.in.uncertainConflict(o) {
			decisions[id] = "Unknown"
		}
		for _, h := range a.held {
			if h.Mapping.MappingID == id && !a.old[id] {
				decisions[id] = "Unknown"
				continue
			}
			if h.Owner.MappingUID != o.Owner.MappingUID && collision(h.Mapping, o.Mapping) {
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
		if collision(h.Mapping, c.Mapping) || h.Mapping.ExternalPort == c.Mapping.ExternalPort && h.Mapping.TargetPort == c.Mapping.TargetPort {
			p.Depends = append(p.Depends, h.Mapping.MappingID)
		}
	}
	if len(p.Depends) > priorDeps {
		return "CleanupPending"
	}
	for _, h := range a.held {
		if h.Mapping.MappingID == c.Mapping.MappingID || collision(h.Mapping, c.Mapping) {
			p.Depends = append(p.Depends, h.Mapping.MappingID)
		}
	}
	if len(p.Depends) > priorDeps {
		return "Conflict"
	}
	return ""
}

func (a *planner) arbitrate() {
	// Compare against the full set. No winner is assigned by iteration order.
	for _, i := range a.contend {
		p := &a.out[i]
		if a.counts[p.Mapping.MappingID] > 1 {
			p.Reason = "Duplicate"
			continue
		}
		for _, v := range a.unknown {
			if collision(p.Mapping, v.Mapping) {
				p.Reason = "Unknown"
				break
			}
		}
		for _, j := range a.contend {
			q := a.out[j]
			if i == j || a.counts[q.Mapping.MappingID] > 1 || !collision(p.Mapping, q.Mapping) {
				continue
			}
			p.Reason = "Conflict"
			if shareSupported(p.Candidate, q.Candidate, a.in.Facts.Capabilities) {
				p.Reason = "UnsupportedFeature"
				continue
			}
			break
		}
		if p.Reason == "" {
			p.Action = Add
			p.Reason = "PendingProtection"
		}
	}
}
