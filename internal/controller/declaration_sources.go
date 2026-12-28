package controller

import (
	"context"
	"encoding/json/v2"
	"regexp"
	"time"

	"external-nat.clemon.icu/controller/internal/mapping"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/validation"
)

// Hints are disposable. They can only break a tie between declarations
// that still resolve to the same authorized identity.
const sourceAnnotation = "external-nat.clemon.icu/declaration-sources"
const maxSourceBytes = 64 << 10

type declarationSources struct {
	Version int               `json:"version"`
	Sources map[string]string `json:"sources"`
}

// Group names are optional DNS labels. Anonymous declarations still have
// the separator and the digest of the written selectors.
var validSource = regexp.MustCompile(`^([a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?)?/[0-9a-f]{64}$`)

func (r *record) loadSources() {
	if raw, ok := r.secret.Annotations[sourceAnnotation]; ok {
		// Prefer a later rename over an old inline hint, even before the
		// journal needs its next write. An unusable annotation grants no tie.
		r.sources = nil
		var hints declarationSources
		if len(raw) > maxSourceBytes || json.Unmarshal([]byte(raw), &hints, json.RejectUnknownMembers(true)) != nil || hints.Version != 1 {
			return
		}
		r.sources = hints.Sources
	}
	for id, source := range r.sources {
		if r.Entries[id] == nil || !validSource.MatchString(source) {
			delete(r.sources, id)
		}
	}
}

func (r *record) authorizedChoice(q mapping.Request, v *responsibility) (mapping.Choice, bool) {
	return q.AuthorizedChoice(v.Candidate, r.sources[v.Mapping.MappingID])
}

func (r *record) setSource(id, source string) {
	if source == "" {
		delete(r.sources, id)
		return
	}
	if r.sources == nil {
		r.sources = make(map[string]string)
	}
	r.sources[id] = source
}

// Backfill a legacy hint or follow a rename while attribution is unique.
// Staging a display change cannot dirty core data in local cleanup.
func (r *record) rememberSources(q mapping.Request) {
	if q.App == nil || q.App.DeletionTimestamp != nil || q.Reason != "" || len(r.Entries) == 0 {
		return
	}
	unique := make(map[string]string)
	for _, ch := range q.Choices {
		for _, o := range ch.Options {
			id := o.Mapping.MappingID
			if prior, ok := unique[id]; ok && prior != ch.Source {
				unique[id] = ""
			} else {
				unique[id] = ch.Source
			}
		}
	}
	for id, v := range r.Entries {
		if source := unique[id]; source != "" && !v.Cleaning {
			r.setSource(id, source)
		}
	}
}

// Start from the core Secret, then include hints only if both metadata and
// the full serialized object still have room. Never change the data keys.
func (r *record) attachSources(s *core.Secret) {
	delete(s.Annotations, sourceAnnotation)
	hints := declarationSources{Version: 1, Sources: make(map[string]string)}
	for id, source := range r.sources {
		if r.Entries[id] != nil {
			hints.Sources[id] = source
		}
	}
	if len(hints.Sources) == 0 {
		return
	}
	raw, err := json.Marshal(hints, json.Deterministic(true))
	if err != nil || len(raw) > maxSourceBytes {
		return
	}
	total := len(sourceAnnotation) + len(raw)
	for k, v := range s.Annotations {
		total += len(k) + len(v)
	}
	if total > validation.TotalAnnotationSizeLimitB {
		return
	}
	if s.Annotations == nil {
		s.Annotations = make(map[string]string)
	}
	s.Annotations[sourceAnnotation] = string(raw)
	if secretCapacity(s, 32768+len(r.Entries)*1536) != nil {
		delete(s.Annotations, sourceAnnotation)
	}
}

// A rename may not change the core journal. Only after all protected work
// and status writes, try to save the new attribution at the recovered UID
// and resource version. Never retry against a fresh snapshot.
func (c *cycle) saveSources(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	for _, q := range c.input.Requests {
		r := c.db[string(q.App.UID)]
		if r == nil || r.Gateway != c.batch.Name || !started(q.App, r) || q.Reason != "" {
			continue
		}
		s := r.secret.DeepCopy()
		r.attachSources(s)
		if s.Annotations[sourceAnnotation] == "" || s.Annotations[sourceAnnotation] == r.secret.Annotations[sourceAnnotation] {
			continue
		}
		if !c.writer.check(ctx) {
			return
		}
		_ = c.Writer.Update(ctx, s)
	}
}
