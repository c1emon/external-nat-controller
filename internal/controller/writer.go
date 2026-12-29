package controller

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	coord "k8s.io/api/coordination/v1"
	errors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const leaseSeconds int32 = 8
const drainTimeout = 45 * time.Second

// Each Start owns at most one term. An API partition cancels that term
// and exits the manager. A standby waits on an unchanged Lease RV using
// local elapsed time, never a remote wall-clock timestamp.
type writer struct {
	metrics *telemetry
	*Store
	mu       sync.Mutex
	shutdown <-chan struct{}
	failed   atomic.Bool
	active   int
	drained  chan struct{}
	ctx      context.Context
	stop     context.CancelFunc
	term     string
	key      client.ObjectKey
	lease    coord.Lease
	renewed  time.Time
}

const writerFreshness = 5 * time.Second

func (w *writer) renewedNow() {
	now := time.Now()
	w.renewed = now
	if w.metrics != nil {
		w.metrics.renewed.Store(&now)
	}
}

func heldLease(l *coord.Lease, holder string) bool {
	return l.UID != "" && l.ResourceVersion != "" && l.DeletionTimestamp == nil &&
		l.Spec.LeaseDurationSeconds != nil && *l.Spec.LeaseDurationSeconds == leaseSeconds &&
		l.Spec.HolderIdentity != nil && *l.Spec.HolderIdentity == holder
}

func (w *writer) elect(ctx context.Context, key client.ObjectKey) (coord.Lease, error) {
	var observed, previous string
	var since time.Time
	holder := fresh()
	for ctx.Err() == nil {
		select {
		case <-w.shutdown:
			return coord.Lease{}, context.Canceled
		default:
		}
		var l coord.Lease
		attempt, cancel := context.WithTimeout(ctx, 2*time.Second)
		err := w.Reader.Get(attempt, key, &l)
		absent := errors.IsNotFound(err)
		if err == nil && l.ResourceVersion != observed {
			observed = l.ResourceVersion
			since = time.Now()
		}
		// Legacy C3 locks have no duration and require explicit fencing.
		invalid := err == nil && (l.Spec.LeaseDurationSeconds == nil || *l.Spec.LeaseDurationSeconds != leaseSeconds)
		if absent || err == nil && !invalid && l.DeletionTimestamp == nil && time.Since(since) >= time.Duration(leaseSeconds)*time.Second {
			if absent {
				l = coord.Lease{ObjectMeta: meta.ObjectMeta{Name: key.Name, Namespace: key.Namespace}}
			}
			now := meta.NowMicro()
			uid := l.UID
			l.Spec = coord.LeaseSpec{HolderIdentity: new(holder), LeaseDurationSeconds: new(leaseSeconds), AcquireTime: &now, RenewTime: &now}
			if absent {
				err = w.Writer.Create(attempt, &l)
			} else {
				err = w.Writer.Update(attempt, &l)
			}
			if err == nil && attempt.Err() == nil && heldLease(&l, holder) && (absent || uid == l.UID) {
				cancel()
				return l, nil
			}
			if err == nil {
				err = errSync
			}
		}
		reason := electionFailure(err, invalid, attempt.Err())
		cancel()
		if reason != "" && reason != previous && ctx.Err() == nil {
			slog.Warn("Writer Lease election blocked", "reason", reason)
		}
		previous = reason
		select {
		case <-w.shutdown:
			return coord.Lease{}, context.Canceled
		case <-ctx.Done():
		case <-time.After(500 * time.Millisecond):
		}
	}
	return coord.Lease{}, ctx.Err()
}

func electionFailure(err error, invalid bool, deadline error) string {
	switch {
	case deadline == context.DeadlineExceeded:
		return "Timeout"
	case invalid:
		return "IncompatibleLease"
	case errors.IsForbidden(err), errors.IsUnauthorized(err):
		return "AccessDenied"
	case err == nil, errors.IsConflict(err), errors.IsAlreadyExists(err), errors.IsNotFound(err):
		return ""
	default:
		return "LeaseUnavailable"
	}
}

