//go:build integration && m4a1

package controller

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type pairEndpoint struct {
	id, version, endpoint, applied, base string
	claim                                VIPReservationClaim
	secret                               client.ObjectKey
	journalUID                           string
}

func (old pairEndpoint) recreated(next pairEndpoint) bool {
	return old.id == next.id && old.claim.UID != next.claim.UID &&
		gateway.ValidVersion(old.version) && gateway.ValidVersion(next.version) && gateway.Compare(next.version, old.version) > 0 &&
		gateway.ValidVersion(old.endpoint) && gateway.ValidVersion(next.endpoint) && gateway.Compare(next.endpoint, old.endpoint) > 0
}

// The manager's transport is instrumented only in this test. Independent
// clients read the journal and device before forwarding a Release intent.
type releaseWitness struct {
	reader              client.Reader
	observe             func(context.Context) (gateway.Observation, error)
	mu                  sync.Mutex
	old                 pairEndpoint
	requestID, revision string
	failed              chan struct{}
}

func (w *releaseWitness) expect(old pairEndpoint) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.old, w.requestID, w.revision = old, "", ""
}

func (w *releaseWitness) proof(x *VIPReservationClaim) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.old.claim.UID != x.UID || w.requestID != x.Spec.RequestID {
		return ""
	}
	return w.revision
}

type witnessedTransport struct {
	http.RoundTripper
	w *releaseWitness
}

func (w *releaseWitness) wrap(rt http.RoundTripper) http.RoundTripper {
	return witnessedTransport{rt, w}
}

func (tr witnessedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/apis/"+claimGV.String()+"/vipreservationclaims/") && !tr.w.verify(r) {
		if r.Body != nil {
			r.Body.Close()
		}
		return nil, errors.New("missing pre-release evidence")
	}
	return tr.RoundTripper.RoundTrip(r)
}

func (w *releaseWitness) verify(req *http.Request) (ok bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	select {
	case <-w.failed:
		return false
	default:
	}
	defer func() {
		if !ok {
			close(w.failed)
		}
	}()
	if req.GetBody == nil {
		return false
	}
	body, err := req.GetBody()
	if err != nil {
		return false
	}
	defer body.Close()
	var x VIPReservationClaim
	if json.NewDecoder(io.LimitReader(body, 1<<20)).Decode(&x) != nil {
		return false
	}
	if x.Spec.Intent == "Reserve" {
		return true
	}
	old := w.old
	expected := old.claim.Spec
	expected.Intent, expected.RequestID = "Release", x.Spec.RequestID
	if old.claim.UID == "" || x.UID != old.claim.UID || x.Name != old.claim.Name || !expected.equal(x.Spec) ||
		x.Spec.RequestID == "" || x.Spec.RequestID == old.claim.Spec.RequestID {
		return false
	}
	// The last metadata update removes the finalizer after the journal
	// has already been retired. It must match the previously proved request.
	if !hasNATFinalizer(&x) {
		return w.requestID == x.Spec.RequestID && claimConfirmed(&x, "Released")
	}
	var s core.Secret
	ctx, cancel := context.WithTimeout(req.Context(), 10*time.Second)
	defer cancel()
	if w.reader.Get(ctx, old.secret, &s) != nil || string(s.UID) != old.journalUID {
		return false
	}
	record, err := decode(&s)
	if err != nil {
		return false
	}
	v := record.Entries[old.id]
	if v == nil || v.Version != old.version || v.Base != old.base || !v.matchesClaim(&old.claim) ||
		!v.Cleaning || !v.Withdrawn || v.risky() || v.Creating || v.Op == nil || v.Op.Kind != "Delete" || v.Op.Pending ||
		v.CreateOp != nil && v.CreateOp.Pending {
		return false
	}
	o, err := w.observe(ctx)
	if err != nil || !clearView(o) || !gatewayProtectionActive(o.Protection) || !mapping.Withdrawn(v.Mapping, v.Op.Expected, o, true) {
		return false
	}
	for _, d := range o.Mappings {
		if d.Mapping.Protocol == v.Mapping.Protocol {
			return false
		}
	}
	w.requestID, w.revision = x.Spec.RequestID, *o.Revision
	return true
}
