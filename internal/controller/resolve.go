package controller

import (
	"context"
	"strings"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// QuobyteCSIDriver is the provisioner that marks a StorageClass flash-capable.
const QuobyteCSIDriver = "csi.quobyte.com"

// ResolvedVolume is a claim resolved to its backing Quobyte volume.
type ResolvedVolume struct {
	VolumeID  string
	SizeBytes int64 // 0 when unknown
}

// NormalizeVolumeID reduces a Quobyte CSI volumeHandle (e.g. "<tenant>|<volume>")
// to the bare volume id.
func NormalizeVolumeID(handle string) string {
	if i := strings.LastIndex(handle, "|"); i >= 0 {
		handle = handle[i+1:]
	}
	if i := strings.LastIndex(handle, "/"); i >= 0 {
		handle = handle[i+1:]
	}
	return handle
}

// ResolveClaim resolves namespace/claim to a Quobyte volume. It returns nil
// (and no error) when the claim does not exist, is unbound, or is not backed by
// a Quobyte StorageClass. Reads go through an uncached reader so the operator
// only needs `get` on PVCs, PVs and StorageClasses.
func ResolveClaim(ctx context.Context, r client.Reader, namespace, claim string) (*ResolvedVolume, error) {
	var pvc corev1.PersistentVolumeClaim
	if err := r.Get(ctx, types.NamespacedName{Namespace: namespace, Name: claim}, &pvc); err != nil {
		return nil, client.IgnoreNotFound(err)
	}
	if pvc.Spec.StorageClassName == nil || *pvc.Spec.StorageClassName == "" || pvc.Spec.VolumeName == "" {
		return nil, nil
	}
	var sc storagev1.StorageClass
	if err := r.Get(ctx, types.NamespacedName{Name: *pvc.Spec.StorageClassName}, &sc); err != nil {
		return nil, client.IgnoreNotFound(err)
	}
	if sc.Provisioner != QuobyteCSIDriver {
		return nil, nil
	}
	var pv corev1.PersistentVolume
	if err := r.Get(ctx, types.NamespacedName{Name: pvc.Spec.VolumeName}, &pv); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	if pv.Spec.CSI == nil || pv.Spec.CSI.VolumeHandle == "" {
		return nil, nil
	}
	id := NormalizeVolumeID(pv.Spec.CSI.VolumeHandle)
	if id == "" {
		return nil, nil
	}
	rv := &ResolvedVolume{VolumeID: id}
	if q, ok := pv.Spec.Capacity[corev1.ResourceStorage]; ok {
		rv.SizeBytes = q.Value()
	}
	return rv, nil
}
