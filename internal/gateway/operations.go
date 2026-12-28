package gateway

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
)

func (c *Client) Capabilities(ctx context.Context) (out Capabilities, err error) {
	err = c.call(ctx, "capabilities", nil, 0, false, func(data []byte) error {
		var v Capabilities
		if Decode(data, &v, false) != nil || !v.Header.valid() || !v.valid() {
			return ErrProtocol
		}
		c.compatibility = v.Compatibility
		c.readOK = slices.Contains(v.Permissions, "Read")
		c.writeOK = slices.Contains(v.Permissions, "Write")
		c.limits = v.Limits
		out = v
		return nil
	})
	return
}
func (c *Client) Status(ctx context.Context) (out Status, err error) {
	err = c.call(ctx, "status", nil, 0, false, func(data []byte) error {
		var v Status
		if Decode(data, &v, false) != nil || !v.Header.valid() || !v.Protection.valid() || !v.Limits.valid() || !one(v.Health, "Ready", "Degraded", "Unknown") {
			return ErrProtocol
		}
		out = v
		return nil
	})
	return
}
func (c *Client) Interfaces(ctx context.Context, in InterfaceRequest) (out Interfaces, err error) {
	if in.Queries != nil && len(in.Queries) == 0 || !unique(in.Queries) {
		return out, ErrProtocol
	}
	for _, q := range in.Queries {
		if !q.valid() {
			return out, ErrProtocol
		}
	}
	err = c.call(ctx, "interfaces", in, len(in.Queries), false, func(data []byte) error {
		var v Interfaces
		if Decode(data, &v, false) != nil || !v.Header.valid() || !v.valid(in.Queries) {
			return ErrProtocol
		}
		out = v
		return nil
	})
	return
}

func (c *Client) Observe(ctx context.Context) (out Observation, err error) {
	err = c.call(ctx, "observe", nil, 0, false, func(data []byte) error {
		var v Observation
		if Decode(data, &v, false) != nil || !v.Header.valid() || !v.Valid() {
			return ErrProtocol
		}
		out = v
		return nil
	})
	return
}
func (c *Client) Resume(ctx context.Context, in ResumeRequest) (out ResumeResult, err error) {
	if !ValidVersion(in.ExpectedRevision) || !textOK(in.EventID) {
		return out, ErrProtocol
	}
	err = c.call(ctx, "resume", in, 1, false, func(data []byte) error {
		var v ResumeResult
		if Decode(data, &v, false) != nil || !v.Header.valid() || v.Revision == nil || Compare(*v.Revision, in.ExpectedRevision) < 0 || v.EventID != in.EventID || !v.Protection.valid() || !one(v.Outcome, "Resolved", "Rejected", "Unknown") {
			return ErrProtocol
		}
		if v.Outcome == "Resolved" {
			if !v.Protection.Complete || *v.Revision == in.ExpectedRevision {
				return ErrProtocol
			}
			for _, i := range v.Protection.Incidents {
				if i.EventID == in.EventID {
					return ErrProtocol
				}
			}
		}
		out = v
		return nil
	})
	return
}

type batch struct {
	Header
	Results []jsontext.Value `json:"results"`
}
type applied struct {
	batch
	Risks []Risk `json:"risks"`
}

// associate first establishes the affected IDs. Never retain a positive
// result if another row for that ID is malformed or duplicated.
func associate(rows []jsontext.Value, index map[string]int, accept func(int, jsontext.Value) bool) error {
	found := map[string][]jsontext.Value{}
	var issue error
	for _, raw := range rows {
		var id struct {
			ID string `json:"mappingId"`
		}
		if json.Unmarshal(raw, &id) != nil || !idPattern.MatchString(id.ID) {
			return ErrProtocol
		}
		if _, ok := index[id.ID]; !ok {
			issue = ErrProtocol
			continue
		}
		found[id.ID] = append(found[id.ID], raw)
	}
	for id, i := range index {
		group := found[id]
		if len(group) != 1 || !accept(i, group[0]) {
			issue = ErrProtocol
		}
	}
	return issue
}
func (in CheckRequest) Valid() bool {
	if !ValidVersion(in.ExpectedRevision) || len(in.Candidates) == 0 {
		return false
	}
	seen := map[string]bool{}
	for _, m := range in.Candidates {
		if !m.Valid() || seen[m.MappingID] {
			return false
		}
		seen[m.MappingID] = true
	}
	return true
}
func (c *Client) Check(ctx context.Context, in CheckRequest) (out Checks, err error) {
	if !in.Valid() {
		return out, ErrProtocol
	}
	index := map[string]int{}
	for i, m := range in.Candidates {
		index[m.MappingID] = i
		out.Results = append(out.Results, Decision{MappingID: m.MappingID, Decision: "Unknown"})
	}
	err = c.call(ctx, "check", in, len(index), false, func(data []byte) error {
		var b batch
		if Decode(data, &b, false) != nil || !b.Header.valid() || b.Revision == nil {
			return ErrProtocol
		}
		// Retain a validated revision for diagnosis, never results from another revision.
		out.Header = b.Header
		if *b.Revision != in.ExpectedRevision {
			return ErrProtocol
		}
		return associate(b.Results, index, func(i int, raw jsontext.Value) bool {
			var d Decision
			if Decode(raw, &d, false) != nil || !one(d.Decision, "Allow", "Deny", "Unknown") || (d.Decision == "Allow") != (d.Reason == nil) || d.Reason != nil && !textOK(*d.Reason) {
				return false
			}
			out.Results[i] = d
			return true
		})
	})
	return
}

