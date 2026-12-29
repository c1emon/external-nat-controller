package v1alpha1

import (
	"net"
	"net/netip"
	"strconv"
	"strings"
)

// Endpoint is the canonical management address for identity checks and operator confirmation.
func (s NATGatewaySpec) Endpoint() string {
	h := strings.ToLower(strings.TrimSuffix(string(s.Host), "."))
	if ip, e := netip.ParseAddr(h); e == nil {
		h = ip.Unmap().String()
	}
	port := 443
	if s.Port != nil {
		port = int(*s.Port)
	}
	return net.JoinHostPort(h, strconv.Itoa(port))
}

// ActionFits reserves space for the terminal status and per-entry results.
// Admission checks the actual encoded object even after CLI preflight.
func ActionFits(size, entries int) bool {
	return int64(size)+(32<<10)+int64(entries)*2048 <= 1<<20
}
