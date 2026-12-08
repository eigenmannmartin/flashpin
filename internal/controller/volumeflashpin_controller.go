package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	flashv1 "github.com/eigenmannmartin/quobyte-flashpin-operator/api/v1alpha1"
)

const condPinSynced = "PinSynced"

// VolumeFlashPinReconciler turns per-pod warm intent into FlashVolume warm
// requests, labels the pin per warmed volume (the demand signal), mirrors
// residency into the pin's status, and removes the pod's prewarm scheduling
// gate once every warmable mount is resident (or the deadline passed).
type VolumeFlashPinReconciler struct {
	client.Client
	// APIReader reads PVCs/PVs/StorageClasses/Pods uncached (narrow RBAC, no informers).
	APIReader client.Reader
	Config    Config
	Now       func() time.Time
}

// +kubebuilder:rbac:groups=hpc.unisg.ch,resources=volumeflashpins,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=hpc.unisg.ch,resources=volumeflashpins/status,verbs=get;update;patch
// +kubebuilder:rbac:groups="",resources=persistentvolumeclaims;persistentvolumes,verbs=get
// +kubebuilder:rbac:groups=storage.k8s.io,resources=storageclasses,verbs=get
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;patch

func (r *VolumeFlashPinReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)
	var pin flashv1.VolumeFlashPin
	if err := r.Get(ctx, req.NamespacedName, &pin); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !pin.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	orig := pin.DeepCopy()
	now := r.Now()

	podName := podOwner(&pin)
	if podName == "" {
		// Only honour pins owned by a Pod: a pin without one could hold flash forever.
		setUnknown(&pin.Status.Conditions, condPinSynced, "NoPodOwner",
			fmt.Sprintf("VolumeFlashPin %s/%s has no Pod ownerReference; not honoring it", pin.Namespace, pin.Name))
		return ctrl.Result{}, r.patchStatus(ctx, orig, &pin)
	}

	mounts := make([]flashv1.PinMount, 0, len(pin.Spec.ClaimNames))
	var warmed []string
	for _, claim := range pin.Spec.ClaimNames {
		rv, err := ResolveClaim(ctx, r.APIReader, pin.Namespace, claim)
		if err != nil {
			setUnknown(&pin.Status.Conditions, condPinSynced, "ResolveFailed", fmt.Sprintf("Failed to resolve PVC %s/%s: %v", pin.Namespace, claim, err))
			_ = r.patchStatus(ctx, orig, &pin)
			return ctrl.Result{}, err
		}
		if rv == nil {
			mounts = append(mounts, flashv1.PinMount{ClaimName: claim, Phase: flashv1.MountNotPinned})
			continue
		}
		if cap := r.Config.MaxVolumeBytes; cap > 0 && rv.SizeBytes > cap {
			log.Info("volume exceeds flash size cap; not warming", "claim", claim, "volume", rv.VolumeID, "bytes", rv.SizeBytes, "cap", cap)
			mounts = append(mounts, flashv1.PinMount{ClaimName: claim, Volume: rv.VolumeID, Phase: flashv1.MountTooLarge})
			continue
		}
		fv, err := r.requestWarm(ctx, rv.VolumeID, now)
		if err != nil {
			setUnknown(&pin.Status.Conditions, condPinSynced, "RegisterFailed", fmt.Sprintf("Failed to request warm on FlashVolume %s: %v", rv.VolumeID, err))
			_ = r.patchStatus(ctx, orig, &pin)
			return ctrl.Result{}, err
		}
		warmed = append(warmed, rv.VolumeID)
		phase := string(fv.Status.Phase)
		if phase == "" || (phase == string(flashv1.PhaseCold) && !fv.Status.Pinned) {
			phase = string(flashv1.PhasePromoting) // not started yet: still warming
		}
		if c := meta.FindStatusCondition(fv.Status.Conditions, condFlashSync); c != nil && c.Reason == "MigrationFailed" {
			phase = flashv1.MountFailed // give up waiting: never strand the pod
		}
		mounts = append(mounts, flashv1.PinMount{ClaimName: claim, Volume: rv.VolumeID, Phase: phase, MigrationProgress: fv.Status.MigrationProgress})
	}

	// Label the pin per warmed volume — the demand signal (GC'd with the pod).
	if err := r.ensureLabels(ctx, &pin, warmed); err != nil {
		return ctrl.Result{}, err
	}

	pin.Status.Mounts = mounts
	if len(warmed) == 0 {
		setUnknown(&pin.Status.Conditions, condPinSynced, "NoWarmableVolumes",
			fmt.Sprintf("Pin %s: no warmable Quobyte volume among %d claim(s)", pin.Name, len(mounts)))
	} else {
		setSynced(&pin.Status.Conditions, condPinSynced, "Warming",
			fmt.Sprintf("Pin %s: warming %d/%d mount(s)", pin.Name, len(warmed), len(mounts)))
	}

	requeue, gateErr := r.reconcileGate(ctx, &pin, podName, now)
	if err := r.patchStatus(ctx, orig, &pin); err != nil {
		return ctrl.Result{}, err
	}
	if gateErr != nil {
		return ctrl.Result{}, gateErr
	}
	return ctrl.Result{RequeueAfter: requeue}, nil
}

