package mapping

import "external-nat.clemon.icu/controller/internal/gateway"

type Facts struct {
	InvalidatedRead    bool
	Additional         *gateway.Observation
	Failed, WriteRetry bool
	Capabilities       gateway.Capabilities
	Status             gateway.Status
	Observation        gateway.Observation
	Decisions          map[string]string
	Revision, Reason   string
	Available          map[string]bool
}

// CompleteCoverage applies the same reason-code boundary as Inspect.
func CompleteCoverage(c gateway.Coverage) bool {
	return c.Declarations && c.Runtime && c.Risks && !unknownCoverage(c)
}
