package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// FlashPhase is the lifecycle of the flash placement for a volume.
// +kubebuilder:validation:Enum=Promoting;Resident;Cold
type FlashPhase string

const (
	PhasePromoting FlashPhase = "Promoting" // placement applied, migration in flight
	PhaseResident  FlashPhase = "Resident"  // migration complete, placement verified
	PhaseCold      FlashPhase = "Cold"      // not pinned
)

// FlashVolumeSpec identifies the Quobyte volume under flash management.
type FlashVolumeSpec struct {
	// Resolved Quobyte volume id (also the object name).
	// +kubebuilder:validation:MinLength=1
	QuobyteVolumeID string `json:"quobyteVolumeId"`
}

// FlashVolumeStatus is the placement, migration and residency state of one volume.
type FlashVolumeStatus struct {
	// +optional
	Phase FlashPhase `json:"phase,omitempty"`
	// Whether the flash label is currently set on the Quobyte volume.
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
	// The volume stays on flash until this time after the last pod using it is gone.
	// +optional
	WarmGraceUntil *metav1.Time `json:"warmGraceUntil,omitempty"`
	// Last time the flash label was re-confirmed.
	// +optional
	LastVerifiedResidentAt *metav1.Time `json:"lastVerifiedResidentAt,omitempty"`
	// Pods that requested prewarm and use this volume.
	// +optional
	PodCount int32 `json:"podCount"`
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// FlashVolume records one Quobyte volume under flash management; the operator creates it
// for each volume a gated pod uses.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,shortName=fvol;fv
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Pinned",type=boolean,JSONPath=`.status.pinned`
// +kubebuilder:printcolumn:name="Pods",type=integer,JSONPath=`.status.podCount`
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

func init() {
	SchemeBuilder.Register(&FlashVolume{}, &FlashVolumeList{})
}
