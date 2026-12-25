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
}
type Evidence struct {
	Accepted              Fact
	MappingVersion, Phase string
	Uncertain             bool
	Entries               map[EndpointKey]Entry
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
func trusted(o gateway.Observation) bool {
	return o.APIVersion == "v1" && o.Revision != nil && gateway.ValidVersion(*o.Revision) && o.Valid()
}

// Inspect correlates a single recorded logical version with a fresh view
// from the same verified gateway. A lost receipt never implies rejection.
func Inspect(in Intent, o gateway.Observation, previous map[EndpointKey]Entry) Evidence {
	out := Evidence{Uncertain: true}
	if !in.Mapping.Valid() || !gateway.ValidVersion(in.BaseRevision) || !trusted(o) || gateway.Compare(*o.Revision, in.BaseRevision) < 0 || !o.Coverage.Declarations {
		return out
	}
	if v := in.MappingVersion; v != "" && (!gateway.ValidVersion(v) || gateway.Compare(v, in.BaseRevision) <= 0 || gateway.Compare(v, *o.Revision) > 0) {
		return out
	}
	id := in.Mapping.MappingID
	for _, d := range o.Mappings {
		if d.Mapping.MappingID != id {
			continue
		}
		if canonical(in.Mapping) != canonical(d.Mapping) || in.BaseRevision != d.BaseRevision || in.MappingVersion != "" && d.MappingVersion != in.MappingVersion {
			return out
		}
		out.Accepted = Yes
		out.MappingVersion = d.MappingVersion
		out.Phase = d.Phase
		out.Uncertain = affected(o, id) || len(d.Deviations) > 0
		out.Entries = map[EndpointKey]Entry{}
		for _, ep := range d.Endpoints {
			addr := netip.MustParseAddr(ep.Address)
			if in.Mapping.AddressType != "Dynamic" && addr != netip.MustParseAddr(in.Mapping.ExternalAddress) {
				return Evidence{Uncertain: true}
			}
			key := EndpointKey{id, d.MappingVersion, addr, ep.EndpointVersion}
			entry := Entry{AppliedAt: previous[key].AppliedAt, CheckedAt: previous[key].CheckedAt}
			if ep.Commit.Result == "Succeeded" {
				if entry.AppliedAt.IsZero() {
					entry.AppliedAt = *ep.Commit.AppliedAt
				}
				if entry.AppliedAt.Equal(*ep.Commit.AppliedAt) && !out.Uncertain {
					entry.Commit = Yes
				}
			} else if ep.Commit.Result == "Failed" {
				entry.Commit = No
			}
			if o.Coverage.Runtime || ep.Runtime.Result == "Missing" || ep.Runtime.Result == "Mismatch" {
				switch ep.Runtime.Result {
				case "Match":
					entry.Runtime = Yes
					if entry.Commit == Yes && !ep.Runtime.CheckedAt.Before(entry.AppliedAt) && d.Phase == "Active" && ep.Runtime.CheckedAt.After(entry.CheckedAt) {
						entry.CheckedAt = *ep.Runtime.CheckedAt
					}
				case "Missing", "Mismatch":
					entry.Runtime = No
					entry.Commit = No
				}
			}
			if d.Phase == "Stopped" {
				entry.Commit = No
			}
			out.Entries[key] = entry
		}
		return out
	}
	if !affected(o, id) && gateway.Compare(*o.Revision, in.BaseRevision) > 0 {
		out.Accepted = No
		out.Uncertain = false
	}
	return out
}

// Withdrawn requires a version fence beyond the last possible write plus
// a complete observation. Callers must separately exclude outstanding writers.
func Withdrawn(original gateway.Mapping, lastWriteBase string, o gateway.Observation, writersExcluded bool) bool {
	if !writersExcluded || !original.Valid() || !gateway.ValidVersion(lastWriteBase) || !trusted(o) || gateway.Compare(*o.Revision, lastWriteBase) <= 0 || !o.Coverage.Declarations || !o.Coverage.Runtime || affected(o, original.MappingID) {
		return false
	}
	for _, d := range o.Mappings {
		if d.Mapping.MappingID == original.MappingID {
			return false
		}
	}
	return true
}
