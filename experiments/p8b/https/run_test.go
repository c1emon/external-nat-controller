package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"

	"external-nat.clemon.icu/controller/internal/gateway"
)

type fake struct {
	t      *testing.T
	n      int
	rev    int
	writes int
	rows   map[string]gateway.Declaration
	fault  string
}

func (f *fake) header() gateway.Header {
	v := strconv.Itoa(f.rev)
	return gateway.Header{Revision: &v}
}

func (f *fake) Capabilities(context.Context) (gateway.Capabilities, error) {
	return gateway.Capabilities{Compatibility: "Full", Permissions: []string{"Read", "Write"}, Profiles: []gateway.Profile{{Family: "IPv4", Mode: "DNAT", Protocol: "TCP", AddressType: "Static"}}, Limits: gateway.Limits{MaxBatch: 8, MaxMappings: uint64(f.n), MaxEndpoints: uint64(f.n)}}, nil
}

func (f *fake) Observe(context.Context) (gateway.Observation, error) {
	off := false
	o := gateway.Observation{Header: f.header(), Coverage: gateway.Coverage{Declarations: true, Runtime: true, Risks: true}, Protection: gateway.Protection{Complete: true, EmergencyDisabled: &off, Retiring: &off}}
	for _, d := range f.rows {
		if f.fault == "runtime" {
			d.Endpoints[0].Runtime.Result = "Missing"
		}
		if f.fault == "metadata" {
			d.Mapping.Metadata = nil
		}
		if d.Mapping.MappingID == "m-5" {
			switch f.fault {
			case "stale":
				d.BaseRevision = "0"
			case "future":
				d.MappingVersion = "999"
			case "endpoint":
				d.Endpoints[0].EndpointVersion = "1"
			}
		}
		o.Mappings = append(o.Mappings, d)
	}
	return o, nil
}

func (f *fake) Check(_ context.Context, in gateway.CheckRequest) (gateway.Checks, error) {
	if !in.Valid() || in.ExpectedRevision != strconv.Itoa(f.rev) {
		f.t.Fatal("check")
	}
	c := gateway.Checks{Header: f.header()}
	for _, m := range in.Candidates {
		c.Results = append(c.Results, gateway.Decision{MappingID: m.MappingID, Decision: "Allow"})
	}
	return c, nil
}

func (f *fake) Apply(_ context.Context, in gateway.ApplyRequest) (gateway.Receipt, error) {
	if !in.Valid() || in.ExpectedRevision != strconv.Itoa(f.rev) || len(in.Upsert)+len(in.Delete) > 8 {
		f.t.Fatal("apply")
	}
	f.writes++
	f.rev++
	resp := gateway.Receipt{Header: f.header()}
	for _, u := range in.Upsert {
		id := u.Mapping.MappingID
		d, exists := f.rows[id]
		outcome := "Updated"
		if u.Intent == "Create" {
			if exists {
				f.t.Fatal("replay")
			}
			outcome = "Accepted"
			d = gateway.Declaration{MappingVersion: strconv.Itoa(f.rev), Phase: "Active", Endpoints: []gateway.Endpoint{{Address: "10.40.0.2", Commit: gateway.Commit{Result: "Succeeded"}, Runtime: gateway.Runtime{Result: "Match"}}}}
			d.BaseRevision = in.ExpectedRevision
			d.Endpoints[0].EndpointVersion = d.MappingVersion
		}
		d.Mapping = u.Mapping
		f.rows[id] = d
		resp.Results = append(resp.Results, gateway.Result{Operation: u.Intent, MappingID: id, Outcome: outcome, MappingVersion: &d.MappingVersion})
	}
	for _, id := range in.Delete {
		d := f.rows[id]
		delete(f.rows, id)
		resp.Results = append(resp.Results, gateway.Result{Operation: "Delete", MappingID: id, Outcome: "Deleted", MappingVersion: &d.MappingVersion})
	}
	switch f.fault {
	case "timeout":
		return gateway.Receipt{}, errors.New("private")
	case "partial":
		resp.Results[3].Outcome = "Unknown"
	case "missing":
		// Only seven declarations survive despite a successful Create reply.
		delete(f.rows, "m-5")
	}
	return resp, nil
}

