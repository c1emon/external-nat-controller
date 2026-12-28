package gateway

import (
	"context"
	"encoding/json/v2"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const caps = `{"apiVersion":"v1","revision":"1","compatibility":"Full","permissions":["Read","Write"],"profiles":[],"platformVersion":"test","pluginVersion":"test","limits":{"maxBatch":10,"maxMappings":10,"maxEndpoints":10,"maxRequestBytes":8192},"future":1}`
const protection = `{"complete":true,"emergencyDisabled":false,"retiring":false,"incidents":[]}`

func candidate(id string) Mapping {
	return Mapping{MappingID: id, Family: "IPv4", Interface: "wan", Protocol: "TCP", Mode: "DNAT", AddressType: "Static", ExternalAddress: "192.0.2.1", ExternalPort: 8443, TargetAddress: "10.0.0.1", TargetPort: 443}
}
func create() ApplyRequest {
	return ApplyRequest{"1", []Upsert{{"Create", candidate("a")}}, []string{}}
}
func serve(t *testing.T, h http.HandlerFunc) (Config, Credentials) {
	t.Helper()
	s := httptest.NewUnstartedServer(h)
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	s.StartTLS()
	t.Cleanup(s.Close)
	a := netip.MustParseAddrPort(s.Listener.Addr().String())
	b := Binding{"OPNsense", a.Addr().String(), "example.com", "test-ca", a.Port()}
	return Config{Binding: b, CAPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw})}, Credentials{b, "kubernetes.io/basic-auth", "test", "test"}
}
func connect(t *testing.T, cfg Config, auth Credentials) *Client {
	t.Helper()
	c, err := New(cfg, auth)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}
func ready(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	cfg, a := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == Root+"capabilities" {
			fmt.Fprint(w, caps)
			return
		}
		h(w, r)
	})
	c := connect(t, cfg, a)
	if _, err := c.Capabilities(t.Context()); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestTransport(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("NO_PROXY", "")
	ctx := t.Context()
	var calls atomic.Int32
	cfg, a := serve(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		u, p, ok := r.BasicAuth()
		if !ok || u != "test" || p != "test" || r.TLS.ServerName != "example.com" || r.Method != "GET" || r.ContentLength != 0 || r.Header.Get("Content-Type") != "" {
			t.Error("unexpected GET")
		}
		if r.URL.Path == Root+"capabilities" {
			fmt.Fprint(w, caps)
			return
		}
		http.Redirect(w, r, "/unexpected", 302)
	})
	for _, change := range []func(*Credentials){
		func(a *Credentials) { a.Host = "other" }, func(a *Credentials) { a.TLSServerName = "" }, func(a *Credentials) { a.Port = 0 }, func(a *Credentials) { a.CARef = "" }, func(a *Credentials) { a.Type = "Opaque" }, func(a *Credentials) { a.Provider = "other" },
	} {
		bad := a
		change(&bad)
		if _, err := New(cfg, bad); err == nil {
			t.Fatal("invalid binding")
		}
	}
	system := cfg
	system.CARef = ""
	system.CAPEM = nil
	auth := a
	auth.CARef = ""
	if _, err := New(system, auth); err == nil {
		t.Fatal("implicit trust")
	}
	auth.CARef = "@system"
	if _, err := connect(t, system, auth).Capabilities(ctx); err == nil {
		t.Fatal("untrusted cert")
	}
	bad := cfg
	bad.CAPEM = append([]byte("bad"), cfg.CAPEM...)
	if _, err := New(bad, a); err == nil {
		t.Fatal("invalid CA bundle")
	}
	bad = cfg
	bad.SourceIP = "192.0.2.222"
	if _, err := connect(t, bad, a).Capabilities(ctx); err == nil {
		t.Fatal("source fallback")
	}
	bad = cfg
	bad.TLSServerName = "invalid.example"
	auth = a
	auth.TLSServerName = bad.TLSServerName
	if _, err := connect(t, bad, auth).Capabilities(ctx); err == nil {
		t.Fatal("wrong SNI")
	}
	c := connect(t, cfg, a)
	if c.http.Transport.(*http.Transport).Proxy != nil {
		t.Fatal("proxy")
	}
	if _, err := c.Capabilities(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Status(ctx); err == nil || calls.Load() != 2 {
		t.Fatal("unexpected credential transmission")
	}
}
func TestTimeout(t *testing.T) {
	var writes atomic.Int32
	c := ready(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("invalid post")
		}
		if r.URL.Path == Root+"apply" {
			writes.Add(1)
		}
		time.Sleep(120 * time.Millisecond)
		fmt.Fprint(w, `{"apiVersion":"v1","revision":"1","results":[{"mappingId":"a","decision":"Allow","reason":null}]}`)
	})
	c.read = time.Second
	c.write = 50 * time.Millisecond
	if _, err := c.Check(t.Context(), CheckRequest{"1", []Mapping{candidate("a")}}); err != nil {
		t.Fatal(err)
	}
	out, err := c.Apply(t.Context(), create())
	if !errors.Is(err, context.DeadlineExceeded) || writes.Load() != 1 || out.Results[0].Outcome != "Unknown" {
		t.Fatal("uncertain write", err)
	}
}

