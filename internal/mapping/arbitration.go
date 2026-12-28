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
	p.decisionFamily = choice.Family
	p.decisionProtocol = choice.Protocol
	c, why := a.selectCandidate(r, choice, &p)
	// Preserve one locally authorized existing identity for publication
	// only. Keep the failure so it cannot qualify or contend.
	if (why == "Unknown" || why == "Denied" || why == "UnsupportedProfile") && len(choice.Options) == 1 && a.old[choice.Options[0].Mapping.MappingID] {
		c = choice.Options[0]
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
	// Refine only the diagnostic, after unknown alternatives have retained
	// their conflict scope and the prior identity has been projected. All
	// options of a static choice share the same interface and entry address.
	if why == "Unknown" && len(choice.Options) > 0 {
		if block := a.in.Facts.CheckBlock(choice.Options[0].Mapping); block != "" {
			why = block
		}
	}
	p.Reason = why
	return p
}

func (a *planner) selectCandidate(r Request, choice Choice, p *Plan) (Candidate, string) {
	// A choice varies only the target VIP. Missing support is local to
	// this profile and never revokes an existing declaration.
	f := a.in.Facts
	if len(choice.Options) > 0 && f.Revision != "" && f.Capabilities.Compatibility == "Full" && !f.Capabilities.Supports(choice.Options[0].Mapping) {
		return Candidate{}, "UnsupportedProfile"
	}
	decisions := a.decisions(choice, p)
	c, why := choice.Select(decisions)
	if why == "Denied" && len(p.Depends) > 0 {
		why = "Conflict"
	}
	if why == "Unknown" && len(choice.Options) > 0 && a.in.gate(r, choice.Options[0]) == "" {
		for _, o := range choice.Options {
			if decisions[o.Mapping.MappingID] != "Deny" {
				a.unknown = append(a.unknown, o)
			}
		}
	}
	return c, why
}

func (a *planner) decisions(choice Choice, p *Plan) map[string]string {
	decisions := map[string]string{}
	for _, o := range choice.Options {
		id := o.Mapping.MappingID
		decisions[id] = a.in.Facts.Decisions[id]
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

	return decisions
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
