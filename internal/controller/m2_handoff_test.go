//go:build integration && m2 && linux

package controller

import (
	"slices"
	"time"

	"external-nat.clemon.icu/controller/internal/gateway"
	core "k8s.io/api/core/v1"
)

// The receipt precedes a separate observation confirming withdrawal.
// Reject successor operations before both are durable in the Secret.
func (l *labM2) deletionBefore(x, y endpointM2, id string) string {
	l.Helper()
	var receipt *operation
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
			for key, v := range r.Entries {
				if v.Op == nil {
					continue
				}
				if r.AppUID == string(y.app.UID) && v.Op.Kind == "Create" {
					l.Fatal("premature reuse")
				}
				if r.AppUID == string(x.app.UID) && key == id && v.Op.Kind == "Delete" && !v.Op.Pending && v.Op.Outcome == "Deleted" {
					if v.risky() || !gateway.ValidVersion(v.Op.Revision) || !slices.Contains(v.Op.Effects, "WithdrawalVerified") {
						l.Fatal("unconfirmed deletion")
					}
					if !v.Withdrawn {
						receipt = v.Op
						continue
					}
					if receipt == nil || receipt.ID != v.Op.ID || receipt.Revision != v.Op.Revision || !v.Cleaning {
						l.Fatal("withdrawal not correlated with delete receipt")
					}
					return v.Op.Revision
				}
			}
		case <-timeout:
			l.Fatal("missing confirmed deletion")
		}
	}
}

func (l *labM2) conflict(y endpointM2) {
	l.Helper()
	l.wait("conflicting rival", func() bool {
		l.refresh(y)
		s := y.app.Status
		return s.ObservedGeneration == y.app.Generation && len(s.Mappings) == 0 &&
			len(s.Decisions) == 1 && s.Decisions[0].Reason == "Conflict" && s.Decisions[0].Eligible == "False"
	})
}

func (l *labM2) compete(x endpointM2) endpointM2 {
	id := x.app.Status.Mappings[0].MappingID
	y := l.apply("b", vipB, "B")
	l.conflict(y)
	l.pf(x.vip)
	l.traffic(x.banner)
	l.Log("M2.4 rival Conflict, incumbent still receives new connections")
	l.withdraw(x)
	must(l.T, l.k.Delete(l.ctx, x.service))
	l.gone(x.service)
	l.successor(x, y, id)
	return y
}

func (l *labM2) successor(x, y endpointM2, id string) {
	revision := l.deletionBefore(x, y, id)
	l.verified(y)
	op := l.record(y.app).Entries[y.app.Status.Mappings[0].MappingID].Op
	if gateway.Compare(op.Expected, revision) < 0 {
		l.Fatal("rival used stale revision")
	}
	l.Log("M2.4 withdrawal verified at", revision, "before rival create against", op.Expected)
}