func (w *writer) Start(ctx context.Context) (result error) {
	// controller-runtime may only log a runnable error once shutdown begins.
	defer func() { w.failed.Store(result != nil) }()
	key := client.ObjectKey{Namespace: w.Namespace, Name: "external-nat-writer"}
	l, err := w.elect(ctx, key)
	if err != nil {
		return nil
	}
	w.mu.Lock()
	w.key = key
	w.lease = l
	w.renewedNow()
	w.term = string(l.UID) + "/" + *l.Spec.HolderIdentity + "/" + fresh()
	term, cancel := context.WithCancelCause(ctx)
	w.ctx, w.stop = term, func() { cancel(errSync) }
	defer cancel(nil)
	w.mu.Unlock()
	slog.Info("Writer Lease acquired")
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-w.ctx.Done():
			w.metrics.endTerm(false)
			slog.Info("Writer term ended")
			w.mu.Lock()
			last := w.lease
			idle := w.active == 0
			w.mu.Unlock()
			if context.Cause(term) == errSync || !idle {
				return errSync
			}
			end, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if w.Writer.Delete(end, &last, client.Preconditions{UID: &last.UID, ResourceVersion: &last.ResourceVersion}) != nil {
				return errSync
			}
			return nil
		case <-tick.C:
			w.verify(w.ctx, true)
		}
	}
}

// The signal closes admission synchronously, even before the drain callback
// runs. Keep check independent: admitted work must still verify each send.
func (w *writer) accepting() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.acceptingLocked()
}

func (w *writer) acceptingLocked() bool {
	select {
	case <-w.shutdown:
		return false
	default:
		return w.ctx != nil && w.ctx.Err() == nil
	}
}

func (w *writer) drain(run context.Context) {
	timer := time.NewTimer(drainTimeout)
	defer timer.Stop()
	w.mu.Lock()
	if w.active == 0 {
		w.mu.Unlock()
		return
	}
	// No further enter can succeed once shutdown is closed.
	w.drained = make(chan struct{})
	drained, term, stop := w.drained, w.ctx, w.stop
	w.mu.Unlock()
	select {
	case <-run.Done():
	case <-term.Done():
	case <-drained:
	case <-timer.C:
		stop()
		slog.Warn("Writer drain timed out; outstanding operations require verification")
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
	stale := func() bool { return time.Since(w.renewed) > writerFreshness }
	if stale() || w.Reader.Get(probe, w.key, &l) != nil || stale() ||
		l.UID != w.lease.UID || l.ResourceVersion != w.lease.ResourceVersion ||
		!heldLease(&l, *w.lease.Spec.HolderIdentity) {
		if ctx.Err() == nil && w.ctx.Err() == nil {
			w.metrics.endTerm(true)
			w.stop()
			slog.Warn("Writer Lease verification failed")
		}
		return false
	}
	if renew {
		now := meta.NowMicro()
		l.Spec.RenewTime = &now
		if w.Writer.Update(probe, &l) != nil || probe.Err() != nil || stale() ||
			l.UID != w.lease.UID || !heldLease(&l, *w.lease.Spec.HolderIdentity) {
			if ctx.Err() == nil && w.ctx.Err() == nil {
				w.metrics.endTerm(true)
				w.stop()
				slog.Warn("Writer Lease renewal failed")
			}
			return false
		}
		w.lease = l
		w.renewedNow()
	}
	return w.ctx.Err() == nil && ctx.Err() == nil
}
func (w *writer) enter(ctx context.Context) (context.Context, func(), error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if ctx.Err() != nil || !w.acceptingLocked() {
		return nil, nil, errSync
	}
	c, cancel := context.WithCancel(w.ctx)
	detach := context.AfterFunc(ctx, cancel)
	w.active++
	return c, func() {
		detach()
		cancel()
		w.mu.Lock()
		defer w.mu.Unlock()
		w.active--
		if w.active == 0 && w.drained != nil {
			close(w.drained)
		}
	}, nil
}
