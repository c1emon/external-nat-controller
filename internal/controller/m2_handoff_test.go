//go:build integration && m2 && linux

package controller

import (
	"slices"
	"time"

	"external-nat.clemon.icu/controller/internal/gateway"
	core "k8s.io/api/core/v1"
)

// Wait for the first delete receipt in the real Secret watch. A pending
// Create for the successor before withdrawal is a failure, even if the
// eventual data plane looks correct.
func (l *labM2) deletionBefore(x, y endpointM2) string {
	l.Helper()
	timeout := time.After(8 * time.Second)
	for {
		select {
		case ev, ok := <-l.events.ResultChan():
			s, valid := ev.Object.(*core.Secret)
			if !ok || !valid {
				l.Fatal("lost journal watch during handoff")
			}
			if s.DeletionTimestamp != nil {
				continue
			}
			r, err := decode(s)
			must(l.T, err)
			for _, v := range r.Entries {
				if v.Op == nil {
					continue
				}
				if r.AppUID == string(y.app.UID) && v.Op.Kind == "Create" {
					l.Fatal("premature reuse")
				}
				if r.AppUID == string(x.app.UID) && v.Op.Kind == "Delete" && !v.Op.Pending && v.Op.Outcome == "Deleted" {
					if v.risky() || !gateway.ValidVersion(v.Op.Revision) || !slices.Contains(v.Op.Effects, "WithdrawalVerified") {
						l.Fatal("unconfirmed deletion")
					}
					return v.Op.Revision
				}
			}
		case <-timeout:
			l.Fatal("missing confirmed deletion")
		}
	}
}

func (l *labM2) compete(x endpointM2) endpointM2 {
	y := l.apply("b", vipB, "B")
	l.wait("conflicting rival", func() bool {
		l.refresh(y)
		return len(y.app.Status.Decisions) == 1 && y.app.Status.Decisions[0].Reason == "Conflict"
	})
	l.pf(x.vip)
	l.traffic(x.banner)
	l.Log("M2.4 rival Conflict, incumbent still receives new connections")
	l.withdraw(x)
	must(l.T, l.k.Delete(l.ctx, x.service))
	l.gone(x.service)
	l.successor(x, y)
	return y
}

func (l *labM2) successor(x, y endpointM2) {
	revision := l.deletionBefore(x, y)
	l.verified(y)
	op := l.record(y).Entries[y.app.Status.Mappings[0].MappingID].Op
	if gateway.Compare(op.Expected, revision) < 0 {
		l.Fatal("rival used stale revision")
	}
	l.Log("M2.4 withdrawal verified at", revision, "before rival create against", op.Expected)
}
