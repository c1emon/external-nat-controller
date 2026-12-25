package mapping

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"net/netip"
	"strconv"
	"strings"
	"unicode/utf8"

	"external-nat.clemon.icu/controller/internal/gateway"
)

// Owner contains verified identities, never presentation names. Empty Class
// denotes a Service known to use the default load balancer.
type Owner struct {
	MappingUID, GatewayUID, ServiceUID, Class, GroupID string
}

// Port parses one already expanded decimal port. Pairing belongs to admission.
func Port(value string) (uint16, error) {
	n, err := strconv.ParseUint(value, 10, 16)
	if err != nil || n == 0 {
		return 0, errors.New("invalid port")
	}
	return uint16(n), nil
}

func canonical(m gateway.Mapping) gateway.Mapping {
	m.Metadata = nil
	if a, err := netip.ParseAddr(m.TargetAddress); err == nil {
		m.TargetAddress = a.String()
	}
	if a, err := netip.ParseAddr(m.ExternalAddress); err == nil {
		m.ExternalAddress = a.String()
	}
	return m
}

// Identify hashes one normalized port pair. The array fixes field order
// independently of future changes to gateway JSON or metadata.
func Identify(owner Owner, m gateway.Mapping) (gateway.Mapping, error) {
	invalid := errors.New("incomplete mapping identity")
	if owner.MappingUID == "" || owner.GatewayUID == "" || owner.ServiceUID == "" || (m.Mode == "DNAT") != (owner.GroupID != "") {
		return gateway.Mapping{}, invalid
	}
	for _, s := range []string{owner.MappingUID, owner.GatewayUID, owner.ServiceUID, owner.GroupID, owner.Class} {
		if !utf8.ValidString(s) || strings.TrimSpace(s) != s {
			return gateway.Mapping{}, invalid
		}
	}
	m.MappingID = "pending"
	if !m.Valid() {
		return gateway.Mapping{}, invalid
	}
	meta := m.Metadata
	m = canonical(m)
	fields := []string{owner.MappingUID, owner.GatewayUID, owner.ServiceUID, owner.Class, owner.GroupID, m.Interface, m.Family, m.Mode, m.AddressType, m.Protocol, m.ExternalAddress, strconv.Itoa(int(m.ExternalPort)), m.TargetAddress, strconv.Itoa(int(m.TargetPort))}
	encoded, err := json.Marshal(fields)
	if err != nil {
		return gateway.Mapping{}, invalid
	}
	sum := sha256.Sum256(encoded)
	m.MappingID = hex.EncodeToString(sum[:])
	m.Metadata = meta
	return m, nil
}
