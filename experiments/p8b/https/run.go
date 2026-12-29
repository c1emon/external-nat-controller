package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"reflect"
	"slices"
	"time"

	"external-nat.clemon.icu/controller/internal/gateway"
)

type device interface {
	Capabilities(context.Context) (gateway.Capabilities, error)
	Observe(context.Context) (gateway.Observation, error)
	Check(context.Context, gateway.CheckRequest) (gateway.Checks, error)
	Apply(context.Context, gateway.ApplyRequest) (gateway.Receipt, error)
}

type scenario struct {
	Inventory int  `json:"inventory"`
	Batch     int  `json:"batch"`
	Rounds    int  `json:"rounds"`
	LostReply bool `json:"lost_reply,omitempty"`
}

func (s scenario) valid() bool {
	if s.LostReply {
		return s.Inventory == 0 && s.Batch == 8 && s.Rounds == 1
	}
	return slices.Contains([]int{0, 50, 100, 500}, s.Inventory) && (s.Batch == 1 || s.Batch == 8) && s.Rounds > 0 && s.Rounds <= 9999999
}

type sample struct {
	scenario
	Round   int    `json:"round"`
	Action  string `json:"action"`
	Elapsed int64  `json:"elapsed_us"`
	Started int64  `json:"write_started_us,omitempty"`
	First   uint16 `json:"first_external_port,omitempty"`
	Count   int    `json:"count,omitempty"`
	OK      bool   `json:"ok"`
	Pending bool   `json:"pending"`
	Error   string `json:"error,omitempty"`
	Status  int    `json:"status,omitempty"`
	Probe   string `json:"probe,omitempty"`
	Target  uint16 `json:"target_port,omitempty"`
}

type run struct {
	scenario
	ctx      context.Context
	client   device
	echo     func(context.Context, uint16, string) bool
	out      io.Writer
	round    int
	revision string
	versions map[string]string
	pending  bool
}

func echoWAN(ctx context.Context, port uint16, id string) bool {
	deadline := time.Now().Add(3 * time.Second)
	dialer := net.Dialer{Deadline: deadline}
	conn, err := dialer.DialContext(ctx, "tcp4", fmt.Sprintf("10.40.0.2:%d", port))
	if err != nil {
		return false
	}
	defer conn.Close()
	if conn.SetDeadline(deadline) != nil {
		return false
	}
	msg := id + "\n"
	if n, err := io.WriteString(conn, msg); err != nil || n != 16 {
		return false
	}
	var buf [16]byte
	_, err = io.ReadFull(conn, buf[:])
	return err == nil && string(buf[:]) == msg
}

func (r *run) flow(action, phase string, m gateway.Mapping) bool {
	id := fmt.Sprintf("p8b%03d%d%s%07d", r.Inventory, r.Batch, phase, r.round)
	start := time.Now()
	ok := r.echo(r.ctx, m.ExternalPort, id)
	s := sample{scenario: r.scenario, Round: r.round, Action: action, Elapsed: time.Since(start).Microseconds(), OK: ok, Probe: id, Target: m.TargetPort}
	if !ok {
		s.Error = "echo"
	}
	return json.NewEncoder(r.out).Encode(s) == nil && ok
}

func entries(start, count int, updated bool) []gateway.Mapping {
	group := make([]gateway.Mapping, count)
	for j := range group {
		i := start + j
		group[j] = gateway.Mapping{MappingID: fmt.Sprintf("m-%d", i), Interface: "wan", Family: "IPv4", Mode: "DNAT", Protocol: "TCP", AddressType: "Static", ExternalAddress: "10.40.0.2", ExternalPort: uint16(20000 + i), TargetAddress: "10.92.0.40", TargetPort: uint16(30000 + i)}
		if updated {
			group[j].Metadata = &gateway.Metadata{Description: "updated"}
		}
	}
	return group
}

// Only time the client call. Never print response bodies, remote reasons or errors.
func (r *run) report(action string, elapsed time.Duration, err error, valid bool) bool {
	return r.record(sample{Action: action, Elapsed: elapsed.Microseconds()}, err, valid)
}

