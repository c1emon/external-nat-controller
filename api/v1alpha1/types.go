package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

var GroupVersion = schema.GroupVersion{Group: "external-nat.clemon.icu", Version: "v1alpha1"}

func AddToScheme(s *runtime.Scheme) error {
	s.AddKnownTypes(GroupVersion, &NATMapping{}, &NATMappingList{}, &NATGateway{}, &NATGatewayList{}, &NATGatewayAction{}, &NATGatewayActionList{}, &VIPReservation{}, &VIPReservationList{})
	metav1.AddToGroupVersion(s, GroupVersion)
	return nil
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Namespaced,path=natmappings
// +kubebuilder:subresource:status
type NATMapping struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              NATMappingSpec   `json:"spec"`
	Status            NATMappingStatus `json:"status,omitzero"`
}

type CleanupReview struct {
	CleanupEntry `json:",inline"`
	Address      string `json:"address"`
	Target       string `json:"target"`
	Port         int32  `json:"port"`
	TargetPort   int32  `json:"targetPort"`
}
type NATMappingStatus struct {
	// +kubebuilder:validation:MaxItems=4096
	CleanupReviews     []CleanupReview `json:"cleanupReviews,omitempty"`
	Mappings           []MappingResult `json:"mappings,omitempty"`
	Eligible           string          `json:"eligible,omitempty"`
	StartedUID         string          `json:"startedUID,omitempty"`
	StartBinding       string          `json:"startBinding,omitempty"`
	CompletedUID       string          `json:"completedUID,omitempty"`
	CompletedDeletion  string          `json:"completedDeletion,omitempty"`
	Reason             string          `json:"reason,omitempty"`
	Decisions          []Decision      `json:"decisions,omitempty"`
	ObservedGeneration int64           `json:"observedGeneration,omitempty"`
}

// +kubebuilder:object:root=true
type NATMappingList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []NATMapping `json:"items"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Cluster,path=natgateways
// +kubebuilder:subresource:status
type NATGateway struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              NATGatewaySpec   `json:"spec"`
	Status            NATGatewayStatus `json:"status,omitzero"`
}

type FreezeControl struct {
	Scope          string `json:"scope"`
	GroupID        string `json:"groupID,omitempty"`
	Action         string `json:"action"`
	ConfirmationID string `json:"confirmationID"`
}

type PauseIncident struct {
	Evidence  []string `json:"evidence,omitempty"`
	ID        string   `json:"id"`
	EventID   string   `json:"eventID,omitempty"`
	Reason    string   `json:"reason"`
	ActionUID string   `json:"actionUID,omitempty"`
	Expected  string   `json:"expected,omitempty"`
	Term      string   `json:"term,omitempty"`
}

type Isolation struct {
	ID          string   `json:"id"`
	Term        string   `json:"term"`
	Round       string   `json:"round"`
	Operations  []string `json:"operations"`
	ConfirmedBy string   `json:"confirmedBy,omitempty"`
}
type NATGatewayStatus struct {
	RetirementScope    []string           `json:"retirementScope,omitempty"`
	UnsafeEndpoints    []string           `json:"unsafeEndpoints,omitempty"`
	RetirementUID      string             `json:"retirementUID,omitempty"`
	RoundTerm          string             `json:"roundTerm,omitempty"`
	Isolation          *Isolation         `json:"isolation,omitempty"`
	Acknowledged       []string           `json:"acknowledged,omitempty"`
	Incidents          []PauseIncident    `json:"incidents,omitempty"`
	FreezeControls     []FreezeControl    `json:"freezeControls,omitempty"`
	ActionReceipt      string             `json:"actionReceipt,omitempty"`
	Conditions         []metav1.Condition `json:"conditions,omitempty"`
	Compatibility      string             `json:"compatibility,omitempty"`
	Revision           string             `json:"revision,omitempty"`
	GatewayUID         string             `json:"gatewayUID,omitempty"`
	Connection         string             `json:"connection,omitempty"`
	ExternalIPGroups   []GroupIdentity    `json:"externalIPGroups,omitempty"`
	ConfirmationID     string             `json:"confirmationID,omitempty"`
	ConfirmedBy        string             `json:"confirmedBy,omitempty"`
	PendingAction      string             `json:"pendingAction,omitempty"`
	Paused             bool               `json:"paused,omitempty"`
	Retiring           bool               `json:"retiring,omitempty"`
	DeviceRetiring     bool               `json:"deviceRetiring,omitempty"`
	Retired            bool               `json:"retired,omitempty"`
	Frozen             []string           `json:"frozen,omitempty"`
	PendingRound       string             `json:"pendingRound,omitempty"`
	AllUntil           *metav1.MicroTime  `json:"allUntil,omitempty"`
	WriteUntil         *metav1.MicroTime  `json:"writeUntil,omitempty"`
	Reason             string             `json:"reason,omitempty"`
	ObservedGeneration int64              `json:"observedGeneration,omitempty"`
}

// +kubebuilder:object:root=true
type NATGatewayList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []NATGateway `json:"items"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Cluster,path=natgatewayactions
// +kubebuilder:subresource:status
type NATGatewayAction struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              NATGatewayActionSpec   `json:"spec"`
	Status            NATGatewayActionStatus `json:"status,omitzero"`
}

