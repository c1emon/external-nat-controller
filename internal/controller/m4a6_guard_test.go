//go:build integration && m4a2

package controller

import (
	"context"
	"net/http"
	"sync"
	"testing"
)

func newClaimBarrier() *claimBarrier {
	return &claimBarrier{created: make(chan struct{}), resume: make(chan struct{}), result: make(chan error, 1)}
}

type claimBarrier struct {
	once            sync.Once
	created, resume chan struct{}
	result          chan error
}

type barrierTransport struct {
	http.RoundTripper
	b *claimBarrier
}

func (b *claimBarrier) wrap(rt http.RoundTripper) http.RoundTripper {
	return barrierTransport{rt, b}
}

func (tr barrierTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := tr.RoundTripper.RoundTrip(req)
	if err == nil && resp.StatusCode == http.StatusCreated && req.Method == http.MethodPost &&
		req.URL.Path == "/apis/"+claimGV.String()+"/vipreservationclaims" && !req.URL.Query().Has("dryRun") {
		tr.b.once.Do(func() {
			close(tr.b.created)
			select {
			case <-tr.b.resume:
			case <-req.Context().Done():
			}
			err = req.Context().Err()
			tr.b.result <- err
			if err != nil {
				resp.Body.Close()
				resp = nil
			}
		})
	}
	return resp, err
}

type createdResponse struct{}

func (createdResponse) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusCreated, Body: http.NoBody}, nil
}

func TestPairClaimBarrier(t *testing.T) {
	for _, abort := range []bool{true, false} {
		b := newClaimBarrier()
		ctx, cancel := context.WithCancel(t.Context())
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "/apis/"+claimGV.String()+"/vipreservationclaims", nil)
		must(t, err)
		if abort {
			cancel()
		} else {
			close(b.resume)
		}
		resp, err := b.wrap(createdResponse{}).RoundTrip(req)
		cancel()
		select {
		case got := <-b.result:
			if got != err || abort && (err != context.Canceled || resp != nil) || !abort && (err != nil || resp == nil) {
				t.Fatal("wrong Claim creation result", abort)
			}
		default:
			t.Fatal("Claim creation bypassed barrier")
		}
	}
}
