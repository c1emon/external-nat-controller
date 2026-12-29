package cli

import (
	"bytes"
	"context"
	"errors"
	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"io"
	auth "k8s.io/api/authorization/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"strings"
	"testing"
	"time"
)

func TestOptions(t *testing.T) {
	for _, args := range []string{
		"gateway confirm-cleanup edge --entry a", "mapping freeze edge", "mapping list -A -n test", "gateway list --expand",
		"mapping describe web --yes", "gateway freeze edge --group a --group b", "gateway freeze edge --group a --firewall",
		"gateway freeze edge --yes", "gateway freeze edge --incident-id a --yes", "gateway resume edge --yes",
		"gateway resume edge --incident-id a --incident-id b --yes", "gateway retire edge --confirmation-id a --yes",
		"gateway freeze edge --confirmation-id a", "action list --timeout 1s", "claim list --requester invalid",
		"mapping confirm-cleanup web --entry a --yes", "mapping confirm-cleanup web --incident-id a=b",
		"gateway freeze edge --firewall=false", "gateway freeze edge --context a --context b",
	} {
		if _, err := parse(strings.Fields(args)); err == nil {
			t.Errorf("accepted %s", args)
		}
	}
	for _, args := range []string{"mapping list -A --expand -oyaml", "mapping describe web -n apps", "gateway freeze edge --firewall", "mapping confirm-cleanup web --incident-id a=b --incident-id c=d --yes", "gateway confirm-isolation edge --yes --incident-id abc --wait=false", "claim list --requester system:serviceaccount:nat:agent"} {
		if _, err := parse(strings.Fields(args)); err != nil {
			t.Errorf("rejected %s: %v", args, err)
		}
	}
	if err := (Runner{}).Run(t.Context(), []string{"gateway", "freeze", "edge"}, strings.NewReader("yes\n"), io.Discard, io.Discard, false); err == nil || !strings.Contains(err.Error(), "非交互") {
		t.Fatal("accepted a piped confirmation")
	}
}

type operationClient struct {
	client.Client
	reads, posts          int
	stale, lost, replaced bool
	created               *api.NATGatewayAction
	result                string
}

func (c *operationClient) Create(_ context.Context, obj client.Object, _ ...client.CreateOption) error {
	if r, ok := obj.(*auth.SelfSubjectAccessReview); ok {
		r.Status.Allowed = true
		return nil
	}
	c.posts++
	a := obj.(*api.NATGatewayAction)
	a.UID = "first"
	c.created = a.DeepCopy()
	if c.lost {
		return errors.New("sensitive transport error")
	}
	return nil
}
func (c *operationClient) Get(_ context.Context, _ client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
	if g, ok := obj.(*api.NATGateway); ok {
		c.reads++
		*g = *actionGatewayFixture()
		if c.stale && c.reads > 1 {
			g.Status.FreezeControls[0].ConfirmationID = "new"
		}
		return nil
	}
	a := obj.(*api.NATGatewayAction)
	*a = *c.created
	if c.replaced {
		a.UID = "other"
	}
	now := meta.Now()
	a.Status = api.NATGatewayActionStatus{Phase: "Completed", FinishedAt: &now, Result: c.result, Entries: []api.ActionEntry{{Result: "Failed", Reason: "StaleIncident"}}}
	return nil
}
func TestSubmission(t *testing.T) {
	for _, tc := range []struct {
		name, answer, result string
		posts                int
		ok                   bool
	}{
		{"cancel", "no\n", "", 0, false}, {"changed", "yes\n", "", 0, false}, {"lost", "yes\n", "", 1, false},
		{"replaced", "yes\n", "Succeeded", 1, false}, {"partial", "yes\n", "PartialSuccess", 1, false},
		{"failure", "yes\n", "Failed", 1, false}, {"success", "yes\n", "Succeeded", 1, true}, {"async", "yes\n", "", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &operationClient{stale: tc.name == "changed", lost: tc.name == "lost", replaced: tc.name == "replaced", result: tc.result}
			o, err := parse([]string{"gateway", "freeze", "edge"})
			if err != nil {
				t.Fatal(err)
			}
			o.wait = tc.name != "async"
			var out, stderr bytes.Buffer
			err = diagnostic(Runner{}.submit(t.Context(), c, o, strings.NewReader(tc.answer), &out, &stderr))
			if c.posts != tc.posts || (err == nil) != tc.ok || strings.Contains(stderr.String(), "private") {
				t.Fatal("incorrect submission", c.posts, err)
			}
			if c.lost || c.replaced {
				if !strings.Contains(err.Error(), c.created.Name) || strings.Contains(err.Error(), "sensitive") {
					t.Fatal("missing trace or disclosure")
				}
			}
			if !o.wait && out.String() != c.created.Name+"\n" {
				t.Fatal("expected name only")
			}
			if tc.name == "partial" && !strings.Contains(out.String(), "StaleIncident") {
				t.Fatal("missing failed entry")
			}
		})
	}
}
func TestInterruptConfirmation(t *testing.T) {
	r, w := io.Pipe()
	defer w.Close()
	defer r.Close()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan bool, 1)
	go func() { done <- confirm(ctx, r) }()
	cancel()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("accepted cancelled input")
		}
	case <-time.After(time.Second):
		t.Fatal("blocked after cancel")
	}
}
