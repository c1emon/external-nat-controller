package mapping

import (
	"net/netip"
	"slices"
	"time"

	"external-nat.clemon.icu/controller/internal/gateway"
)

// Unknown is the safe zero value. These are device facts, not Kubernetes
// conditions. Persisting evidence and checking eligibility are separate steps.
type Fact uint8

const (
	Unknown Fact = iota
	Yes
	No
)

type Intent struct {
	Mapping      gateway.Mapping
	BaseRevision string
	// Empty only when recovering original Create/Restore acceptance.
	MappingVersion string
}
type EndpointKey struct {
	MappingID, MappingVersion string
	Address                   netip.Addr
	EndpointVersion           string
}
type Entry struct {
	Commit, Runtime      Fact
	AppliedAt, CheckedAt time.Time
	// Retain the last negative observation until a fresh same-version match.
	InvalidatedAt time.Time
}
type Evidence struct {
	Accepted              Fact
	MappingVersion, Phase string
	// Declaration belongs to this observation only, after correlation.
	Declaration      *gateway.Declaration
	Uncertain        bool
	EndpointMismatch bool
	// CompleteSet permits retiring absent dynamic attempts. A diagnostic
	// limited to one present endpoint need not invalidate its neighbours.
	CompleteSet bool
	Entries     map[EndpointKey]Entry
	// Through this version the last complete Dynamic inventory is
	// exhaustive. A key absent from it cannot be a surviving attempt.
	CompleteThrough string
	CompactedExits  map[EndpointKey]bool
	// History survives incomplete reads without presenting stale entries.
	history map[EndpointKey]Entry
}

func (e Evidence) retired(k EndpointKey) bool {
	_, retained := e.history[k]
	return e.CompactedExits[k] || !retained && gateway.Compare(k.EndpointVersion, e.CompleteThrough) <= 0
}

func affected(o gateway.Observation, id string) bool {
	if !o.Coverage.Risks || !o.Protection.Complete {
		return true
	}
	for _, r := range o.Risks {
		if r.Scope == "Gateway" || slices.Contains(r.MappingIDs, id) {
			return true
		}
	}
	return false
}

// A known partial runtime read does not revoke a prior commit. An
// unrecognized coverage limitation cannot safely be scoped that narrowly.
func unknownCoverage(c gateway.Coverage) bool {
	for _, reason := range c.Reasons {
		if reason != "EvidenceIncomplete" || c.Runtime {
			return true
		}
	}
	return false
}

func unknownDeclaration(d gateway.Declaration) bool {
	if d.Mapping.AddressType == "Dynamic" && d.Mapping.Family == "IPv4" {
		if len(d.Waiting) > 1 {
			return true
		}
		for _, ep := range d.Endpoints {
			if !sameAddress(ep.Address, d.Endpoints[0].Address) || len(d.Waiting) != 0 {
				// Multiple eligible IPv4 addresses require withdrawal.
				return true
			}
		}
	}
	for _, reason := range d.Reasons {
		switch reason {
		case "AddressAmbiguous":
			if d.Mapping.AddressType != "Dynamic" || d.Mapping.Family != "IPv4" || len(d.Endpoints)+len(d.Waiting) != 0 {
				return true
			}
		case "LinkDown":
			if d.Mapping.AddressType != "Dynamic" || d.Phase != "Paused" || len(d.Endpoints) != 0 {
				return true
			}
		case "AdminConflict":
			if d.Mapping.AddressType == "Dynamic" && slices.ContainsFunc(d.Waiting, func(w gateway.Waiting) bool {
				return w.Reason == reason
			}) {
				continue
			}
			if len(d.Endpoints) > 0 || len(d.Waiting) != 1 || d.Waiting[0].Reason != reason {
				return true
			}
		case "WaitingForAddress", "Stabilizing":
			// IPv4 has a single eligible address. An old attempt cannot
			// prove it is available while the declaration is still waiting.
			if d.Mapping.AddressType == "Dynamic" && d.Mapping.Family == "IPv4" && len(d.Endpoints) != 0 {
				return true
			}
		case "CapacityExceeded", "EntryConflict":
			continue
		default:
			return true
		}
	}
	return false
}
func trusted(o gateway.Observation) bool {
	return o.APIVersion == "v1" && o.Revision != nil && gateway.ValidVersion(*o.Revision) && o.Valid()
}

func (in Intent) matches(d gateway.Declaration) bool {
	return in.Mapping.MappingID == d.Mapping.MappingID && in.BaseRevision == d.BaseRevision &&
		(in.MappingVersion == "" || in.MappingVersion == d.MappingVersion) &&
		canonical(in.Mapping) == canonical(d.Mapping)
}

