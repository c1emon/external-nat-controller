package controller

import (
	"context"
	"sync"
	"time"

	coord "k8s.io/api/coordination/v1"
	errors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const leaseSeconds int32 = 8

// Each Start owns at most one term. An API partition cancels that term
// and exits the manager. A standby waits on an unchanged Lease RV using
// local elapsed time, never a remote wall-clock timestamp.
type writer struct {
	*Store
	mu      sync.Mutex
	active  sync.WaitGroup
	ctx     context.Context
	stop    context.CancelFunc
	term    string
	key     client.ObjectKey
	lease   coord.Lease
	renewed time.Time
}

func (w *writer) elect(ctx context.Context, key client.ObjectKey) (coord.Lease, error) {
	var observed string
	var since time.Time
	holder := fresh()
	duration := leaseSeconds
	for ctx.Err() == nil {
		var l coord.Lease
		err := w.Reader.Get(ctx, key, &l)
		absent := errors.IsNotFound(err)
		if err == nil && l.ResourceVersion != observed {
			observed = l.ResourceVersion
			since = time.Now()
		}
		// Legacy C3 locks have no duration and require explicit fencing.
		if absent || err == nil && l.DeletionTimestamp == nil && l.Spec.LeaseDurationSeconds != nil && *l.Spec.LeaseDurationSeconds == duration && time.Since(since) >= time.Duration(duration)*time.Second {
			if absent {
				l = coord.Lease{ObjectMeta: meta.ObjectMeta{Name: key.Name, Namespace: key.Namespace}}
			}
			now := meta.NowMicro()
			l.Spec = coord.LeaseSpec{HolderIdentity: &holder, LeaseDurationSeconds: &duration, AcquireTime: &now, RenewTime: &now}
			if absent {
				err = w.Writer.Create(ctx, &l)
			} else {
				err = w.Writer.Update(ctx, &l)
			}
			if err == nil && l.UID != "" && l.ResourceVersion != "" {
				return l, nil
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(500 * time.Millisecond):
		}
	}
	return coord.Lease{}, ctx.Err()
}

func (w *writer) Start(ctx context.Context) error {
	key := client.ObjectKey{Namespace: w.Namespace, Name: "external-nat-writer"}
	l, err := w.elect(ctx, key)
	if err != nil {
		return nil
	}
	w.mu.Lock()
	w.key = key
	w.lease = l
	w.renewed = time.Now()
	w.term = string(l.UID) + "/" + *l.Spec.HolderIdentity + "/" + fresh()
	w.ctx, w.stop = context.WithCancel(ctx)
	w.mu.Unlock()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-w.ctx.Done():
			w.mu.Lock()
			w.stop()
			last := w.lease
			w.mu.Unlock()
			w.active.Wait()
			if ctx.Err() == nil {
				return errSync
			}
			end, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = w.Writer.Delete(end, &last, client.Preconditions{UID: &last.UID, ResourceVersion: &last.ResourceVersion})
			return nil
		case <-tick.C:
			w.verify(w.ctx, true)
		}
	}
}
func (w *writer) check(ctx context.Context) bool { return w.verify(ctx, false) }
func (w *writer) verify(ctx context.Context, renew bool) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ctx == nil || w.ctx.Err() != nil || ctx.Err() != nil {
		return false
	}
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var l coord.Lease
	if time.Since(w.renewed) > 5*time.Second || w.Reader.Get(probe, w.key, &l) != nil || l.UID != w.lease.UID || l.ResourceVersion != w.lease.ResourceVersion || l.DeletionTimestamp != nil || l.Spec.HolderIdentity == nil || *l.Spec.HolderIdentity != *w.lease.Spec.HolderIdentity {
		if ctx.Err() == nil {
			w.stop()
		}
		return false
	}
	if renew {
		now := meta.NowMicro()
		l.Spec.RenewTime = &now
		if w.Writer.Update(probe, &l) != nil {
			w.stop()
			return false
		}
		w.lease = l
		w.renewed = time.Now()
	}
	return w.ctx.Err() == nil && ctx.Err() == nil
}
func (w *writer) enter(ctx context.Context) (context.Context, func(), error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ctx == nil || w.ctx.Err() != nil {
		return nil, nil, errSync
	}
	c, cancel := context.WithCancel(w.ctx)
	detach := context.AfterFunc(ctx, cancel)
	w.active.Add(1)
	return c, func() { detach(); cancel(); w.active.Done() }, nil
}
