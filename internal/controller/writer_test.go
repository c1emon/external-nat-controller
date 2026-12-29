package controller

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	coord "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

type leaseClient struct {
	client.Client
	released   bool
	failDelete bool
}

func (c *leaseClient) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	obj.SetUID("lease")
	return c.Client.Create(ctx, obj, opts...)
}

func (c *leaseClient) Delete(ctx context.Context, obj client.Object, opts ...client.DeleteOption) error {
	p := (&client.DeleteOptions{}).ApplyOptions(opts).Preconditions
	if p == nil || p.UID == nil || *p.UID != obj.GetUID() || p.ResourceVersion == nil || *p.ResourceVersion != obj.GetResourceVersion() {
		return errSync
	}
	if c.failDelete {
		return errSync
	}
	c.released = true
	return c.Client.Delete(ctx, obj, opts...)
}

type leaseManager struct {
	ctrl.Manager
	w *writer
}

func (m leaseManager) Start(ctx context.Context) error {
	// Simulate the manager consuming a runnable error during shutdown.
	_ = m.w.Start(ctx)
	return nil
}

func runWriter(t *testing.T, c *leaseClient) (*writer, context.CancelFunc, <-chan error) {
	w := &writer{Store: &Store{Namespace: "default", Reader: c, Writer: c}, metrics: newTelemetry()}
	m := &runtimeManager{Manager: leaseManager{w: w}, writer: w}
	ctx, cancel := context.WithCancel(t.Context())
	exit := make(chan error, 1)
	go func() { exit <- Run(ctx, m) }()
	synctest.Wait()
	return w, cancel, exit
}

func TestWriterDrain(t *testing.T) {
	for _, mode := range []string{"completed", "lost", "timeout", "delete failed"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := &leaseClient{Client: fake.NewClientBuilder().Build(), failDelete: mode == "delete failed"}
				w, shutdown, exit := runWriter(t, c)
				ctx, done, err := w.enter(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				shutdown()
				if w.accepting() {
					t.Fatal("new round admitted")
				}
				if _, _, err := w.enter(t.Context()); err == nil {
					t.Fatal("new reconcile admitted")
				}
				time.Sleep(10 * time.Second)
				synctest.Wait()
				if !w.check(ctx) || c.released {
					t.Fatal("lost term during drain")
				}
				var lease coord.Lease
				if err := c.Get(t.Context(), w.key, &lease); err != nil {
					t.Fatal(err)
				}
				switch mode {
				case "completed":
					done()
					if err := <-exit; err != nil || !c.released || !apierrors.IsNotFound(c.Get(t.Context(), w.key, &lease)) {
						t.Fatal("conditional release failed", err)
					}
					return
				case "lost":
					if err := c.Update(t.Context(), &lease); err != nil {
						t.Fatal(err)
					}
					if w.check(ctx) || ctx.Err() == nil {
						t.Fatal("changed lease did not cancel term")
					}
				case "delete failed":
					done()
				case "timeout":
					time.Sleep(drainTimeout - 10*time.Second)
					synctest.Wait()
					if ctx.Err() == nil {
						t.Fatal("drain exceeded deadline")
					}
				}
				if err := <-exit; err == nil || c.released || c.Get(t.Context(), w.key, &lease) != nil {
					t.Fatal("unsafe release or clean exit")
				}
				families, err := w.metrics.registry.Gather()
				if err != nil {
					t.Fatal(err)
				}
				for _, f := range families {
					if f.GetName() == "external_nat_writer_renew_failures_total" && f.Metric[0].GetCounter().GetValue() != stateFlag(mode == "lost") {
						t.Fatal("only a failed Lease verification counts as a renewal failure")
					}
				}
				if mode != "delete failed" {
					done()
				}
			})
		})
	}
}

