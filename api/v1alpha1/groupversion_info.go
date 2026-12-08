// Package v1alpha1 holds the flash pre-warm API types, wire-compatible with the Python runai-operator CRDs.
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