// CandidateVersion scopes contrary facts from a pending write. Even a
// matching declaration cannot prove acceptance on an incomplete list.
func CandidateVersion(in Intent, o gateway.Observation) string {
	if trusted(o) {
		for _, d := range o.Mappings {
			if in.matches(d) {
				return d.MappingVersion
			}
		}
	}
	return ""
}

// Inspect correlates a single recorded logical version with a fresh view
// from the same verified gateway. Pass the previous result for this intent,
// including after an incomplete read. A lost receipt never implies rejection.
func Inspect(in Intent, o gateway.Observation, previous *Evidence) Evidence {
	out := Evidence{Uncertain: true}
	if previous != nil {
		out.history = previous.history
		out.CompleteThrough = previous.CompleteThrough
		out.CompactedExits = previous.CompactedExits
	}
	if !in.Mapping.Valid() || !gateway.ValidVersion(in.BaseRevision) || !trusted(o) || gateway.Compare(*o.Revision, in.BaseRevision) < 0 || !o.Coverage.Declarations {
		return out
	}
	if v := in.MappingVersion; v != "" && (!gateway.ValidVersion(v) || gateway.Compare(v, in.BaseRevision) <= 0 || gateway.Compare(v, *o.Revision) > 0) {
		return out
	}
	id := in.Mapping.MappingID
	for i, d := range o.Mappings {
		if d.Mapping.MappingID != id {
			continue
		}
		if !in.matches(d) {
			return out
		}
		out.Accepted = Yes
		out.Declaration = &o.Mappings[i]
		out.MappingVersion = d.MappingVersion
		out.Phase = d.Phase
		limited := unknownCoverage(o.Coverage) || unknownDeclaration(d)
		blocked := affected(o, id) || len(d.Deviations) > 0 || limited
		out.Uncertain = blocked
		out.CompleteSet = !blocked && CompleteCoverage(o.Coverage)
		out.Entries = map[EndpointKey]Entry{}
		for _, ep := range d.Endpoints {
			addr := netip.MustParseAddr(ep.Address)
			if endpointMismatch(in.Mapping, ep) {
				// The logical declaration is still ours to remove. Never adopt
				// an unexpected endpoint or advance any success timestamp.
				out.Uncertain, out.EndpointMismatch = true, true
				out.CompleteSet = false
				out.Entries = nil
				return out
			}
			key := EndpointKey{id, d.MappingVersion, addr, ep.EndpointVersion}
			if out.retired(key) {
				out.Uncertain = true
				continue
			}
			if in.Mapping.AddressType == "Dynamic" && (ep.Category == "ULA" || in.Mapping.Family == "IPv6" && ep.Category != "GlobalUnicast") {
				// Keep the attempt and its negative facts, but the category
				// contradicts Dynamic eligibility for this endpoint.
				ep.Reasons = []string{"EvidenceIncomplete"}
				if ep.Commit.Result == "Succeeded" {
					ep.Commit = gateway.Commit{Result: "Unknown"}
				}
			}
			entry, uncertain := inspectEntry(ep, out.history[key], d.Phase, o.Coverage.Runtime, limited, blocked)
			out.Uncertain = out.Uncertain || uncertain
			out.Entries[key] = entry
		}
		out.history = out.Entries
		return out
	}
	if !unknownCoverage(o.Coverage) && !affected(o, id) && gateway.Compare(*o.Revision, in.BaseRevision) > 0 {
		out.Accepted = No
		out.Uncertain = false
		out.CompleteSet = CompleteCoverage(o.Coverage)
		out.history = nil
	}
	return out
}

func endpointMismatch(m gateway.Mapping, ep gateway.Endpoint) bool {
	return m.AddressType != "Dynamic" && !sameAddress(ep.Address, m.ExternalAddress) ||
		m.AddressType == "Direct" && ep.Category != "GlobalUnicast"
}

func inspectEntry(ep gateway.Endpoint, prior Entry, phase string, complete, limited, blocked bool) (Entry, bool) {
	e := prior
	e.Commit, e.Runtime = Unknown, Unknown
	uncertain := len(ep.Reasons) != 0
	if ep.Commit.Result == "Succeeded" {
		if e.AppliedAt.IsZero() {
			e.AppliedAt = *ep.Commit.AppliedAt
		}
		if !e.AppliedAt.Equal(*ep.Commit.AppliedAt) {
			uncertain = true
		}
	}
	switch ep.Runtime.Result {
	case "Missing", "Mismatch":
		e.Runtime = No
		if ep.Runtime.CheckedAt.After(e.InvalidatedAt) {
			e.InvalidatedAt = *ep.Runtime.CheckedAt
		}
	case "Match":
		at := ep.Runtime.CheckedAt
		if at.Before(e.AppliedAt) || at.Before(e.CheckedAt) || (!e.InvalidatedAt.IsZero() && !at.After(e.InvalidatedAt)) {
			uncertain = true
		}
		if complete && !limited && !uncertain {
			e.Runtime = Yes
			if !blocked && phase == "Active" && ep.Commit.Result == "Succeeded" {
				e.InvalidatedAt = time.Time{}
				e.CheckedAt = *at
			}
		}
	}
	switch {
	case phase == "Stopped" || ep.Commit.Result == "Failed" || e.Runtime == No || !e.InvalidatedAt.IsZero():
		e.Commit = No
	case ep.Commit.Result == "Succeeded" && !blocked && !uncertain:
		e.Commit = Yes
	}
	return e, uncertain
}