func (r *run) record(s sample, err error, valid bool) bool {
	s.scenario, s.Round, s.Pending, s.OK = r.scenario, r.round, r.pending, err == nil && valid
	var httpErr *gateway.HTTPError
	switch {
	case errors.As(err, &httpErr):
		s.Error, s.Status = "http", httpErr.Status
	case errors.Is(err, gateway.ErrTransport):
		s.Error = "transport"
	case errors.Is(err, gateway.ErrBlocked):
		s.Error = "blocked"
	case errors.Is(err, gateway.ErrProtocol):
		s.Error = "protocol"
	case err != nil:
		s.Error = "request"
	case !valid:
		s.Error = "verification"
	}
	return json.NewEncoder(r.out).Encode(s) == nil && s.OK
}

func (r *run) observe(action string, expected []gateway.Mapping) bool {
	start := time.Now()
	o, err := r.client.Observe(r.ctx)
	elapsed := time.Since(start)
	valid := err == nil
	if r.LostReply && action == "observe" {
		action = "recover_observe"
		valid = valid && r.recoverCreate(o, expected)
	} else {
		valid = valid && r.matches(o, expected)
	}
	if valid {
		r.revision = *o.Revision
		r.pending = false
	}
	return r.report(action, elapsed, err, valid)
}

// P8B.5 starts empty. Recover the whole batch from a single fresh observation.
// The static first attempt shares the mapping version (MappingBatch::admit).
func (r *run) recoverCreate(o gateway.Observation, expected []gateway.Mapping) bool {
	if !r.pending || len(r.versions) != 0 || o.Revision == nil || !gateway.ValidVersion(*o.Revision) || gateway.Compare(*o.Revision, r.revision) <= 0 {
		return false
	}
	candidate := *r
	candidate.revision = *o.Revision
	candidate.versions = make(map[string]string, len(expected))
	for _, d := range o.Mappings {
		if d.BaseRevision != r.revision || !gateway.ValidVersion(d.MappingVersion) ||
			gateway.Compare(d.MappingVersion, r.revision) <= 0 || gateway.Compare(d.MappingVersion, *o.Revision) > 0 ||
			len(d.Endpoints) != 1 || d.Endpoints[0].EndpointVersion != d.MappingVersion {
			return false
		}
		candidate.versions[d.Mapping.MappingID] = d.MappingVersion
	}
	if !candidate.matches(o, expected) {
		return false
	}
	r.versions = candidate.versions
	return true
}

func (r *run) matches(o gateway.Observation, expected []gateway.Mapping) bool {
	p, c := o.Protection, o.Coverage
	if o.Revision == nil || (r.revision != "" && r.revision != *o.Revision) || !c.Declarations || !c.Runtime || !c.Risks || len(c.Reasons) > 0 || len(o.Risks) > 0 || !p.Complete || p.EmergencyDisabled == nil || *p.EmergencyDisabled || p.Retiring == nil || *p.Retiring || len(p.Incidents) > 0 || len(o.Mappings) != len(expected) {
		return false
	}
	want := map[string]gateway.Mapping{}
	for _, m := range expected {
		want[m.MappingID] = m
	}
	for _, d := range o.Mappings {
		id := d.Mapping.MappingID
		m, ok := want[id]
		if !ok || !reflect.DeepEqual(m, d.Mapping) || r.versions[id] != d.MappingVersion || d.Phase != "Active" || len(d.Reasons)+len(d.Waiting)+len(d.Deviations) > 0 || len(d.Endpoints) != 1 {
			return false
		}
		e := d.Endpoints[0]
		if e.Address != m.ExternalAddress || e.Commit.Result != "Succeeded" || e.Runtime.Result != "Match" || len(e.Reasons) > 0 {
			return false
		}
		delete(want, id)
	}
	return len(want) == 0
}

func (r *run) check(group []gateway.Mapping) bool {
	req := gateway.CheckRequest{ExpectedRevision: r.revision, Candidates: group}
	start := time.Now()
	resp, err := r.client.Check(r.ctx, req)
	elapsed := time.Since(start)
	valid := resp.Revision != nil && *resp.Revision == r.revision && len(resp.Results) == len(group)
	if valid {
		for i, d := range resp.Results {
			if d.MappingID != group[i].MappingID || d.Decision != "Allow" || d.Reason != nil {
				valid = false
				break
			}
		}
	}
	return r.report("check", elapsed, err, valid)
}