type NATGatewayActionStatus struct {
	Phase      string       `json:"phase,omitempty"`
	Result     string       `json:"result,omitempty"`
	Reason     string       `json:"reason,omitempty"`
	StartedAt  *metav1.Time `json:"startedAt,omitempty"`
	FinishedAt *metav1.Time `json:"finishedAt,omitempty"`
	// +kubebuilder:validation:MaxItems=256
	Entries            []ActionEntry `json:"entries,omitempty"`
	ObservedGeneration int64         `json:"observedGeneration,omitempty"`
}

// +kubebuilder:object:root=true
type NATGatewayActionList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []NATGatewayAction `json:"items"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Cluster,path=vipreservations
// +kubebuilder:subresource:status
type VIPReservation struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              VIPReservationSpec   `json:"spec"`
	Status            VIPReservationStatus `json:"status,omitzero"`
}

type VIPReservationStatus struct {
	RequestID          string       `json:"requestID,omitempty"`
	Result             string       `json:"result,omitempty"`
	Reason             string       `json:"reason,omitempty"`
	Message            string       `json:"message,omitempty"`
	LastTransitionTime *metav1.Time `json:"lastTransitionTime,omitempty"`
	ObservedGeneration int64        `json:"observedGeneration,omitempty"`
}

// +kubebuilder:object:root=true
type VIPReservationList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []VIPReservation `json:"items"`
}

type GroupIdentity struct {
	Name    GroupName `json:"name"`
	GroupID string    `json:"groupID"`
}
type ActionEntry struct {
	CleanupEntry `json:",inline"`
	Result       string `json:"result"`
	Reason       string `json:"reason"`
}

type Decision struct {
	ReservationMode string `json:"reservationMode,omitempty"`
	DesiredMode     string `json:"desiredMode,omitempty"`
	Eligible        string `json:"eligible,omitempty"`
	Index           int32  `json:"index"`
	Reason          string `json:"reason"`
}

type MappingResult struct {
	Index          int32            `json:"index"`
	Group          GroupName        `json:"group"`
	Family         string           `json:"family"`
	Mode           string           `json:"mode"`
	Protocol       string           `json:"protocol"`
	ExternalPort   int32            `json:"externalPort"`
	TargetAddress  string           `json:"targetAddress"`
	TargetPort     int32            `json:"targetPort"`
	MappingID      string           `json:"mappingID"`
	MappingVersion string           `json:"mappingVersion,omitempty"`
	Reason         string           `json:"reason"`
	Eligible       string           `json:"eligible"`
	ConfigSynced   string           `json:"configSynced"`
	Endpoints      []EndpointResult `json:"endpoints,omitempty"`
}
type EndpointResult struct {
	Address         string `json:"address"`
	EndpointVersion string `json:"endpointVersion"`
	Eligible        string `json:"eligible"`
	ConfigSynced    string `json:"configSynced"`
	Applied         string `json:"applied"`
	RuntimeVerified string `json:"runtimeVerified"`
	LastAppliedAt   string `json:"lastAppliedAt,omitempty"`
	LastCheckedAt   string `json:"lastCheckedAt,omitempty"`
}