func podOwner(pin *flashv1.VolumeFlashPin) string {
	for _, ref := range pin.OwnerReferences {
		if ref.Kind == "Pod" && ref.APIVersion == "v1" && ref.Name != "" {
			return ref.Name
		}
	}
	return ""
}

// requestWarm creates the FlashVolume if missing and extends warmGraceUntil.
// The bump is coarse (only when it moves by more than a slack) so the pin and
// volume controllers cannot ping-pong on status updates.
func (r *VolumeFlashPinReconciler) requestWarm(ctx context.Context, vol string, now time.Time) (*flashv1.FlashVolume, error) {
	var fv flashv1.FlashVolume
	err := r.Get(ctx, types.NamespacedName{Name: vol}, &fv)
	if apierrors.IsNotFound(err) {
		fv = flashv1.FlashVolume{
			ObjectMeta: metav1.ObjectMeta{Name: vol},
			Spec:       flashv1.FlashVolumeSpec{QuobyteVolumeID: vol},
		}
		if err = r.Create(ctx, &fv); apierrors.IsAlreadyExists(err) {
			err = r.Get(ctx, types.NamespacedName{Name: vol}, &fv)
		}
	}
	if err != nil {
		return nil, err
	}
	want := now.Add(r.Config.WarmGrace)
	slack := min(time.Minute, r.Config.WarmGrace/2)
	if cur := fv.Status.WarmGraceUntil; cur == nil || want.Sub(cur.Time) > slack {
		orig := fv.DeepCopy()
		fv.Status.WarmGraceUntil = ptrTime(want)
		if err := r.Status().Patch(ctx, &fv, client.MergeFrom(orig)); err != nil {
			return nil, err
		}
	}
	return &fv, nil
}

func (r *VolumeFlashPinReconciler) ensureLabels(ctx context.Context, pin *flashv1.VolumeFlashPin, vols []string) error {
	orig := pin.DeepCopy()
	changed := false
	for _, v := range vols {
		k := flashv1.PinVolumeLabel(v)
		if pin.Labels[k] != "true" {
			if pin.Labels == nil {
				pin.Labels = map[string]string{}
			}
			pin.Labels[k] = "true"
			changed = true
		}
	}
	if !changed {
		return nil
	}
	status := pin.Status // Patch overwrites the object with the server's copy
	if err := r.Patch(ctx, pin, client.MergeFrom(orig)); err != nil {
		return err
	}
	pin.Status = status
	return nil
}

func (r *VolumeFlashPinReconciler) patchStatus(ctx context.Context, orig, pin *flashv1.VolumeFlashPin) error {
	if equality.Semantic.DeepEqual(orig.Status, pin.Status) {
		return nil
	}
	// Plain merge patch (no resourceVersion in the diff): we own these fields.
	base, cur := orig.DeepCopy(), pin.DeepCopy()
	base.ResourceVersion, cur.ResourceVersion = "", ""
	if err := r.Status().Patch(ctx, cur, client.MergeFrom(base)); err != nil {
		return err
	}
	pin.ResourceVersion = cur.ResourceVersion
	return nil
}