func (r *run) apply(action, intent, outcome string, group []gateway.Mapping) bool {
	req := gateway.ApplyRequest{ExpectedRevision: r.revision, Upsert: []gateway.Upsert{}, Delete: []string{}}
	for _, m := range group {
		if intent == "Delete" {
			req.Delete = append(req.Delete, m.MappingID)
		} else {
			req.Upsert = append(req.Upsert, gateway.Upsert{Intent: intent, Mapping: m})
		}
	}
	r.pending = true
	start := time.Now()
	resp, err := r.client.Apply(r.ctx, req)
	s := sample{Action: action, Started: start.UnixMicro(), Elapsed: time.Since(start).Microseconds(),
		First: group[0].ExternalPort, Count: len(group)}
	valid := err == nil && len(resp.Risks) == 0 && resp.Revision != nil && gateway.Compare(*resp.Revision, r.revision) > 0 && len(resp.Results) == len(group)
	if valid {
		// gateway.Client associates validated rows in request order.
		for i, d := range resp.Results {
			if d.MappingID != group[i].MappingID || d.Operation != intent || d.Outcome != outcome || d.Reason != nil || d.MappingVersion == nil || intent != "Create" && *d.MappingVersion != r.versions[d.MappingID] {
				valid = false
				break
			}
		}
	}
	if valid && r.LostReply && intent == "Create" {
		// In-process fault only, after HTTPS and successful receipt validation.
		// Do not adopt any returned revision or version, or retry the write.
		s.Action = "simulate_lost_create_reply"
		return r.record(s, nil, true)
	}
	if valid {
		r.revision = *resp.Revision
		for _, d := range resp.Results {
			if intent == "Delete" {
				delete(r.versions, d.MappingID)
			} else {
				r.versions[d.MappingID] = *d.MappingVersion
			}
		}
	}
	return r.record(s, err, valid)
}

func (r *run) execute() bool {
	if !r.valid() {
		return false
	}
	seed := entries(0, r.Inventory, false)
	add := entries(r.Inventory, r.Batch, false)
	updated := entries(r.Inventory, r.Batch, true)
	r.versions = map[string]string{}
	start := time.Now()
	cap, err := r.client.Capabilities(r.ctx)
	elapsed := time.Since(start)
	n := uint64(r.Inventory + r.Batch)
	valid := cap.Compatibility == "Full" && len(cap.Profiles) == 1 && cap.Supports(add[0]) && len(cap.Profiles[0].MultipleExternalEntries) == 0 &&
		slices.Contains(cap.Permissions, "Read") && slices.Contains(cap.Permissions, "Write") &&
		cap.Limits.MaxMappings == n && cap.Limits.MaxEndpoints == n && cap.Limits.MaxBatch == 8
	if !r.report("capabilities", elapsed, err, valid) || !r.observe("empty", nil) {
		return false
	}
	for chunk := range slices.Chunk(seed, 8) {
		if !r.apply("seed", "Create", "Accepted", chunk) {
			return false
		}
	}
	if len(seed) > 0 && !r.observe("baseline", seed) {
		return false
	}
	for i := range r.Rounds {
		r.round = i + 1
		if !r.check(add) || !r.apply("create", "Create", "Accepted", add) || !r.observe("observe", slices.Concat(seed, add)) ||
			!r.flow("flow_create", "c", add[0]) || !r.apply("update", "Update", "Updated", updated) || !r.observe("observe_update", slices.Concat(seed, updated)) ||
			!r.flow("flow_update", "u", updated[0]) ||
			!r.apply("delete", "Delete", "Deleted", updated) || !r.observe("observe_delete", seed) {
			return false
		}
	}
	r.round = 0
	for chunk := range slices.Chunk(seed, 8) {
		if !r.apply("drain", "Delete", "Deleted", chunk) {
			return false
		}
	}
	return len(seed) == 0 || r.observe("drained", nil)
}
