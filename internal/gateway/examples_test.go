package gateway_test

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	g "external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/gateway/gatewaytest"
	"external-nat.clemon.icu/controller/internal/mapping"
)

const examples = "../../contracts/gateway/v1/examples"

type step struct {
	Request struct {
		Method string         `json:"method"`
		Path   string         `json:"path"`
		Body   jsontext.Value `json:"body"`
	} `json:"request"`
	Response struct {
		Status int            `json:"status"`
		Body   jsontext.Value `json:"body"`
	} `json:"response"`
	Headers           map[string]string `json:"responseHeaders"`
	Discard           bool              `json:"discardResponse"`
	Event             string            `json:"event"`
	InvalidCandidates []jsontext.Value  `json:"invalidCandidates"`
}

func load(t *testing.T, name string) []step {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(examples, name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var scenario struct {
		Steps []step `json:"steps"`
		Name  string `json:"scenario"`
	}
	if json.Unmarshal(data, &scenario) != nil || scenario.Name != name || len(scenario.Steps) == 0 {
		t.Fatal(name)
	}
	return scenario.Steps
}
func decode[T any](t *testing.T, data []byte, request bool) T {
	t.Helper()
	var dst T
	if err := g.Decode(data, &dst, request); err != nil {
		t.Fatalf("decode %T: %v", dst, err)
	}
	return dst
}
func client(t *testing.T, h http.Handler) *g.Client {
	cfg, auth := gatewaytest.TLS(t, h)
	c, err := g.New(cfg, auth)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

// The scripted peer verifies the actual HTTPS requests, including omissions.
// Event entries advance test conditions without generating a network call.
func script(t *testing.T, steps ...step) *g.Client {
	t.Helper()
	var index atomic.Int32
	t.Cleanup(func() {
		if int(index.Load()) != len(steps) {
			t.Errorf("got %d calls, want %d", index.Load(), len(steps))
		}
	})
	return client(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(index.Add(1)) - 1
		if i >= len(steps) {
			t.Error("unexpected call", r.URL.Path)
			w.WriteHeader(500)
			return
		}
		s := steps[i]
		body, err := io.ReadAll(r.Body)
		var got, want any
		if len(body) > 0 || len(s.Request.Body) > 0 {
			if json.Unmarshal(body, &got) != nil || json.Unmarshal(s.Request.Body, &want) != nil {
				t.Error("body mismatch", i)
			}
		}
		if err != nil || r.Method != s.Request.Method || r.URL.RequestURI() != g.Root+s.Request.Path || !reflect.DeepEqual(got, want) {
			t.Errorf("unexpected request %d %s", i, r.URL.Path)
		}
		for k, v := range s.Headers {
			w.Header().Set(k, v)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(s.Response.Status)
		_, _ = w.Write(s.Response.Body)
	}))
}

func discover(t *testing.T, c *g.Client) g.Capabilities {
	t.Helper()
	v, err := c.Capabilities(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestStaticPairExample(t *testing.T) {
	steps := load(t, "static-tcp-udp")
	pair := decode[g.CheckRequest](t, steps[0].Request.Body, true).Candidates
	if len(pair) != 2 || pair[0].Protocol != "TCP" || pair[1].Protocol != "UDP" || pair[0].MappingID == pair[1].MappingID {
		t.Fatal("expected two independent protocols")
	}
	tcp := pair[0]
	tcp.Protocol, tcp.MappingID = "UDP", pair[1].MappingID
	if tcp != pair[1] || tcp.ExternalPort != 56301 || tcp.TargetPort != 56301 {
		t.Fatal("different tuples")
	}
	// Exercise real client association and validation against the device model.
	c := client(t, gatewaytest.NewWithProtocols("TCP", "UDP"))
	rev := *discover(t, c).Revision
	accepted := map[string]string{}
	first := map[string]g.Endpoint{}
	for i, s := range steps {
		switch s.Request.Path {
		case "check":
			in := decode[g.CheckRequest](t, s.Request.Body, true)
			in.ExpectedRevision = rev
			got, err := c.Check(t.Context(), in)
			if err != nil || !reflect.DeepEqual(got.Results, decode[g.Checks](t, s.Response.Body, false).Results) {
				t.Fatal(i, err)
			}
		case "apply":
			in := decode[g.ApplyRequest](t, s.Request.Body, true)
			in.ExpectedRevision = rev
			got, err := c.Apply(t.Context(), in)
			if err != nil || len(got.Risks) != 0 {
				t.Fatal(i, err)
			}
			rev = *got.Revision
			want := decode[g.Receipt](t, s.Response.Body, false)
			if len(got.Results) != len(want.Results) {
				t.Fatal(i)
			}
			for _, v := range got.Results {
				j := slices.IndexFunc(want.Results, func(w g.Result) bool { return w.MappingID == v.MappingID })
				if j < 0 || v.Outcome != want.Results[j].Outcome || !reflect.DeepEqual(v.Reason, want.Results[j].Reason) {
					t.Fatal(i, v)
				}
				switch v.Outcome {
				case "Accepted":
					accepted[v.MappingID] = *v.MappingVersion
				case "Deleted":
					if v.MappingVersion == nil || accepted[v.MappingID] != *v.MappingVersion {
						t.Fatal("wrong version removed", i)
					}
					delete(accepted, v.MappingID)
				}
			}
		case "observe":
			got, err := c.Observe(t.Context())
			want := decode[g.Observation](t, s.Response.Body, false)
			if err != nil || *got.Revision != rev || len(got.Risks) != 0 || len(got.Mappings) != len(want.Mappings) || len(got.Mappings) != len(accepted) {
				t.Fatal(i, err)
			}
			for _, d := range got.Mappings {
				id := d.Mapping.MappingID
				if !slices.ContainsFunc(want.Mappings, func(w g.Declaration) bool { return w.Mapping == d.Mapping }) || accepted[id] != d.MappingVersion || len(d.Endpoints) != 1 {
					t.Fatal("unexpected declaration", i)
				}
				ep := d.Endpoints[0]
				if ep.Runtime.Result != "Match" || ep.Commit.AppliedAt == nil {
					t.Fatal("not running", i)
				}
				if old, ok := first[id]; ok && (old.EndpointVersion != ep.EndpointVersion || !old.Commit.AppliedAt.Equal(*ep.Commit.AppliedAt)) {
					t.Fatal("survivor replaced")
				}
				first[id] = ep
			}
		}
	}
	if len(accepted) != 0 || len(first) != 2 {
		t.Fatal("pair lifecycle")
	}
}

func TestSharedClient(t *testing.T) {
	for _, name := range []string{"create-delete", "local-denial", "lost-response"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			d := gatewaytest.New()
			if name == "local-denial" {
				d.Deny(444)
			}
			c := client(t, d)
			rev := *discover(t, c).Revision
			steps := load(t, name)
			check := decode[g.CheckRequest](t, steps[0].Request.Body, true)
			check.ExpectedRevision = rev
			got, err := c.Check(ctx, check)
			want := decode[g.Checks](t, steps[0].Response.Body, false)
			if err != nil || !reflect.DeepEqual(got.Results, want.Results) {
				t.Fatal(got, err)
			}
			if got.Results[0].Decision == "Deny" {
				if name != "local-denial" || !slices.Equal(d.Calls(), []string{"capabilities", "check"}) {
					t.Fatal(d.Calls())
				}
				return
			}
			if name == "local-denial" || got.Results[0].Decision != "Allow" {
				t.Fatal("unexpected decision")
			}
			in := decode[g.ApplyRequest](t, steps[1].Request.Body, true)
			in.ExpectedRevision = rev
			if steps[1].Discard {
				d.DropNextApply()
			}
			receipt, err := c.Apply(ctx, in)
			intent := mapping.Intent{Mapping: check.Candidates[0], BaseRevision: rev}
			if name == "lost-response" {
				if !errors.Is(err, g.ErrTransport) || receipt.Results[0].Outcome != "Unknown" {
					t.Fatal(err)
				}
			} else {
				if err != nil || receipt.Results[0].Outcome != "Accepted" {
					t.Fatal(receipt, err)
				}
				intent.MappingVersion = *receipt.Results[0].MappingVersion
			}
			o, err := c.Observe(ctx)
			evidence := mapping.Inspect(intent, o, nil)
			if err != nil || evidence.Accepted != mapping.Yes || evidence.Uncertain || len(evidence.Entries) != 1 {
				t.Fatal(evidence, err)
			}
			for _, e := range evidence.Entries {
				if e.Commit != mapping.Yes || e.Runtime != mapping.Yes || e.AppliedAt.IsZero() {
					t.Fatal(e)
				}
			}
			again, err := c.Observe(ctx)
			if err != nil || !sameEvidence(o, again) || !slices.Equal(d.Calls(), []string{"capabilities", "check", "apply", "observe", "observe"}) {
				t.Fatal("unexpected replay or drift", err)
			}
			for _, s := range steps {
				if s.Request.Path != "apply" {
					continue
				}
				del := decode[g.ApplyRequest](t, s.Request.Body, true)
				if len(del.Delete) == 0 {
					continue
				}
				del.ExpectedRevision = *again.Revision
				r, err := c.Apply(ctx, del)
				if err != nil || r.Results[0].Outcome != "Deleted" {
					t.Fatal(r, err)
				}
				final, err := c.Observe(ctx)
				if err != nil || !mapping.Withdrawn(intent.Mapping, del.ExpectedRevision, final, true) {
					t.Fatal(final, err)
				}
				return
			}
			t.Fatal("missing withdrawal")
		})
	}
}

// Direct probes deliberately bypass normal client decisions. Versions and
// timestamps are symbolic; compare their relationships, never wall clocks.
func TestDeviceProbes(t *testing.T) {
	for _, name := range []string{"create-delete", "local-denial", "lost-response"} {
		t.Run(name, func(t *testing.T) {
			d := gatewaytest.New()
			if name == "local-denial" {
				d.Deny(444)
			}
			c := client(t, d)
			start := *discover(t, c).Revision
			versions := map[string]string{"10": start}
			bind := func(symbol, actual string) {
				if v, ok := versions[symbol]; ok && v != actual {
					t.Fatalf("inconsistent version %s -> %s", symbol, actual)
				}
				versions[symbol] = actual
			}
			var before *g.Observation
			for _, s := range load(t, name) {
				ctx := t.Context()
				switch s.Request.Path {
				case "check":
					in := decode[g.CheckRequest](t, s.Request.Body, true)
					in.ExpectedRevision = versions[in.ExpectedRevision]
					got, err := c.Check(ctx, in)
					want := decode[g.Checks](t, s.Response.Body, false)
					if err != nil || !reflect.DeepEqual(got.Results, want.Results) {
						t.Fatal(got, err)
					}
					bind(*want.Revision, *got.Revision)
				case "apply":
					in := decode[g.ApplyRequest](t, s.Request.Body, true)
					in.ExpectedRevision = versions[in.ExpectedRevision]
					r, err := c.Apply(ctx, in)
					if s.Response.Status == 409 {
						var conflict *g.HTTPError
						if !errors.As(err, &conflict) || conflict.Status != 409 || conflict.Code != "RevisionConflict" {
							t.Fatal(err)
						}
						bind(*decode[g.Failure](t, s.Response.Body, false).Revision, *conflict.Revision)
						continue
					}
					if err != nil {
						t.Fatal(err)
					}
					want := decode[g.Receipt](t, s.Response.Body, false)
					if want.Results[0].Outcome != "Rejected" && g.Compare(*r.Revision, in.ExpectedRevision) <= 0 {
						t.Fatal("successful write did not advance revision")
					}
					bind(*want.Revision, *r.Revision)
					got, w := r.Results[0], want.Results[0]
					if w.MappingVersion != nil && got.MappingVersion != nil {
						bind(*w.MappingVersion, *got.MappingVersion)
						w.MappingVersion = got.MappingVersion
					}
					slices.Sort(got.Effects)
					slices.Sort(w.Effects)
					if !reflect.DeepEqual(got, w) || len(r.Risks) != 0 {
						t.Fatal(got, w)
					}
					if w.Outcome == "Deleted" && w.MappingVersion == nil && !slices.Equal(got.Effects, []string{"RevisionAdvanced", "WithdrawalVerified"}) {
						t.Fatal("incorrect absent-ID receipt")
					}
				case "observe":
					got, err := c.Observe(ctx)
					want := decode[g.Observation](t, s.Response.Body, false)
					if err != nil || len(got.Mappings) != len(want.Mappings) || !reflect.DeepEqual(got.Coverage, want.Coverage) || len(got.Risks) > 0 {
						t.Fatal(got, err)
					}
					bind(*want.Revision, *got.Revision)
					if len(got.Mappings) == 0 {
						continue
					}
					if before != nil && !sameEvidence(*before, got) {
						t.Fatal("stale request changed evidence")
					}
					before = &got
					a, b := got.Mappings[0], want.Mappings[0]
					bind(b.BaseRevision, a.BaseRevision)
					bind(b.MappingVersion, a.MappingVersion)
					if !reflect.DeepEqual(a.Mapping, b.Mapping) || a.Phase != b.Phase || len(a.Endpoints) != 1 {
						t.Fatal(a)
					}
					x, y := a.Endpoints[0], b.Endpoints[0]
					bind(y.EndpointVersion, x.EndpointVersion)
					if g.Compare(a.BaseRevision, a.MappingVersion) >= 0 || g.Compare(a.MappingVersion, x.EndpointVersion) > 0 || g.Compare(x.EndpointVersion, *got.Revision) > 0 {
						t.Fatal("inconsistent version order")
					}
					if x.Address != y.Address || x.Category != y.Category || x.Commit.Result != y.Commit.Result || x.Runtime.Result != y.Runtime.Result {
						t.Fatal(x)
					}
				default:
					t.Fatal("unexpected probe operation")
				}
			}
		})
	}
}

// A fresh runtime check can advance checkedAt and changeToken.
func sameEvidence(a, b g.Observation) bool {
	if a.Revision == nil || b.Revision == nil || *a.Revision != *b.Revision || len(a.Mappings) != 1 || len(b.Mappings) != 1 || len(a.Risks)+len(b.Risks) != 0 || !reflect.DeepEqual(a.Coverage, b.Coverage) {
		return false
	}
	x, y := a.Mappings[0], b.Mappings[0]
	if x.BaseRevision != y.BaseRevision || x.MappingVersion != y.MappingVersion || x.Phase != y.Phase || !reflect.DeepEqual(x.Mapping, y.Mapping) || len(x.Endpoints) != 1 || len(y.Endpoints) != 1 {
		return false
	}
	p, q := x.Endpoints[0], y.Endpoints[0]
	return p.Address == q.Address && p.EndpointVersion == q.EndpointVersion && p.Commit.Result == q.Commit.Result && p.Commit.AppliedAt != nil && q.Commit.AppliedAt != nil && p.Commit.AppliedAt.Equal(*q.Commit.AppliedAt) && p.Runtime.Result == q.Runtime.Result
}

func TestOriginalCommit(t *testing.T) {
	s := load(t, "lost-response")
	a := decode[g.Observation](t, s[2].Response.Body, false)
	b := decode[g.Observation](t, s[4].Response.Body, false)
	if !sameEvidence(a, b) {
		t.Fatal("fresh runtime check lost original evidence")
	}
	b.Mappings[0].Endpoints[0].Commit.AppliedAt = b.Mappings[0].Endpoints[0].Runtime.CheckedAt
	if sameEvidence(a, b) {
		t.Fatal("accepted rewritten commit time")
	}
}

func TestAssociationExamples(t *testing.T) {
	for _, variant := range []string{"normal", "duplicate", "unidentified"} {
		t.Run(variant, func(t *testing.T) {
			s := load(t, "check-association")[0]
			want := []string{"Allow", "Deny", "Allow"}
			switch variant {
			case "duplicate":
				s.Response.Body = []byte(strings.Replace(string(s.Response.Body), `"m-c"`, `"m-b"`, 1))
				want = []string{"Allow", "Unknown", "Unknown"}
			case "unidentified":
				s.Response.Body = []byte(strings.Replace(string(s.Response.Body), `"mappingId"`, `"unknown"`, 1))
				want = []string{"Unknown", "Unknown", "Unknown"}
			}
			c := script(t, load(t, "discovery")[0], s)
			discover(t, c)
			got, err := c.Check(t.Context(), decode[g.CheckRequest](t, s.Request.Body, true))
			if (err == nil) != (variant == "normal") {
				t.Fatal(err)
			}
			for i, w := range want {
				if got.Results[i].Decision != w {
					t.Fatal(got)
				}
			}
		})
	}
	s := load(t, "partial-batch")[0]
	r := decode[g.Receipt](t, s.Response.Body, false)
	slices.Reverse(r.Results)
	s.Response.Body, _ = json.Marshal(r)
	c := script(t, load(t, "discovery")[0], s)
	discover(t, c)
	out, err := c.Apply(t.Context(), decode[g.ApplyRequest](t, s.Request.Body, true))
	if err != nil || out.Results[0].MappingID != "m-a" || out.Results[0].Outcome != "Accepted" || *out.Results[0].Reason != "PendingOperation" || out.Results[1].Outcome != "Rejected" || *out.Results[1].Reason != "ExecutionBlocked" || !reflect.DeepEqual(out.Risks, r.Risks) {
		t.Fatal(out, err)
	}
}

func TestApplyVersions(t *testing.T) {
	for _, tc := range []struct {
		name, id, version string
	}{
		{"valid", "", ""},
		{"failed-new", "m-b", "11"},
		{"unknown-new", "m-c", "12"},
		{"accepted-old", "m-a", "10"},
		{"accepted-future", "m-a", "13"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := load(t, "apply-versions")[0]
			in := decode[g.ApplyRequest](t, s.Request.Body, true)
			want := decode[g.Receipt](t, s.Response.Body, false)
			rows := make(map[string]g.Result)
			for i, row := range want.Results {
				rows[row.MappingID] = row
				if row.MappingID == tc.id {
					want.Results[i].MappingVersion = &tc.version
				}
			}
			if rows["m-a"].Outcome != "Accepted" || rows["m-b"].Outcome != "Failed" ||
				rows["m-b"].MappingVersion == nil || rows["m-c"].Outcome != "Unknown" ||
				rows["m-c"].MappingVersion != nil || len(want.Risks) == 0 {
				t.Fatal("missing version or risk case in shared example")
			}
			var err error
			s.Response.Body, err = json.Marshal(want)
			if err != nil {
				t.Fatal(err)
			}
			c := script(t, load(t, "discovery")[0], s)
			discover(t, c)
			got, err := c.Apply(t.Context(), in)
			if (tc.id == "" && err != nil) || (tc.id != "" && !errors.Is(err, g.ErrProtocol)) {
				t.Fatalf("unexpected apply error: %v", err)
			}
			if !reflect.DeepEqual(got.Risks, want.Risks) || len(got.Results) != len(rows) {
				t.Fatal("lost risk or result")
			}
			for _, row := range got.Results {
				expected, ok := rows[row.MappingID]
				if !ok {
					t.Fatal("unknown or repeated ID", row.MappingID)
				}
				delete(rows, row.MappingID)
				if row.MappingID == tc.id {
					if row.Outcome != "Unknown" || row.MappingVersion != nil {
						t.Fatal(row)
					}
				} else if !reflect.DeepEqual(row, expected) {
					t.Fatal("unrelated result changed", row)
				}
			}
		})
	}
}

