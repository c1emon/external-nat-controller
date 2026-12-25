package gateway

import "time"

type Mapping struct {
	MappingID       string    `json:"mappingId"`
	Interface       string    `json:"interface"`
	Family          string    `json:"family"`
	Mode            string    `json:"mode"`
	Protocol        string    `json:"protocol"`
	AddressType     string    `json:"addressType"`
	ExternalAddress string    `json:"externalAddress,omitzero"`
	ExternalPort    uint16    `json:"externalPort"`
	TargetAddress   string    `json:"targetAddress"`
	TargetPort      uint16    `json:"targetPort"`
	Metadata        *Metadata `json:"metadata,omitzero"`
}

type Metadata struct {
	Owner       string `json:"owner,omitzero"`
	Description string `json:"description,omitzero"`
}

type Header struct {
	APIVersion string  `json:"apiVersion"`
	Revision   *string `json:"revision"`
}

type Limits struct {
	MaxMappings     uint64 `json:"maxMappings"`
	MaxEndpoints    uint64 `json:"maxEndpoints"`
	MaxBatch        uint64 `json:"maxBatch"`
	MaxRequestBytes uint64 `json:"maxRequestBytes"`
}

type Profile struct {
	Family                  string   `json:"family"`
	Mode                    string   `json:"mode"`
	Protocol                string   `json:"protocol"`
	AddressType             string   `json:"addressType"`
	MultipleExternalEntries []string `json:"multipleExternalEntries"`
}

type Capabilities struct {
	Header
	PluginVersion   string    `json:"pluginVersion"`
	PlatformVersion string    `json:"platformVersion"`
	Compatibility   string    `json:"compatibility"`
	Permissions     []string  `json:"permissions"`
	Profiles        []Profile `json:"profiles"`
	Limits          Limits    `json:"limits"`
}

type Usage struct {
	Mappings  *uint64 `json:"mappings"`
	Endpoints *uint64 `json:"endpoints"`
}

type Protection struct {
	Complete          bool       `json:"complete"`
	EmergencyDisabled *bool      `json:"emergencyDisabled"`
	Retiring          *bool      `json:"retiring"`
	Incidents         []Incident `json:"incidents"`
}

type Incident struct {
	EventID    string   `json:"eventId"`
	Reason     string   `json:"reason"`
	MappingIDs []string `json:"mappingIds"`
}

type Status struct {
	Header
	ChangeToken *string    `json:"changeToken"`
	Health      string     `json:"health"`
	Limits      Limits     `json:"limits"`
	Usage       Usage      `json:"usage"`
	Protection  Protection `json:"protection"`
}

type Query struct {
	Interface string `json:"interface"`
	Family    string `json:"family"`
}

type InterfaceRequest struct {
	Queries []Query `json:"queries,omitzero"`
}

type Address struct {
	Address  string `json:"address"`
	Category string `json:"category"`
	State    string `json:"state"`
}

type Snapshot struct {
	Query
	DisplayName string     `json:"displayName,omitzero"`
	State       string     `json:"state"`
	Addresses   []Address  `json:"addresses"`
	Reasons     []string   `json:"reasons"`
	ObservedAt  *time.Time `json:"observedAt"`
}

type Interfaces struct {
	Header
	Interfaces []Snapshot `json:"interfaces"`
}

type CheckRequest struct {
	ExpectedRevision string    `json:"expectedRevision"`
	Candidates       []Mapping `json:"candidates"`
}

type Decision struct {
	MappingID string  `json:"mappingId"`
	Decision  string  `json:"decision"`
	Reason    *string `json:"reason"`
}

type Checks struct {
	Header
	Results []Decision `json:"results"`
}

type Upsert struct {
	Intent  string  `json:"intent"`
	Mapping Mapping `json:"mapping"`
}

type ApplyRequest struct {
	ExpectedRevision string   `json:"expectedRevision"`
	Upsert           []Upsert `json:"upsert"`
	Delete           []string `json:"delete"`
}

type Result struct {
	MappingID      string   `json:"mappingId"`
	Operation      string   `json:"operation"`
	Outcome        string   `json:"outcome"`
	Reason         *string  `json:"reason"`
	MappingVersion *string  `json:"mappingVersion"`
	Effects        []string `json:"effects"`
}

type Receipt struct {
	Header
	Results []Result `json:"results"`
	Risks   []Risk   `json:"risks"`
}

type ResumeRequest struct {
	ExpectedRevision string `json:"expectedRevision"`
	EventID          string `json:"eventId"`
}

type ResumeResult struct {
	Header
	EventID    string     `json:"eventId"`
	Outcome    string     `json:"outcome"`
	Protection Protection `json:"protection"`
}

type Coverage struct {
	Declarations bool     `json:"declarations"`
	Runtime      bool     `json:"runtime"`
	Risks        bool     `json:"risks"`
	Reasons      []string `json:"reasons"`
}

type Commit struct {
	Result    string     `json:"result"`
	AppliedAt *time.Time `json:"appliedAt"`
}

type Runtime struct {
	Result    string     `json:"result"`
	CheckedAt *time.Time `json:"checkedAt"`
}

type Endpoint struct {
	Address         string   `json:"address"`
	Category        string   `json:"category"`
	EndpointVersion string   `json:"endpointVersion"`
	Commit          Commit   `json:"commit"`
	Runtime         Runtime  `json:"runtime"`
	Reasons         []string `json:"reasons"`
}

type Waiting struct {
	Address string `json:"address"`
	Reason  string `json:"reason"`
}

type Deviation struct {
	Address         *string `json:"address"`
	EndpointVersion *string `json:"endpointVersion"`
	Protocol        *string `json:"protocol"`
	ExternalPort    *uint16 `json:"externalPort"`
	TargetAddress   *string `json:"targetAddress"`
	TargetPort      *uint16 `json:"targetPort"`
	Withdrawal      string  `json:"withdrawal"`
}

type Risk struct {
	Scope      string      `json:"scope"`
	MappingIDs []string    `json:"mappingIds"`
	Reason     string      `json:"reason"`
	Deviations []Deviation `json:"deviations"`
}

type Declaration struct {
	Mapping        Mapping     `json:"mapping"`
	MappingVersion string      `json:"mappingVersion"`
	BaseRevision   string      `json:"baseRevision"`
	Phase          string      `json:"phase"`
	Reasons        []string    `json:"reasons"`
	Endpoints      []Endpoint  `json:"endpoints"`
	Waiting        []Waiting   `json:"waiting,omitzero"`
	Deviations     []Deviation `json:"deviations"`
}

type Observation struct {
	Header
	ChangeToken *string       `json:"changeToken"`
	Coverage    Coverage      `json:"coverage"`
	Mappings    []Declaration `json:"mappings"`
	Risks       []Risk        `json:"risks"`
	Protection  Protection    `json:"protection"`
}

type Failure struct {
	Header
	Error FailureDetail `json:"error"`
}

type FailureDetail struct {
	Code       string `json:"code"`
	Field      string `json:"field,omitzero"`
	RetryScope string `json:"retryScope,omitzero"`
}
