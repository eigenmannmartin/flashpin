package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// FlashPhase is the lifecycle of the SSD placement for a volume.
// +kubebuilder:validation:Enum=Promoting;Resident;Demoting;Cold
type FlashPhase string

const (
	PhasePromoting FlashPhase = "Promoting" // placement applied, migration in flight
	PhaseResident  FlashPhase = "Resident"  // migration complete, placement verified
	PhaseDemoting  FlashPhase = "Demoting"  // reserved (kept for schema compatibility)
	PhaseCold      FlashPhase = "Cold"      // not pinned
)

// Mount phases a pin reports for claims that are not backed by a FlashVolume.
const (
	MountNotPinned = "NotPinned"       // claim does not resolve to a Quobyte volume
	MountTooLarge  = "TooLarge"        // volume exceeds the flash size cap
	MountFailed    = "MigrationFailed" // FlashVolume gave up after max attempts
)

// ---------------------------------------------------------------------------
// FlashVolume
// ---------------------------------------------------------------------------

// FlashVolumeSpec identifies the Quobyte volume under flash management.
type FlashVolumeSpec struct {
	// Resolved Quobyte volume id (also the object name).
	// +kubebuilder:validation:MinLength=1
	QuobyteVolumeID string `json:"quobyteVolumeId"`
}

// FlashVolumeStatus is the authoritative placement / lease / residency state.
type FlashVolumeStatus struct {
	// +optional
	Phase FlashPhase `json:"phase,omitempty"`
	// Whether the SSD placement label is currently applied.
	// +optional
	Pinned bool `json:"pinned,omitempty"`
	// Migration progress as a fraction 0..1.
	// +optional
	MigrationProgress float64 `json:"migrationProgress,omitempty"`
	// ENFORCE_PLACEMENT task id (the only reliable handle on the migration).
	// +optional
	WarmTaskID string `json:"warmTaskId,omitempty"`
	// +optional
	WarmAttempts int32 `json:"warmAttempts,omitempty"`
	// +optional
	// +nullable
	WarmEtaSeconds *int64 `json:"warmEtaSeconds,omitempty"`
	// +optional
	PinnedAt *metav1.Time `json:"pinnedAt,omitempty"`
	// Held until this time after the last referencing pin (set by pins).
	// +optional
	WarmGraceUntil *metav1.Time `json:"warmGraceUntil,omitempty"`
	// Last time the SSD placement label was re-confirmed.
	// +optional
	LastVerifiedResidentAt *metav1.Time `json:"lastVerifiedResidentAt,omitempty"`
	// Live VolumeFlashPins referencing this volume.
	// +optional
	PinCount int32 `json:"pinCount"`
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// FlashVolume is the operator-managed record of one Quobyte volume under
// flash management. Created by the operator from a VolumeFlashPin.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,shortName=fvol;fv
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Pinned",type=boolean,JSONPath=`.status.pinned`
// +kubebuilder:printcolumn:name="Pins",type=integer,JSONPath=`.status.pinCount`
// +kubebuilder:printcolumn:name="Progress",type=number,JSONPath=`.status.migrationProgress`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type FlashVolume struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   FlashVolumeSpec   `json:"spec"`
	Status FlashVolumeStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type FlashVolumeList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []FlashVolume `json:"items"`
}

// ---------------------------------------------------------------------------
// VolumeFlashPin
// ---------------------------------------------------------------------------

// VolumeFlashPinSpec lists the pod's PVC-backed claims to pre-warm.
type VolumeFlashPinSpec struct {
	ClaimNames []string `json:"claimNames"`
}

// PinMount is the per-claim flash view mirrored down from the FlashVolume.
type PinMount struct {
	ClaimName string `json:"claimName"`
	// +optional
	Volume string `json:"volume,omitempty"`
	Phase  string `json:"phase"`
	// +optional
	MigrationProgress float64 `json:"migrationProgress,omitempty"`
}

type VolumeFlashPinStatus struct {
	// +optional
	Mounts []PinMount `json:"mounts,omitempty"`
	// Whether the pod's prewarm scheduling gate has been removed (one-way).
	// +optional
	GateReleased bool `json:"gateReleased,omitempty"`
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// VolumeFlashPin is per-pod flash warm intent. It must be owner-referenced to
// a Pod (it is garbage-collected with it).
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=flashpin;vfp
// +kubebuilder:printcolumn:name="Claims",type=string,JSONPath=`.spec.claimNames`
// +kubebuilder:printcolumn:name="Gate released",type=boolean,JSONPath=`.status.gateReleased`
// +kubebuilder:printcolumn:name="Synced",type=string,JSONPath=`.status.conditions[?(@.type=="PinSynced")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type VolumeFlashPin struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   VolumeFlashPinSpec   `json:"spec"`
	Status VolumeFlashPinStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type VolumeFlashPinList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []VolumeFlashPin `json:"items"`
}

func init() {
	SchemeBuilder.Register(&FlashVolume{}, &FlashVolumeList{}, &VolumeFlashPin{}, &VolumeFlashPinList{})
}

// PinVolumeLabel is the label key a pin carries for each volume it warms; the
// FlashVolume controller counts pins by this selector (the demand signal).
func PinVolumeLabel(volumeID string) string {
	return GroupVersion.Group + "/vol-" + volumeID
}