// Withdrawn requires a version fence beyond the last possible write plus
// a complete observation. Callers must separately exclude outstanding writers.
func Withdrawn(original gateway.Mapping, lastWriteBase string, o gateway.Observation, writersExcluded bool) bool {
	if !writersExcluded || !original.Valid() || !gateway.ValidVersion(lastWriteBase) || !trusted(o) || gateway.Compare(*o.Revision, lastWriteBase) <= 0 || !o.Coverage.Declarations || !o.Coverage.Runtime || unknownCoverage(o.Coverage) || affected(o, original.MappingID) {
		return false
	}
	for _, d := range o.Mappings {
		if d.Mapping.MappingID == original.MappingID {
			return false
		}
	}
	return true
}

// History is persisted separately from transient observation coverage.
type History struct {
	EndpointKey
	Entry
}

func (e Evidence) History() []History {
	var h []History
	for k, v := range e.history {
		h = append(h, History{k, v})
	}
	slices.SortFunc(h, func(a, b History) int {
		if n := a.Address.Compare(b.Address); n != 0 {
			return n
		}
		return gateway.Compare(a.EndpointVersion, b.EndpointVersion)
	})
	return h
}
func RestoreHistory(in Intent, h []History) (Evidence, bool) {
	e := Evidence{Uncertain: true, history: map[EndpointKey]Entry{}}
	for _, v := range h {
		if v.MappingID != in.Mapping.MappingID || v.MappingVersion != in.MappingVersion || !gateway.ValidVersion(v.EndpointVersion) || v.Commit > No || v.Runtime > No {
			return Evidence{}, false
		}
		if in.Mapping.AddressType == "Dynamic" {
			a := v.Address
			if !a.IsValid() || a.Zone() != "" || a.Is4In6() || a.Is4() != (in.Mapping.Family == "IPv4") ||
				!gateway.ValidVersion(v.MappingVersion) || gateway.Compare(v.EndpointVersion, v.MappingVersion) < 0 {
				return Evidence{}, false
			}
		} else if v.Address.String() != in.Mapping.ExternalAddress {
			return Evidence{}, false
		}
		e.history[v.EndpointKey] = v.Entry
	}
	return e, len(e.history) == len(h)
}

// Contrary preserves individually correlated negative facts even when
// the surrounding declaration list cannot establish presence or absence.
func Contrary(i Intent, o gateway.Observation, prev Evidence) Evidence {
	if i.MappingVersion == "" || !trusted(o) {
		return prev
	}
	for _, d := range o.Mappings {
		if !i.matches(d) {
			continue
		}
		for _, ep := range d.Endpoints {
			if endpointMismatch(i.Mapping, ep) {
				prev.Uncertain, prev.EndpointMismatch = true, true
				continue
			}
			k := EndpointKey{i.Mapping.MappingID, d.MappingVersion, netip.MustParseAddr(ep.Address), ep.EndpointVersion}
			// Even a partial read must not reinsert a retired key. Doing
			// so would make the next replay look like a surviving address.
			if prev.retired(k) {
				continue
			}
			if prev.history == nil {
				prev.history = map[EndpointKey]Entry{}
			}
			x := prev.history[k]
			missing := ep.Runtime.Result == "Missing" || ep.Runtime.Result == "Mismatch"
			if !missing && ep.Commit.Result != "Failed" {
				// An individually correlated attempt fences older cleanup
				// reads, even when the surrounding list is incomplete.
				// Never infer a commit or a match from this partial evidence.
				if i.Mapping.AddressType == "Dynamic" {
					prev.history[k] = x
				}
				continue
			}
			x.Commit = No
			x.Runtime = Unknown
			if missing {
				x.Runtime = No
			}
			if missing && ep.Runtime.CheckedAt.After(x.InvalidatedAt) {
				x.InvalidatedAt = *ep.Runtime.CheckedAt
			}
			prev.history[k] = x
		}
	}
	return prev
}
