// Package v1alpha1 contains the flash pre-warm API types (group hpc.unisg.ch).
//
// The schema is wire-compatible with the CRDs shipped by the Python
// runai-operator, so this operator can take over existing objects.
//
// +kubebuilder:object:generate=true
// +groupName=hpc.unisg.ch
package v1alpha1

import (
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/scheme"
)

var (
	GroupVersion  = schema.GroupVersion{Group: "hpc.unisg.ch", Version: "v1alpha1"}
	SchemeBuilder = &scheme.Builder{GroupVersion: GroupVersion}
	AddToScheme   = SchemeBuilder.AddToScheme
)