func TestCheckRevisionConflict(t *testing.T) {
	for _, revision := range []string{"2", "invalid"} {
		c := ready(t, func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"apiVersion":"v1","revision":%q,"results":[{"mappingId":"a","decision":"Allow","reason":null}]}`, revision)
		})
		out, err := c.Check(t.Context(), CheckRequest{"1", []Mapping{candidate("a")}})
		if err != ErrProtocol || out.Results[0].Decision != "Unknown" ||
			(revision == "2") != (out.Revision != nil) || out.Revision != nil && *out.Revision != revision {
			t.Fatal("cross-revision check must expose only a valid header and no decisions")
		}
	}
}

func TestAssociation(t *testing.T) {
	const good = `{"mappingId":"a","decision":"Allow","reason":null}`
	const bad = `{"mappingId":"b","decision":"Deny","reason":"LocalDenied"}`
	for _, tc := range []struct {
		rows, a, b string
		ok         bool
	}{
		{bad + "," + good, "Allow", "Deny", true},
		{good + "," + bad + "," + bad, "Allow", "Unknown", false},
		{good, "Allow", "Unknown", false},
		{good + "," + strings.Replace(bad, "Deny", "other", 1), "Allow", "Unknown", false},
		{good + "," + bad + `,{"mappingId":"extra"}`, "Allow", "Deny", false},
		{good + "," + bad + ",{}", "Unknown", "Unknown", false},
	} {
		c := ready(t, func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"apiVersion":"v1","revision":"1","results":[%s]}`, tc.rows)
		})
		out, err := c.Check(t.Context(), CheckRequest{"1", []Mapping{candidate("a"), candidate("b")}})
		if (err == nil) != tc.ok || out.Results[0].Decision != tc.a || out.Results[1].Decision != tc.b {
			t.Fatal(tc, out, err)
		}
	}
}

