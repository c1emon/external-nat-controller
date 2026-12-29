package controller

import (
	"context"
	"errors"
	"log/slog"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	"external-nat.clemon.icu/controller/internal/mapping"
)

// Diagnostics are local to a single probe and never feed back into planning.
type probeDiagnostic struct {
	observedAt     time.Time
	stage, failure string
	revision       *string
	httpStatus     int
}

func (d *probeDiagnostic) recordError(err error) {
	d.revision = nil
	var h *gateway.HTTPError
	switch {
	case errors.As(err, &h):
		d.httpStatus, d.revision = h.Status, h.Revision
		d.failure = "HTTP"
		// Device codes are arbitrary text, not safe log fields.
		switch h.Code {
		case "RevisionConflict", "EvidenceIncomplete":
			d.failure = h.Code
		}
	case errors.Is(err, context.DeadlineExceeded):
		d.failure = "Timeout"
	case errors.Is(err, context.Canceled):
		d.failure = "Canceled"
	case errors.Is(err, gateway.ErrTransport):
		d.failure = "Transport"
	case errors.Is(err, gateway.ErrProtocol):
		d.failure = "Protocol"
	case errors.Is(err, gateway.ErrBlocked):
		d.failure = "Blocked"
	case errors.Is(err, gateway.ErrConfig):
		d.failure = "Config"
	default:
		d.failure = "Unknown"
	}
}

func logRevision(v *string) string {
	if v == nil || len(*v) > 64 || !gateway.ValidVersion(*v) {
		return ""
	}
	return *v
}

func protectionState(p gateway.Protection) string {
	switch {
	case p.EmergencyDisabled != nil && *p.EmergencyDisabled:
		return "Disabled"
	case p.Retiring != nil && *p.Retiring:
		return "Retiring"
	case len(p.Incidents) != 0:
		return "Incident"
	case gatewayProtectionActive(p):
		return "Active"
	default:
		return "Unknown"
	}
}

func (e *Engine) reportProbe(log *slog.Logger, gw *api.NATGateway, d probeDiagnostic, f mapping.Facts) {
	switch f.Reason {
	case "GatewayUnknown", "ProtectionUnknown", "GatewayHealthUnknown", "GatewayHealthDegraded":
	default:
		e.probeFailures.Delete(gw.Name)
		return
	}
	o := &f.Observation
	if f.Additional != nil {
		// On a failed probe this is the cross-revision or repeat observation.
		o = f.Additional
	}
	health := f.Status.Health
	switch health {
	case "Ready", "Unknown", "Degraded":
	default:
		health = "Unavailable"
	}
	// Keep only the current failure category per gateway. A revision advancing
	// or an endpoint count changing each poll must not flood the log.
	status, observe := protectionState(f.Status.Protection), protectionState(o.Protection)
	key := struct {
		uid, stage, failure, health, status, observe string
		httpStatus                                   int
	}{string(gw.UID), d.stage, d.failure, health, status, observe, d.httpStatus}
	if last, ok := e.probeFailures.Swap(gw.Name, key); ok && last == key {
		return
	}

	fields := []any{"gateway", gw.Name, "reason", f.Reason, "stage", d.stage, "failure", d.failure,
		"expectedRevision", logRevision(f.Capabilities.Revision), "receivedRevision", logRevision(d.revision),
		"invalidatedRead", f.InvalidatedRead, "health", health, "statusProtection", status}
	if d.httpStatus != 0 {
		fields = append(fields, "httpStatus", d.httpStatus)
	}
	if o.Revision != nil || f.Additional != nil {
		var match, missing, mismatch, unknown int
		for _, m := range o.Mappings {
			for _, ep := range m.Endpoints {
				switch ep.Runtime.Result {
				case "Match":
					match++
				case "Missing":
					missing++
				case "Mismatch":
					mismatch++
				default:
					unknown++
				}
			}
		}
		fields = append(fields, "observeRevision", logRevision(o.Revision), "observeProtection", observe,
			"declarationsCovered", o.Coverage.Declarations, "runtimeCovered", o.Coverage.Runtime,
			"risksCovered", o.Coverage.Risks, "risks", len(o.Risks), "mappings", len(o.Mappings),
			"runtimeMatch", match, "runtimeMissing", missing, "runtimeMismatch", mismatch, "runtimeUnknown", unknown)
	}
	log.Warn("Gateway probe incomplete", fields...)
}