func (in ApplyRequest) Valid() bool {
	if !ValidVersion(in.ExpectedRevision) || len(in.Upsert)+len(in.Delete) == 0 || in.Upsert == nil || in.Delete == nil {
		return false
	}
	all := slices.Clone(in.Delete)
	for _, u := range in.Upsert {
		if !one(u.Intent, "Create", "Restore", "Update") || !u.Mapping.Valid() {
			return false
		}
		all = append(all, u.Mapping.MappingID)
	}
	return ids(all)
}
func (r Result) valid(base, current string) bool {
	if !subset(r.Effects, "MappingSaved", "MetadataSaved", "OpeningStarted", "CommitSaved", "RecoveryBlocked", "WithdrawalVerified", "DeclarationRemoved", "RevisionAdvanced") {
		return false
	}
	if r.MappingVersion != nil && (!ValidVersion(*r.MappingVersion) || Compare(*r.MappingVersion, current) > 0) {
		return false
	}
	if r.Reason != nil && !textOK(*r.Reason) {
		return false
	}
	if r.Outcome != "Accepted" && r.MappingVersion != nil && Compare(*r.MappingVersion, base) > 0 {
		return false
	}
	// A batch revision can advance for another ID. Effects describe only
	// the operation on this ID, including when its outcome is uncertain.
	for _, effect := range r.Effects {
		if r.Outcome == "Unchanged" {
			return false
		}
		switch effect {
		case "RevisionAdvanced":
			if current == base {
				return false
			}
		case "OpeningStarted", "CommitSaved", "MappingSaved":
			if !one(r.Operation, "Create", "Restore") || r.Outcome == "Rejected" {
				return false
			}
		case "MetadataSaved":
			if r.Operation == "Delete" || r.Outcome == "Rejected" {
				return false
			}
		case "RecoveryBlocked", "WithdrawalVerified":
			if r.Operation == "Update" {
				return false
			}
		case "DeclarationRemoved":
			if r.Operation != "Delete" || r.MappingVersion == nil || r.Outcome == "Rejected" {
				return false
			}
		}
	}
	switch r.Outcome {
	case "Accepted":
		return one(r.Operation, "Create", "Restore") && r.MappingVersion != nil && Compare(*r.MappingVersion, base) > 0
	case "Updated":
		return r.Operation == "Update" && r.MappingVersion != nil && Compare(current, base) > 0
	case "Deleted":
		if r.MappingVersion == nil && (len(r.Effects) != 2 || !subset(r.Effects, "RevisionAdvanced", "WithdrawalVerified")) {
			return false
		}
		return r.Operation == "Delete" && Compare(current, base) > 0 && r.Reason == nil
	case "Unchanged":
		return r.Operation != "Delete" && r.MappingVersion != nil
	case "Unknown", "Rejected", "Failed":
		return r.Reason != nil
	}
	return false
}

func (c *Client) Apply(ctx context.Context, in ApplyRequest) (out Receipt, err error) {
	if !in.Valid() {
		return out, ErrProtocol
	}
	index := map[string]int{}
	add := func(id, op string) {
		index[id] = len(out.Results)
		out.Results = append(out.Results, Result{MappingID: id, Operation: op, Outcome: "Unknown"})
	}
	for _, u := range in.Upsert {
		add(u.Mapping.MappingID, u.Intent)
	}
	for _, id := range in.Delete {
		add(id, "Delete")
	}
	err = c.call(ctx, "apply", in, len(index), len(in.Upsert) == 0, func(data []byte) error {
		var b applied
		if Decode(data, &b, false) != nil || !b.Header.valid() || b.Revision == nil || Compare(*b.Revision, in.ExpectedRevision) < 0 || !risks(b.Risks) {
			return ErrProtocol
		}
		out.Header = b.Header
		out.Risks = b.Risks
		return associate(b.Results, index, func(i int, raw jsontext.Value) bool {
			var r Result
			if Decode(raw, &r, false) != nil || r.Operation != out.Results[i].Operation || !r.valid(in.ExpectedRevision, *b.Revision) {
				return false
			}
			out.Results[i] = r
			return true
		})
	})
	return
}