func TestPermissions(t *testing.T) {
	var calls atomic.Int32
	cfg, a := serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			fmt.Fprint(w, strings.Replace(caps, "Full", "CleanupOnly", 1))
		case 2:
			fmt.Fprint(w, `{"apiVersion":"v1","revision":"2","results":[{"operation":"Delete","mappingId":"a","outcome":"Deleted","mappingVersion":null,"reason":null,"effects":["RevisionAdvanced","WithdrawalVerified"]}],"risks":[]}`)
		case 3:
			fmt.Fprint(w, strings.Replace(caps, "Full", "Unsupported", 1))
		default:
			t.Error("unexpected request")
		}
	})
	ctx := t.Context()
	c := connect(t, cfg, a)
	del := ApplyRequest{"1", []Upsert{}, []string{"a"}}
	if _, err := c.Apply(ctx, del); err != ErrBlocked {
		t.Fatal(err)
	}
	if _, err := c.Capabilities(ctx); err != nil {
		t.Fatal(err)
	}
	mixed := create()
	mixed.Delete = []string{"b"}
	if _, err := c.Apply(ctx, mixed); err != ErrBlocked {
		t.Fatal(err)
	}
	if _, err := c.Resume(ctx, ResumeRequest{"1", "x"}); err != ErrBlocked {
		t.Fatal(err)
	}
	if _, err := c.Apply(ctx, del); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Capabilities(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Observe(ctx); err != ErrBlocked {
		t.Fatal(err)
	}
	if _, err := c.Apply(ctx, del); err != ErrBlocked {
		t.Fatal(err)
	}
}
func TestBackoff(t *testing.T) {
	now := time.Unix(100, 0)
	c := ready(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "10")
		w.WriteHeader(503)
		fmt.Fprint(w, `{"apiVersion":"v1","revision":"1","error":{"code":"Unavailable","retryScope":"Write"}}`)
	})
	c.now = func() time.Time { return now }
	ctx := t.Context()
	_, err := c.Apply(ctx, create())
	var failure *HTTPError
	if !errors.As(err, &failure) || failure.Code != "Unavailable" || failure.Status != 503 || !c.Backoff().Write.Equal(now.Add(10*time.Second)) {
		t.Fatal(err)
	}
	if _, err := c.Interfaces(ctx, InterfaceRequest{}); !errors.As(err, &failure) {
		t.Fatal(err)
	}
	c.Restrict(Backoff{All: now.Add(5 * time.Second)})
	if _, err := c.Capabilities(ctx); err != ErrBlocked {
		t.Fatal(err)
	}
	now = now.Add(6 * time.Second)
	if _, err := c.Capabilities(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Apply(ctx, create()); err != ErrBlocked {
		t.Fatal(err)
	}
	if !retryTime(now.UTC().Format(http.TimeFormat), now).Equal(now) || !retryTime("-1", now).IsZero() {
		t.Fatal("retry time")
	}
}
func TestMalformed(t *testing.T) {
	for _, data := range []string{`{"apiVersion":"v1"}`, `{"apiVersion":"v1","revision":0}`, `{"apiVersion":"v1","revision":"1","revision":"2"}`, `{"apiversion":"v1","revision":null}`} {
		if Decode([]byte(data), &Header{}, false) == nil {
			t.Fatal(data)
		}
	}
	data, _ := json.Marshal(create())
	if Decode(data, &ApplyRequest{}, true) != nil {
		t.Fatal("valid request")
	}
	if Decode([]byte(strings.Replace(string(data), "targetPort", "unknown", 1)), &ApplyRequest{}, true) == nil {
		t.Fatal("unknown request field")
	}
}