func TestDiscovery(t *testing.T) {
	s := load(t, "discovery")
	c := script(t, s...)
	discover(t, c)
	if _, err := c.Status(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, v := range s[2:] {
		got, err := c.Interfaces(t.Context(), decode[g.InterfaceRequest](t, v.Request.Body, true))
		if err != nil || !reflect.DeepEqual(got, decode[g.Interfaces](t, v.Response.Body, false)) {
			t.Fatal(got, err)
		}
	}
}

func blocked(t *testing.T, err error) {
	t.Helper()
	if err != g.ErrBlocked {
		t.Fatal("expected blocked", err)
	}
}
func forbidden(t *testing.T, c *g.Client) {
	t.Helper()
	in := decode[g.ApplyRequest](t, load(t, "create-delete")[1].Request.Body, true)
	for _, intent := range []string{"Create", "Restore", "Update"} {
		in.Upsert[0].Intent = intent
		_, err := c.Apply(t.Context(), in)
		blocked(t, err)
	}
	in.Delete = []string{"m-b"}
	_, err := c.Apply(t.Context(), in)
	blocked(t, err)
	_, err = c.Resume(t.Context(), g.ResumeRequest{ExpectedRevision: "13", EventID: "e"})
	blocked(t, err)
}

func TestCleanup(t *testing.T) {
	for _, variant := range []string{"Write", "All", "Missing", "Future", "Read"} {
		t.Run(variant, func(t *testing.T) {
			ctx := t.Context()
			s := load(t, "cleanup-backoff")
			discovery := load(t, "discovery")
			check := load(t, "create-delete")[0]
			del := decode[g.ApplyRequest](t, s[1].Request.Body, true)
			caps := decode[g.Capabilities](t, s[0].Response.Body, false)
			if variant == "Read" {
				caps.Permissions = []string{"Read"}
			}
			s[0].Response.Body, _ = json.Marshal(caps)
			fail := decode[g.Failure](t, s[1].Response.Body, false)
			fail.Error.RetryScope = variant
			if variant == "Missing" {
				fail.Error.RetryScope = ""
			}
			s[1].Response.Body, _ = json.Marshal(fail)
			check.Request.Body = []byte(strings.ReplaceAll(string(check.Request.Body), `"10"`, `"13"`))
			check.Response.Body = []byte(strings.ReplaceAll(string(check.Response.Body), `"10"`, `"13"`))
			discovery[2].Response.Body = []byte(strings.ReplaceAll(string(discovery[2].Response.Body), `"10"`, `"13"`))
			queue := []step{s[0]}
			if variant != "Read" {
				queue = append(queue, s[1])
			}
			canRead := variant == "Read" || variant == "Write"
			if canRead {
				queue = append(queue, s[3], discovery[2], check)
			}
			queue = append(queue, s[5])
			if variant != "Read" {
				queue = append(queue, s[6], s[7])
			}
			c := script(t, queue...)
			now := time.Unix(100, 0)
			c.TestClock(func() time.Time { return now })
			discover(t, c)
			forbidden(t, c)
			_, err := c.Apply(ctx, del)
			if variant == "Read" {
				blocked(t, err)
			} else {
				var failure *g.HTTPError
				if !errors.As(err, &failure) || failure.Status != 503 {
					t.Fatal(err)
				}
				now = now.Add(59 * time.Second)
			}
			if canRead {
				if _, err := c.Status(ctx); err != nil {
					t.Fatal(err)
				}
				if _, err := c.Interfaces(ctx, g.InterfaceRequest{}); err != nil {
					t.Fatal(err)
				}
				got, err := c.Check(ctx, decode[g.CheckRequest](t, check.Request.Body, true))
				if err != nil || got.Results[0].Decision != "Allow" {
					t.Fatal(got, err)
				}
				forbidden(t, c)
			} else {
				_, err = c.Capabilities(ctx)
				blocked(t, err)
				_, err = c.Status(ctx)
				blocked(t, err)
			}
			_, err = c.Apply(ctx, del)
			blocked(t, err)
			now = now.Add(time.Second)
			o, err := c.Observe(ctx)
			if err != nil || len(o.Mappings) != 1 || len(o.Risks) != 0 || o.Mappings[0].Mapping.MappingID != del.Delete[0] {
				t.Fatal(o, err)
			}
			if variant == "Read" {
				_, err = c.Apply(ctx, del)
				blocked(t, err)
				return
			}
			del.ExpectedRevision = *o.Revision
			got, err := c.Apply(ctx, del)
			if err != nil || got.Results[0].Outcome != "Deleted" {
				t.Fatal(got, err)
			}
			final, err := c.Observe(ctx)
			if err != nil || !mapping.Withdrawn(o.Mappings[0].Mapping, del.ExpectedRevision, final, true) {
				t.Fatal(final, err)
			}
		})
	}
}
func TestUnsupported(t *testing.T) {
	ctx := t.Context()
	s := load(t, "unsupported")
	c := script(t, s[0], s[2], s[4])
	now := time.Unix(100, 0)
	c.TestClock(func() time.Time { return now })
	if discover(t, c).Compatibility != "Unsupported" {
		t.Fatal("expected unsupported")
	}
	forbidden(t, c)
	_, err := c.Status(ctx)
	blocked(t, err)
	_, err = c.Observe(ctx)
	blocked(t, err)
	_, err = c.Interfaces(ctx, g.InterfaceRequest{})
	blocked(t, err)
	_, err = c.Check(ctx, decode[g.CheckRequest](t, load(t, "create-delete")[0].Request.Body, true))
	blocked(t, err)
	_, err = c.Apply(ctx, decode[g.ApplyRequest](t, load(t, "cleanup-backoff")[1].Request.Body, true))
	blocked(t, err)
	if _, err := c.Capabilities(ctx); err == nil {
		t.Fatal("expected unavailable")
	}
	now = now.Add(59 * time.Second)
	_, err = c.Capabilities(ctx)
	blocked(t, err)
	now = now.Add(time.Second)
	if discover(t, c).Compatibility != "CleanupOnly" {
		t.Fatal("cleanup only")
	}
	forbidden(t, c)
}

// These are wire-format checks only. They do not simulate the device events.
func TestWireExamples(t *testing.T) {
	files, err := filepath.Glob(examples + "/*.json")
	if err != nil || len(files) == 0 {
		t.Fatal(err)
	}
	total := 0
	for _, file := range files {
		name := strings.TrimSuffix(filepath.Base(file), ".json")
		steps := load(t, name)
		total += len(steps)
		t.Run(name, func(t *testing.T) {
			for i, s := range steps {
				if s.Event != "" {
					continue
				}
				var req, out any
				switch s.Request.Path {
				case "capabilities":
					out = &g.Capabilities{}
				case "observe":
					out = &g.Observation{}
				case "status":
					out = &g.Status{}
				case "interfaces":
					req, out = &g.InterfaceRequest{}, &g.Interfaces{}
				case "check":
					req, out = &g.CheckRequest{}, &g.Checks{}
				case "apply":
					req, out = &g.ApplyRequest{}, &g.Receipt{}
				case "resume":
					req, out = &g.ResumeRequest{}, &g.ResumeResult{}
				default:
					t.Fatal(i, "unknown operation")
				}
				if req != nil {
					if s.Request.Method != "POST" || g.Decode(s.Request.Body, req, true) != nil {
						t.Fatal(i, "bad request")
					}
					if v, ok := req.(interface{ Valid() bool }); ok && !v.Valid() {
						t.Fatal(i, "invalid request")
					}
				} else if s.Request.Method != "GET" || len(s.Request.Body) > 0 {
					t.Fatal(i, "invalid GET")
				}
				if s.Response.Status != 200 {
					out = &g.Failure{}
				}
				if g.Decode(s.Response.Body, out, false) != nil {
					t.Fatal(i, "bad response")
				}
				h := decode[g.Header](t, s.Response.Body, false)
				if h.APIVersion != "v1" || h.Revision != nil && !g.ValidVersion(*h.Revision) {
					t.Fatal(i, "invalid header")
				}
				if o, ok := out.(*g.Observation); ok && !o.Valid() {
					t.Fatal(i, "invalid observation")
				}
			}
		})
	}
	if len(files) != 24 || total != 163 {
		t.Fatalf("Gateway API v1 baseline changed: %d scenarios, %d steps", len(files), total)
	}
	t.Logf("%d scenarios, %d steps including events", len(files), total)
}