func TestWriterStandby(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &leaseClient{Client: fake.NewClientBuilder().Build()}
		a, shutdown, exit := runWriter(t, c)
		b, stop, other := runWriter(t, c)
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if !a.accepting() || b.accepting() {
			t.Fatal("expected one writer")
		}
		stop()
		if err := <-other; err != nil || c.released || !a.check(t.Context()) {
			t.Fatal("standby affected primary", err)
		}
		shutdown()
		if err := <-exit; err != nil || !c.released {
			t.Fatal("primary failed to release", err)
		}
	})
}

func TestWriterHandoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &leaseClient{Client: fake.NewClientBuilder().Build()}
		a, shutdown, exit := runWriter(t, c)
		b, stop, other := runWriter(t, c)
		current, done, err := a.enter(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		shutdown()
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if b.accepting() || !a.check(current) {
			t.Fatal("standby took over during drain")
		}
		done()
		if err := <-exit; err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if !b.accepting() || !b.check(t.Context()) || a.term == b.term || a.check(t.Context()) {
			t.Fatal("expected a fresh, exclusive term")
		}
		stop()
		if err := <-other; err != nil {
			t.Fatal(err)
		}
	})
}

type slowLeaseReader struct{ client.Reader }

func (r slowLeaseReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	time.Sleep(500 * time.Millisecond)
	return r.Reader.Get(ctx, key, obj, opts...)
}

func TestWriterStaleAfterGet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &leaseClient{Client: fake.NewClientBuilder().Build()}
		w, shutdown, exit := runWriter(t, c)
		defer shutdown()
		w.mu.Lock()
		w.renewed = time.Now().Add(-4750 * time.Millisecond)
		w.Reader = slowLeaseReader{c}
		w.mu.Unlock()
		if w.check(t.Context()) || w.accepting() {
			t.Fatal("allowed send after freshness window closed during GET")
		}
		if err := <-exit; err == nil || c.released {
			t.Fatal("stale writer exited cleanly or released")
		}
	})
}

type blockedLeaseReader struct {
	client.Reader
	calls int
}

func (r *blockedLeaseReader) Get(ctx context.Context, _ client.ObjectKey, _ client.Object, _ ...client.GetOption) error {
	r.calls++
	<-ctx.Done()
	return ctx.Err()
}

func TestWriterElectionTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := new(blockedLeaseReader)
		w := &writer{Store: &Store{Reader: r}}
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		if _, err := w.elect(ctx, client.ObjectKey{}); err != context.DeadlineExceeded || r.calls != 2 {
			t.Fatal(err, r.calls)
		}
	})
	if electionFailure(nil, true, nil) != "IncompatibleLease" ||
		electionFailure(apierrors.NewUnauthorized("hidden"), false, nil) != "AccessDenied" ||
		electionFailure(nil, false, nil) != "" {
		t.Fatal("election failure classification")
	}
}

type changedLeaseResponse struct{ client.Writer }

func (r changedLeaseResponse) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	if err := r.Writer.Create(ctx, obj, opts...); err != nil {
		return err
	}
	*obj.(*coord.Lease).Spec.HolderIdentity = "unexpected"
	return nil
}

func (r changedLeaseResponse) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	if err := r.Writer.Update(ctx, obj, opts...); err != nil {
		return err
	}
	*obj.(*coord.Lease).Spec.LeaseDurationSeconds = 1
	return nil
}

func TestWriterRejectsChangedLeaseResponse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &leaseClient{Client: fake.NewClientBuilder().Build()}
		w := &writer{Store: &Store{Reader: c, Writer: changedLeaseResponse{c}}}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := w.elect(ctx, client.ObjectKey{Namespace: "default", Name: "other"}); err != context.DeadlineExceeded {
			t.Fatal("accepted changed acquisition", err)
		}

		w, stop, exit := runWriter(t, c)
		defer stop()
		w.mu.Lock()
		w.Writer = changedLeaseResponse{c}
		w.mu.Unlock()
		if w.verify(t.Context(), true) || w.accepting() {
			t.Fatal("accepted changed renewal")
		}
		if err := <-exit; err == nil || c.released {
			t.Fatal("changed renewal exited cleanly or released")
		}
	})
}