func TestUnreadableRevision(t *testing.T) {
	var count atomic.Int32
	cfg, a := serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch count.Add(1) {
		case 1:
			fmt.Fprint(w, strings.Replace(caps, `"revision":"1"`, `"revision":null`, 1))
		case 2:
			fmt.Fprint(w, caps)
		case 3:
			fmt.Fprint(w, `{"apiVersion":"v1","revision":"2","eventId":"e","outcome":"Resolved","protection":`+protection+"}")
		case 4:
			fmt.Fprint(w, `{"apiVersion":"v1","revision":null,"changeToken":null,"coverage":{"declarations":false,"runtime":false,"risks":false,"reasons":[]},"mappings":[],"risks":[],"protection":`+protection+"}")
		default:
			t.Error("unexpected write")
		}
	})
	c := connect(t, cfg, a)
	ctx := t.Context()
	if _, err := c.Capabilities(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Apply(ctx, create()); err != ErrBlocked {
		t.Fatal(err)
	}
	if _, err := c.Capabilities(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Resume(ctx, ResumeRequest{"1", "e"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Observe(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Resume(ctx, ResumeRequest{"2", "e"}); err != ErrBlocked {
		t.Fatal(err)
	}
}
func TestContradictions(t *testing.T) {
	m := candidate("a")
	data, _ := json.Marshal(m)
	bad := strings.Replace(strings.Replace(string(data), "Static", "Dynamic", 1), "192.0.2.1", "", 1)
	if Decode([]byte(bad), &Mapping{}, true) == nil {
		t.Fatal("explicit dynamic address")
	}
	version := "2"
	if (Result{Outcome: "Deleted", Operation: "Delete", MappingVersion: &version}).valid("1", "3") {
		t.Fatal("new version on delete")
	}
	e := Endpoint{Address: m.ExternalAddress, Category: "Private", EndpointVersion: "2", Commit: Commit{Result: "Pending"}, Runtime: Runtime{Result: "Unknown"}}
	o := Observation{Mappings: []Declaration{{Mapping: m, Phase: "Active", BaseRevision: "1", MappingVersion: "2", Endpoints: []Endpoint{e}}}}
	if !o.Valid() {
		t.Fatal("valid observation")
	}
	o.Mappings[0].Endpoints = append(o.Mappings[0].Endpoints, e)
	if o.Valid() {
		t.Fatal("duplicate")
	}
	o.Mappings[0].Endpoints = []Endpoint{e}
	o.Mappings[0].Waiting = []Waiting{{e.Address, "EntryConflict"}}
	if o.Valid() {
		t.Fatal("overlap")
	}
}

func TestContradictoryReceipts(t *testing.T) {
	ver := "1"
	reason := "LocalDenied"
	for _, row := range []Result{
		{Operation: "Delete", Outcome: "Deleted", Effects: []string{"RevisionAdvanced", "WithdrawalVerified", "DeclarationRemoved"}},
		{Operation: "Delete", Outcome: "Deleted", MappingVersion: &ver, Effects: []string{"OpeningStarted"}},
		{Operation: "Create", Outcome: "Rejected", Reason: &reason, Effects: []string{"OpeningStarted"}},
		{Operation: "Update", Outcome: "Updated", MappingVersion: &ver, Effects: []string{"OpeningStarted"}},
		{Operation: "Update", Outcome: "Updated", MappingVersion: &ver, Effects: []string{"RecoveryBlocked"}},
		{Operation: "Update", Outcome: "Updated", MappingVersion: &ver, Effects: []string{"WithdrawalVerified"}},
		{Operation: "Create", Outcome: "Unchanged", MappingVersion: &ver, Effects: []string{"RevisionAdvanced"}},
	} {
		if row.valid("1", "2") {
			t.Errorf("accepted contradiction: %+v", row)
		}
	}
	update := Result{Operation: "Update", Outcome: "Updated", MappingVersion: &ver, Effects: []string{"MetadataSaved"}}
	if update.valid("1", "1") || !update.valid("1", "2") {
		t.Error("metadata revision")
	}
	c := ready(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"apiVersion":"v1","revision":"2","risks":[],"results":[
 {"mappingId":"b","operation":"Delete","outcome":"Deleted","reason":null,"mappingVersion":null,"effects":["WithdrawalVerified","RevisionAdvanced"]},
 {"mappingId":"a","operation":"Delete","outcome":"Deleted","reason":null,"mappingVersion":null,"effects":["DeclarationRemoved","WithdrawalVerified","RevisionAdvanced"]}]}`)
	})
	got, err := c.Apply(t.Context(), ApplyRequest{"1", []Upsert{}, []string{"a", "b"}})
	if err != ErrProtocol || got.Results[0].Outcome != "Unknown" || got.Results[1].Outcome != "Deleted" {
		t.Fatal(got, err)
	}
}

func TestBeforeSendHasIndependentDeadline(t *testing.T) {
	cfg, auth := serve(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, caps) })
	cfg.ReadTimeout = 100 * time.Millisecond
	c := connect(t, cfg, auth)
	// Simulate a slow Lease read, bounded by the caller instead of gateway I/O.
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	c.BeforeSend = func(check context.Context) bool {
		got, _ := check.Deadline()
		want, _ := ctx.Deadline()
		if !got.Equal(want) {
			t.Fatal("gateway deadline leaked to lease")
		}
		time.Sleep(120 * time.Millisecond)
		return check.Err() == nil
	}
	if _, err := c.Capabilities(ctx); err != nil {
		t.Fatal(err)
	}
}
