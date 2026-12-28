package controller

import (
	"bytes"
	"context"
	"crypto/sha256"
	"strings"
	"testing"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/mapping"
	coord "k8s.io/api/coordination/v1"
	core "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func sourceFixture(t *testing.T) (*cycle, mapping.Request, *record, string) {
	t.Helper()
	c, q, r := firewallCycle(t)
	v := q.Choices[0].Options[0]
	id := v.Mapping.MappingID
	r.Entries[id] = &responsibility{Candidate: v, Base: "1", Version: "2", Policy: "p", Generation: 1, Service: target(q.App)}
	if err := c.persist(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	return c, q, r, id
}

func TestRememberDeclarationSource(t *testing.T) {
	ctx := t.Context()
	c, q, r, id := sourceFixture(t)
	holder := "writer"
	lease := coord.Lease{ObjectMeta: meta.ObjectMeta{Name: "lease", Namespace: "default", UID: "uid"}, Spec: coord.LeaseSpec{HolderIdentity: &holder}}
	if err := c.Writer.Create(ctx, &lease); err != nil {
		t.Fatal(err)
	}
	c.writer = &writer{Store: c.Store, ctx: ctx, key: client.ObjectKeyFromObject(&lease), lease: lease, renewed: time.Now(), stop: func() {}}

	// No core update is needed for a legacy backfill or an unambiguous rename.
	initial := r.secret.Data["journal"]
	save := func() {
		t.Helper()
		q.Resolve()
		c.input.Requests[0] = q
		rv := r.secret.ResourceVersion
		if err := c.local(ctx); err != nil || r.secret.ResourceVersion != rv || r.sources[id] != q.Choices[0].Source {
			t.Fatal("local cleanup persisted a display-only change or failed to stage it", err)
		}
		c.saveSources(ctx)
		var got core.Secret
		if err := c.Reader.Get(ctx, client.ObjectKeyFromObject(r.secret), &got); err != nil {
			t.Fatal(err)
		}
		if got.ResourceVersion == rv || len(got.Data) != 2 || !bytes.Equal(got.Data["journal"], initial) {
			t.Fatal("refresh missed the hint or changed the core data")
		}
		var err error
		r, err = decode(&got)
		if err != nil || r.sources[id] != q.Choices[0].Source || r.Entries[id].Version != "2" {
			t.Fatal("display hint failed recovery", err)
		}
		c.db[r.AppUID] = r
	}
	q.App.Spec.Mappings[0].Name = "original"
	save()
	copyGroup := q.App.Spec.Mappings[0]
	copyGroup.Name = "copy"
	q.App.Spec.Mappings = append([]api.MappingGroup{copyGroup}, q.App.Spec.Mappings...)
	q.Resolve()
	r.rememberSources(q)
	c.input.Requests[0], c.input.Old = q, c.db.Prior("edge")
	if p := c.input.Plans(); p[1].Reason != "Duplicate" || p[2].Reason != "Existing" || p[2].Mapping.MappingID != id {
		t.Fatal("prepended duplicate took over a recovered declaration")
	}
	q.App.Spec.Mappings = q.App.Spec.Mappings[:1]
	save()
}

func TestOptionalDeclarationSources(t *testing.T) {
	c, q, r, id := sourceFixture(t)
	r.rememberSources(q)
	if err := c.persist(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	raw := r.secret.Annotations[sourceAnnotation]
	if raw == "" || bytes.Contains(r.secret.Data["journal"], []byte(`"Source"`)) {
		t.Fatal("display hint missing or included in core data")
	}
	for _, bad := range []string{"", "{", strings.Repeat("x", maxSourceBytes+1),
		strings.Replace(raw, `"version":1`, `"version":2`, 1),
		strings.Replace(raw, id, "obsolete", 1),
		strings.Replace(raw, q.Choices[0].Source, "broken", 1)} {
		s := r.secret.DeepCopy()
		s.Annotations[sourceAnnotation] = bad
		got, err := decode(s)
		if err != nil || len(got.sources) != 0 || got.Entries[id].Candidate != r.Entries[id].Candidate || !fits(q.App, got, 1) {
			t.Fatal("bad metadata changed recovery or capacity", err)
		}
	}
	// Count all other metadata, evicting only our own optional annotation.
	r.secret.Annotations[sourceAnnotation] = strings.Repeat("x", 1500<<10)
	if !fits(q.App, r, 1) || len(r.secret.Annotations[sourceAnnotation]) != 1500<<10 {
		t.Fatal("capacity check charged a disposable hint or modified the snapshot")
	}
	r.secret.Annotations["other"] = strings.Repeat("x", 1500<<10)
	r.attachSources(r.secret)
	if fits(q.App, r, 1) || r.secret.Annotations[sourceAnnotation] != "" {
		t.Fatal("ignored core metadata or retained an overweight hint")
	}
}

func TestLegacySourceCodec(t *testing.T) {
	c, q, r, id := sourceFixture(t)
	source := q.Choices[0].Source
	for _, format := range []int{1, 2} {
		r.Format = format
		data, err := encode(r.journal)
		if err != nil {
			t.Fatal(err)
		}
		withField := func(field string) *core.Secret {
			s := r.secret.DeepCopy()
			b := bytes.Replace(data["journal"], []byte(`"Group":"public"`), []byte(`"Group":"public",`+field), 1)
			sum := sha256.Sum256(b)
			s.Data = map[string][]byte{"journal": b, "checksum": sum[:]}
			return s
		}
		for _, field := range []string{`"FutureCandidateField":1`, `"Source":42`, `"Source":"a","Source":"b"`, `"WaitingRenewal":true`} {
			if _, err := decode(withField(field)); err == nil {
				t.Fatal("invalid core entry accepted", field)
			}
		}
		legacy := withField(`"Source":"` + source + `"`)
		if err := c.Writer.Update(t.Context(), legacy); err != nil {
			t.Fatal(err)
		}
		r, err = decode(legacy)
		if err != nil || r.sources[id] != source {
			t.Fatal("legacy attribution lost", err)
		}
		rv := legacy.ResourceVersion
		if err := c.changedRecord(t.Context(), r); err != nil || r.secret.ResourceVersion != rv {
			t.Fatal("legacy source alone dirtied the journal", err)
		}
		r.Entries[id].Cleaning = true
		if err := c.changedRecord(t.Context(), r); err != nil || bytes.Contains(r.secret.Data["journal"], []byte(`"Source"`)) {
			t.Fatal("core change failed to migrate the hint", err)
		}
		r, err = decode(r.secret)
		if err != nil || r.sources[id] != source || !r.Entries[id].Cleaning {
			t.Fatal("migration lost cleanup or attribution", err)
		}
		r.Entries[id].Cleaning = false
		delete(r.secret.Annotations, sourceAnnotation)
	}
}

type sourceRejectingWriter struct {
	client.Writer
	rejection error
	calls     int
}

func (w *sourceRejectingWriter) Update(ctx context.Context, o client.Object, opts ...client.UpdateOption) error {
	w.calls++
	if o.GetAnnotations()[sourceAnnotation] != "" {
		return w.rejection
	}
	return w.Writer.Update(ctx, o, opts...)
}

func TestHintWriteRejection(t *testing.T) {
	for _, tc := range []struct {
		name      string
		rejection error
		retry     bool
	}{
		{"400", apierrors.NewBadRequest("optional annotation"), true},
		{"413", apierrors.NewRequestEntityTooLargeError("optional annotation"), true},
		{"timeout", context.DeadlineExceeded, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, q, r, id := sourceFixture(t)
			r.rememberSources(q)
			r.Entries[id].Cleaning = true
			uid, rv := r.secret.UID, r.secret.ResourceVersion
			w := &sourceRejectingWriter{Writer: c.Writer, rejection: tc.rejection}
			c.Writer = w
			err := c.persist(t.Context(), r)
			if !tc.retry {
				if err == nil || w.calls != 1 {
					t.Fatal("uncertain journal write was retried or accepted")
				}
				return
			}
			if err != nil || w.calls != 2 {
				t.Fatal("optional metadata blocked cleanup", err)
			}
			var live core.Secret
			if err := c.Reader.Get(t.Context(), client.ObjectKeyFromObject(r.secret), &live); err != nil {
				t.Fatal(err)
			}
			got, err := decode(&live)
			if err != nil || live.UID != uid || live.ResourceVersion == rv || !got.Entries[id].Cleaning || live.Annotations[sourceAnnotation] != "" {
				t.Fatal("core write without display metadata lost cleanup", err)
			}
		})
	}
}
