package v1alpha1

import "k8s.io/apimachinery/pkg/util/intstr"

// +kubebuilder:validation:MinLength=1
type Name string

// +kubebuilder:validation:MaxLength=63
// +kubebuilder:validation:Pattern="^[a-z0-9]([-a-z0-9]*[a-z0-9])?$"
type GroupName string

// +kubebuilder:validation:Enum=IPv4;IPv6
type Family string

// +kubebuilder:validation:Enum=TCP;UDP
type Protocol string

// +kubebuilder:pruning:PreserveUnknownFields
type ServiceReference struct {
	Name      Name `json:"name"`
	Namespace Name `json:"namespace,omitempty"`
}

// +kubebuilder:validation:XValidation:rule="self.serviceRef == oldSelf.serviceRef && self.gateway == oldSelf.gateway",message="references are immutable"
// +kubebuilder:pruning:PreserveUnknownFields
type NATMappingSpec struct {
	ServiceRef ServiceReference `json:"serviceRef"`
	Gateway    Name             `json:"gateway"`
	// +kubebuilder:validation:MinItems=1
	Mappings []MappingGroup `json:"mappings"`
}

// +kubebuilder:validation:XValidation:rule="!(has(self.families) && has(self.ips))",message="choose families or ips"
// +kubebuilder:pruning:PreserveUnknownFields
type MappingGroup struct {
	Name GroupName `json:"name,omitempty"`
	// +nullable
	// +kubebuilder:validation:MinItems=1
	Families []Family `json:"families,omitempty"`
	// +nullable
	// +kubebuilder:validation:MinItems=1
	IPs []Name `json:"ips,omitempty"`
	// +nullable
	// +kubebuilder:validation:MinItems=1
	Protocols []Protocol `json:"protocols,omitempty"`
	// +nullable
	ServicePorts *intstr.IntOrString `json:"servicePorts,omitempty"`
	// +nullable
	ExternalPorts *intstr.IntOrString `json:"externalPorts,omitempty"`
	// +nullable
	ExternalIPGroupRefs *GroupRefs `json:"externalIPGroupRefs,omitempty"`
}

// +kubebuilder:pruning:PreserveUnknownFields
type GroupRefs struct {
	// +nullable
	IPv4 *GroupName `json:"ipv4,omitempty"`
	// +nullable
	IPv6 *GroupName `json:"ipv6,omitempty"`
}

// +kubebuilder:pruning:PreserveUnknownFields
type NATGatewaySpec struct {
	// +kubebuilder:validation:Enum=OPNsense;OpenWrt
	Provider string `json:"provider"`
	Host     Name   `json:"host"`
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	Port             *int32            `json:"port,omitempty"`
	SourceIP         Name              `json:"sourceIP,omitempty"`
	TLSServerName    Name              `json:"tlsServerName,omitempty"`
	CredentialsRef   Name              `json:"credentialsRef"`
	CARef            Name              `json:"caRef,omitempty"`
	Timeouts         *Timeouts         `json:"timeouts,omitempty"`
	CheckInterval    Name              `json:"checkInterval,omitempty"`
	Interface        Name              `json:"interface"`
	ExternalIPGroups []ExternalIPGroup `json:"externalIPGroups,omitempty"`
	Policies         []Policy          `json:"policies,omitempty"`
	IPv6             *IPv6Config       `json:"ipv6,omitempty"`
}

// +kubebuilder:pruning:PreserveUnknownFields
type Timeouts struct {
	Read  Name `json:"read,omitempty"`
	Write Name `json:"write,omitempty"`
}

// +kubebuilder:validation:XValidation:rule="has(self.mode) && self.mode == 'Dynamic' ? !has(self.addresses) : has(self.addresses) && !has(self.interface)",message="static requires addresses and default interface, dynamic forbids addresses"
// +kubebuilder:pruning:PreserveUnknownFields
type ExternalIPGroup struct {
	Name   GroupName `json:"name"`
	Family Family    `json:"family"`
	// +kubebuilder:validation:Enum=Static;Dynamic
	Mode    string `json:"mode,omitempty"`
	Default bool   `json:"default,omitempty"`
	// +kubebuilder:validation:MinItems=1
	Addresses []Name `json:"addresses,omitempty"`
	Interface Name   `json:"interface,omitempty"`
}

