package controller

import (
	"context"
	coord "k8s.io/api/coordination/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"strings"
	"sync"
	"time"
)

// Single writer only. A stale holder requires independent fencing, never
// take over merely because wall time elapsed.
type writer struct {
	*Store
	mu     sync.Mutex
	active sync.WaitGroup
	ctx    context.Context
	stop   context.CancelFunc
	term   string
	rv     string
	key    client.ObjectKey
}

func (w *writer) Start(ctx context.Context) error {
	key := client.ObjectKey{Namespace: w.Namespace, Name: "external-nat-writer"}
	holder := fresh()
	l := coord.Lease{ObjectMeta: meta.ObjectMeta{Name: key.Name, Namespace: key.Namespace}, Spec: coord.LeaseSpec{HolderIdentity: &holder}}
	if w.Writer.Create(ctx, &l) != nil || l.UID == "" {
		return errSync
	}
	w.mu.Lock()
	w.key = key
	w.rv = l.ResourceVersion
	w.term = string(l.UID) + "/" + holder + "/" + fresh()
	w.ctx, w.stop = context.WithCancel(ctx)
	w.mu.Unlock()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-w.ctx.Done():
			w.mu.Lock()
			w.stop()
			w.mu.Unlock()
			w.active.Wait()
			if ctx.Err() == nil {
				return errSync
			}
			end, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = w.Writer.Delete(end, &l, client.Preconditions{UID: &l.UID, ResourceVersion: &l.ResourceVersion})
			return nil
		case <-tick.C:
			w.check(w.ctx)
		}
	}
}
func (w *writer) check(ctx context.Context) bool {
	var l coord.Lease
	if w.ctx.Err() != nil || ctx.Err() != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if w.Reader.Get(ctx, w.key, &l) != nil || l.ResourceVersion != w.rv || l.DeletionTimestamp != nil || l.Spec.HolderIdentity == nil || !strings.HasPrefix(w.term, string(l.UID)+"/"+*l.Spec.HolderIdentity+"/") {
		w.stop()
		return false
	}
	return w.ctx.Err() == nil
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
