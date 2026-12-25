package mapping

import "external-nat.clemon.icu/controller/internal/gateway"

type Facts struct {
	Failed, WriteRetry bool
	Capabilities       gateway.Capabilities
	Status             gateway.Status
	Observation        gateway.Observation
	Decisions          map[string]string
	Revision, Reason   string
	Available          map[string]bool
}