// +kubebuilder:pruning:PreserveUnknownFields
type Policy struct {
	AllowedNamespaces []Name `json:"allowedNamespaces,omitempty"`
	// +kubebuilder:validation:items:Enum=DNAT;Firewall;"*"
	AllowedModes []string `json:"allowedModes,omitempty"`
	// +kubebuilder:validation:items:MaxLength=63
	// +kubebuilder:validation:items:Pattern="^([*]|[a-z0-9]([-a-z0-9]*[a-z0-9])?)$"
	AllowedExternalIPGroups []string `json:"allowedExternalIPGroups,omitempty"`
	AllowedVIPCIDRs         []Name   `json:"allowedVIPCIDRs,omitempty"`
	// +kubebuilder:validation:items:Enum=TCP;UDP;"*"
	AllowedProtocols     []string             `json:"allowedProtocols,omitempty"`
	AllowedExternalPorts []intstr.IntOrString `json:"allowedExternalPorts,omitempty"`
	AllowedServicePorts  []intstr.IntOrString `json:"allowedServicePorts,omitempty"`
}

// +kubebuilder:pruning:PreserveUnknownFields
type IPv6Config struct {
	Rules []IPv6Rule `json:"rules"`
}

// +kubebuilder:pruning:PreserveUnknownFields
type IPv6Rule struct {
	// +kubebuilder:validation:MinItems=1
	CIDRs []Name `json:"cidrs"`
	// +kubebuilder:validation:Enum=DNAT;Firewall
	Mode string `json:"mode"`
}

// +kubebuilder:pruning:PreserveUnknownFields
type ObjectReference struct {
	Name      Name `json:"name"`
	Namespace Name `json:"namespace"`
	UID       Name `json:"uid"`
}

// +kubebuilder:validation:XValidation:rule="self.serviceRef == oldSelf.serviceRef && self.vip == oldSelf.vip && self.protocol == oldSelf.protocol && self.servicePort == oldSelf.servicePort",message="endpoint is immutable"
// +kubebuilder:validation:XValidation:rule="has(self.loadBalancerClass) == has(oldSelf.loadBalancerClass) && (!has(self.loadBalancerClass) || self.loadBalancerClass == oldSelf.loadBalancerClass)",message="class is immutable"
// +kubebuilder:validation:XValidation:rule="self.intent == oldSelf.intent || self.requestID != oldSelf.requestID",message="new intent requires new requestID"
// +kubebuilder:pruning:PreserveUnknownFields
type VIPReservationSpec struct {
	ServiceRef ObjectReference `json:"serviceRef"`
	VIP        Name            `json:"vip"`
	Protocol   Protocol        `json:"protocol"`
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	ServicePort       int32 `json:"servicePort"`
	LoadBalancerClass Name  `json:"loadBalancerClass,omitempty"`
	// +kubebuilder:validation:Enum=Reserve;Release
	Intent    string `json:"intent"`
	RequestID Name   `json:"requestID"`
}

// +kubebuilder:validation:MinLength=1
// +kubebuilder:validation:MaxLength=128
// +kubebuilder:validation:Pattern="^[^*]+$"
// +kubebuilder:validation:XValidation:rule="size(bytes(self)) <= 128",message="ID exceeds 128 bytes"
type ActionID string

// +kubebuilder:pruning:PreserveUnknownFields
type CleanupEntry struct {
	EntryID    ActionID `json:"entryID"`
	IncidentID ActionID `json:"incidentID"`
}

// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="action is immutable"
// +kubebuilder:validation:XValidation:rule="has(self.confirmationID) == (self.action in ['ConfirmCapabilities','Freeze','Unfreeze']) && has(self.incidentID) == (self.action in ['Retire','Resume','ConfirmIsolation'])",message="wrong confirmation or incident"
// +kubebuilder:validation:XValidation:rule="has(self.entries) == (self.action == 'ConfirmMappingCleanup') && has(self.mappingRef) == has(self.entries)",message="cleanup requires entries and mappingRef"
// +kubebuilder:validation:XValidation:rule="(!has(self.group) && !has(self.firewall)) || (self.action in ['Freeze','Unfreeze'] && !(has(self.group) && has(self.firewall)))",message="invalid freeze scope"
// +kubebuilder:pruning:PreserveUnknownFields
type NATGatewayActionSpec struct {
	Gateway Name `json:"gateway"`
	// +kubebuilder:validation:Enum=ConfirmCapabilities;Freeze;Unfreeze;Resume;Retire;ConfirmIsolation;ConfirmMappingCleanup
	Action         string   `json:"action"`
	ConfirmationID ActionID `json:"confirmationID,omitempty"`
	IncidentID     ActionID `json:"incidentID,omitempty"`
	// +nullable
	Group *GroupName `json:"group,omitempty"`
	// +nullable
	// +kubebuilder:validation:Enum=true
	Firewall   *bool            `json:"firewall,omitempty"`
	MappingRef *ObjectReference `json:"mappingRef,omitempty"`
	// +listType=map
	// +listMapKey=entryID
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=256
	Entries []CleanupEntry `json:"entries,omitempty"`
}