// reconcileGate holds the pod's prewarm gate until every mount is done warming,
// then removes it. A claim that never resolves (NotPinned) or is TooLarge does
// not count as warming, so a typo cannot strand the pod; a deadline
// force-releases a stuck warm.
func (r *VolumeFlashPinReconciler) reconcileGate(ctx context.Context, pin *flashv1.VolumeFlashPin, podName string, now time.Time) (time.Duration, error) {
	if pin.Status.GateReleased {
		return r.Config.PinResync, nil
	}
	stillWarming := false
	anyResident := false
	for _, m := range pin.Status.Mounts {
		switch m.Phase {
		case string(flashv1.PhaseResident):
			anyResident = true
		case flashv1.MountNotPinned, flashv1.MountTooLarge, flashv1.MountFailed:
		default:
			stillWarming = true
		}
	}
	deadline := pin.CreationTimestamp.Add(r.Config.GateDeadline)
	if stillWarming && now.Before(deadline) {
		return min(r.Config.PinResync, deadline.Sub(now)+time.Second), nil
	}
	released, err := r.releaseGate(ctx, pin.Namespace, podName)
	if err != nil {
		return 0, fmt.Errorf("release prewarm gate on pod %s/%s: %w", pin.Namespace, podName, err)
	}
	pin.Status.GateReleased = true
	if released {
		why := "warm complete"
		if stillWarming {
			why = "gate deadline reached"
		} else if !anyResident {
			why = "nothing warmable"
		}
		logf.FromContext(ctx).Info("released prewarm gate", "pod", podName, "namespace", pin.Namespace, "reason", why)
	}
	return r.Config.PinResync, nil
}

// releaseGate removes the prewarm scheduling gate (idempotent). Kubernetes only
// allows removing gates, so this is a one-way handoff to the scheduler.
func (r *VolumeFlashPinReconciler) releaseGate(ctx context.Context, namespace, podName string) (bool, error) {
	var pod corev1.Pod
	if err := r.APIReader.Get(ctx, types.NamespacedName{Namespace: namespace, Name: podName}, &pod); err != nil {
		return false, client.IgnoreNotFound(err)
	}
	remaining := []corev1.PodSchedulingGate{}
	found := false
	for _, g := range pod.Spec.SchedulingGates {
		if g.Name == r.Config.PrewarmGateName {
			found = true
			continue
		}
		remaining = append(remaining, g)
	}
	if !found {
		return false, nil
	}
	// JSON patch with a resourceVersion test so we never clobber a concurrent gate change.
	ops := []map[string]any{
		{"op": "test", "path": "/metadata/resourceVersion", "value": pod.ResourceVersion},
		{"op": "replace", "path": "/spec/schedulingGates", "value": remaining},
	}
	body, err := json.Marshal(ops)
	if err != nil {
		return false, err
	}
	if err := r.Patch(ctx, &pod, client.RawPatch(types.JSONPatchType, body)); err != nil {
		return false, client.IgnoreNotFound(err)
	}
	return true, nil
}

func syncReason(fv *flashv1.FlashVolume) string {
	if c := meta.FindStatusCondition(fv.Status.Conditions, condFlashSync); c != nil {
		return c.Reason
	}
	return ""
}

func (r *VolumeFlashPinReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if r.Now == nil {
		r.Now = time.Now
	}
	// A FlashVolume changing phase/progress refreshes every pin that labels it,
	// so the gate is released the moment a volume turns Resident.
	volumeToPins := handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, o client.Object) []reconcile.Request {
		var pins flashv1.VolumeFlashPinList
		if err := mgr.GetClient().List(ctx, &pins, client.MatchingLabels{flashv1.PinVolumeLabel(o.GetName()): "true"}); err != nil {
			return nil
		}
		reqs := make([]reconcile.Request, 0, len(pins.Items))
		for i := range pins.Items {
			reqs = append(reqs, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&pins.Items[i])})
		}
		return reqs
	})
	return ctrl.NewControllerManagedBy(mgr).
		For(&flashv1.VolumeFlashPin{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		// Wake pins on transitions that matter for the gate; progress-only
		// updates are picked up on the pin's resync.
		Watches(&flashv1.FlashVolume{}, volumeToPins, builder.WithPredicates(predicate.Funcs{
			UpdateFunc: func(e event.UpdateEvent) bool {
				o, n := e.ObjectOld.(*flashv1.FlashVolume), e.ObjectNew.(*flashv1.FlashVolume)
				return o.Status.Phase != n.Status.Phase || o.Status.Pinned != n.Status.Pinned ||
					syncReason(o) != syncReason(n)
			},
		})).
		Named("volumeflashpin").
		Complete(r)
}
