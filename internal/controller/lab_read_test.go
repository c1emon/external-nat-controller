//go:build integration && (m2 || m4a1 || m4a2)

package controller

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"external-nat.clemon.icu/controller/internal/gateway"
)

func TestLabReads(t *testing.T) {
	for _, tc := range []struct {
		name    string
		policy  labReadPolicy
		status  int
		code    string
		retry   time.Duration
		seconds []int
	}{
		{"M2 temporary", m2Reads, 503, "", 0, []int{0, 1, 2}},
		{"M2 retry window", m2Reads, 503, "Busy", 3 * time.Second, []int{0, 3, 4}},
		{"M4 missing code", m4Reads, 503, "", 0, []int{0}},
		{"M4 other error", m4Reads, 503, "Busy", 0, []int{0}},
		{"M4 wrong status", m4Reads, 429, "EvidenceIncomplete", 0, []int{0}},
		{"M4 backoff", m4Reads, 503, "EvidenceIncomplete", 0, []int{0, 1, 3, 7}},
		{"M4 retry window", m4Reads, 503, "EvidenceIncomplete", 10 * time.Second, []int{0, 10, 12, 16}},
		{"M4 excessive delay", m4Reads, 503, "EvidenceIncomplete", 11 * time.Second, []int{0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l := &labFixture{T: t, reads: tc.policy}
				start := time.Now()
				failure := &gateway.HTTPError{Status: tc.status, Code: tc.code, Retry: gateway.Backoff{All: start.Add(tc.retry)}}
				var calls []int
				_, err := readLab(t.Context(), l, func(context.Context) (gateway.Status, error) {
					calls = append(calls, int(time.Since(start)/time.Second))
					return gateway.Status{}, failure
				})
				if err != failure || !slices.Equal(calls, tc.seconds) {
					t.Fatalf("unexpected read attempts at %v, error %v", calls, err)
				}
			})
		})
	}
	synctest.Test(t, func(t *testing.T) {
		l := &labFixture{T: t, reads: m4Reads}
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()
		calls := 0
		start := time.Now()
		read := func(context.Context) (gateway.Observation, error) {
			calls++
			return gateway.Observation{}, &gateway.HTTPError{Status: 503, Code: "EvidenceIncomplete"}
		}
		_, err := readLab(ctx, l, read)
		if err != context.DeadlineExceeded || calls != 1 || time.Since(start) != 500*time.Millisecond {
			t.Fatal("ignored context during retry")
		}
		if _, err := readLab(ctx, l, read); err != context.DeadlineExceeded || calls != 1 {
			t.Fatal("read after context expiration")
		}
		o, err := readLab(t.Context(), l, func(ctx context.Context) (gateway.Observation, error) {
			if calls == 1 {
				return read(ctx)
			}
			calls++
			return gateway.Observation{Coverage: gateway.Coverage{Declarations: true}}, nil
		})
		if err != nil || !o.Coverage.Declarations || clearView(o) || calls != 3 {
			t.Fatal("partial observation must reach the evidence check without retry")
		}
	})
}