func TestScenarios(t *testing.T) {
	for _, s := range []scenario{{0, 1, 2, false}, {50, 8, 1, false}, {100, 1, 1, false}, {500, 8, 1, false}} {
		f := &fake{t: t, n: s.Inventory + s.Batch, rev: 1, rows: map[string]gateway.Declaration{}}
		var out bytes.Buffer
		r := run{scenario: s, ctx: t.Context(), client: f, out: &out, echo: func(_ context.Context, port uint16, id string) bool {
			return len(id) == 15 && port == uint16(20000+s.Inventory)
		}}
		path := t.TempDir() + "/pending"
		if !r.guarded(path) || len(f.rows) != 0 || f.writes != 3*s.Rounds+2*((s.Inventory+7)/8) {
			t.Fatalf("scenario %+v", s)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("marker")
		}
		flows := 0
		for _, line := range bytes.Split(bytes.TrimSpace(out.Bytes()), []byte("\n")) {
			var v sample
			if json.Unmarshal(line, &v) != nil || !v.OK || v.scenario != s || v.Elapsed < 0 {
				t.Fatal("sample")
			}
			if v.Probe != "" {
				flows++
				if v.Target != uint16(30000+s.Inventory) || v.Probe != fmt.Sprintf("p8b%03d%d%c%07d", s.Inventory, s.Batch, v.Action[5], v.Round) {
					t.Fatal("probe")
				}
			}
		}
		if flows != 2*s.Rounds {
			t.Fatal("flows")
		}
	}
}

func TestStopAndBlockReplay(t *testing.T) {
	for fault, writes := range map[string]int{"timeout": 1, "partial": 1, "runtime": 1, "metadata": 2, "echo": 1} {
		f := &fake{t: t, n: 8, rev: 1, rows: map[string]gateway.Declaration{}, fault: fault}
		var out bytes.Buffer
		r := run{scenario: scenario{0, 8, 1, false}, ctx: t.Context(), client: f, out: &out, echo: func(context.Context, uint16, string) bool { return fault != "echo" }}
		path := t.TempDir() + "/pending"
		if r.guarded(path) || r.guarded(path) || f.writes != writes || strings.Contains(out.String(), "private") || !strings.Contains(out.String(), `"ok":false`) {
			t.Fatal(fault)
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatal(fault)
		}
	}
}

func TestBusyReport(t *testing.T) {
	var b bytes.Buffer
	r := run{out: &b, pending: true}
	if r.report("create", 0, fmt.Errorf("private: %w", &gateway.HTTPError{Status: 503}), false) {
		t.Fatal("busy accepted")
	}
	var s sample
	if json.Unmarshal(b.Bytes(), &s) != nil || s.Status != 503 || s.Error != "http" || !s.Pending || strings.Contains(b.String(), "private") {
		t.Fatal("unsafe or incomplete busy report")
	}
}

func TestLostReply(t *testing.T) {
	for _, s := range []scenario{{50, 8, 1, true}, {0, 1, 1, true}, {0, 8, 2, true}} {
		if s.valid() {
			t.Fatal("unsupported fault scenario")
		}
	}
	for _, fault := range []string{"", "missing", "stale", "future", "endpoint", "runtime", "timeout", "partial"} {
		t.Run("fault="+fault, func(t *testing.T) {
			f := &fake{t: t, n: 8, rev: 1, rows: map[string]gateway.Declaration{}, fault: fault}
			var out bytes.Buffer
			r := run{scenario: scenario{0, 8, 1, true}, ctx: t.Context(), client: f, out: &out, echo: func(context.Context, uint16, string) bool { return true }}
			path := t.TempDir() + "/pending"
			ok := r.guarded(path)
			var injected, recovered bool
			for _, line := range bytes.Split(bytes.TrimSpace(out.Bytes()), []byte("\n")) {
				var s sample
				if json.Unmarshal(line, &s) != nil || !s.LostReply {
					t.Fatal("unmarked simulation")
				}
				switch s.Action {
				case "simulate_lost_create_reply":
					injected = s.OK && s.Pending
				case "recover_observe":
					recovered = injected && s.OK && !s.Pending
				}
			}
			if fault == "" {
				if !ok || !recovered || f.writes != 3 || len(f.rows) != 0 || r.pending {
					t.Fatal("expected exactly Create, Update, Delete")
				}
				return
			}
			if ok || !r.pending || len(r.versions) != 0 || r.revision != "1" || recovered || r.guarded(path) || f.writes != 1 {
				t.Fatal("did not preserve unresolved Create")
			}
			if fault == "missing" && len(f.rows) != 7 {
				t.Fatal("expected partial device state")
			}
			if injected != (fault != "timeout" && fault != "partial") {
				t.Fatal("only successful replies should be discarded")
			}
		})
	}
}
