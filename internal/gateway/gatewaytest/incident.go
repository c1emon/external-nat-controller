package gatewaytest

import g "external-nat.clemon.icu/controller/internal/gateway"

func (d *Device) Incident(id string, dropResume bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.incidents = append(d.incidents, g.Incident{EventID: id, Reason: "PortViolation"})
	d.dropResume = dropResume
	d.next()
}
func (d *Device) protection() g.Protection {
	return g.Protection{Complete: true, EmergencyDisabled: ptr(false), Retiring: ptr(false), Incidents: d.incidents}
}
