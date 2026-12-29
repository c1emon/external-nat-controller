// Package journal exposes only the read-only projection required by the operator CLI.
// The controller owns the on-disk schema, validation and all journal writes.
package journal

import (
	"context"

	api "external-nat.clemon.icu/controller/api/v1alpha1"

	"sigs.k8s.io/controller-runtime/pkg/client"
)

// RestrictedReview is the operator projection for a selected cleanup entry.
// Do not expose the journal, operation payloads, source annotations or metadata.
type RestrictedReview struct {
	api.CleanupReview
	Interface, Family, Mode, AddressType, Version, EndpointVersion string
	History                                                        []string
}

// ReadReviews checks the selected entries against the current mapping and gateway identities.
type ReadReviews func(ctx context.Context, reader client.Reader, ns string, a *api.NATMapping, g *api.NATGateway, selected map[api.ActionID]bool) (map[api.ActionID]RestrictedReview, error)
