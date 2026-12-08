package controller

import (
	"context"
	"fmt"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	flashv1 "github.com/eigenmannmartin/quobyte-flashpin-operator/api/v1alpha1"
	"github.com/eigenmannmartin/quobyte-flashpin-operator/internal/quobyte"
)

const (
	finalizer     = "hpc.unisg.ch/flash-placement"
	condReady     = "Ready"
	condFlashSync = "FlashSynced"
)

// FlashVolumeReconciler drives one Quobyte volume between Cold and
// SSD-Resident. Demand is the number of VolumeFlashPins labelled for the
// volume; a migration is only ever started by an explicit warm request
// (status.warmGraceUntil in the future, set by a pin).
type FlashVolumeReconciler struct {
	client.Client
	Quobyte quobyte.API
	Config  Config
	Now     func() time.Time
}

// +kubebuilder:rbac:groups=hpc.unisg.ch,resources=flashvolumes,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=hpc.unisg.ch,resources=flashvolumes/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=hpc.unisg.ch,resources=flashvolumes/finalizers,verbs=update

func (r *FlashVolumeReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)
	var fv flashv1.FlashVolume
	if err := r.Get(ctx, req.NamespacedName, &fv); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	vol := fv.Spec.QuobyteVolumeID

	// Deletion: never release while the SSD placement is still applied.
	if !fv.DeletionTimestamp.IsZero() {
		if !controllerutil.ContainsFinalizer(&fv, finalizer) {
			return ctrl.Result{}, nil
		}
		if fv.Status.Pinned {
			if err := r.Quobyte.RemovePlacement(ctx, vol, r.Config.PlacementLabelKey, r.Config.PlacementLabelValue); err != nil {
				return ctrl.Result{}, fmt.Errorf("remove placement before delete: %w", err)
			}
			log.Info("removed SSD placement before releasing FlashVolume", "volume", vol)
		}
		base := fv.DeepCopy()
		controllerutil.RemoveFinalizer(&fv, finalizer)
		return ctrl.Result{}, client.IgnoreNotFound(r.Patch(ctx, &fv, client.MergeFrom(base)))
	}
	if base := fv.DeepCopy(); controllerutil.AddFinalizer(&fv, finalizer) {
		if err := r.Patch(ctx, &fv, client.MergeFrom(base)); err != nil {
			return ctrl.Result{}, err
		}
	}

	orig := fv.DeepCopy()
	now := r.Now()
	st := &fv.Status
	warmRequested := st.WarmGraceUntil != nil && st.WarmGraceUntil.Time.After(now)

	var err error
	switch {
	case !st.Pinned && !warmRequested:
		r.setCold(st)
	case !st.Pinned:
		err = r.promote(ctx, vol, st, now)
	default:
		pins, cerr := r.countPins(ctx, vol)
		if cerr != nil {
			log.Error(cerr, "listing pins failed; holding volume", "volume", vol)
			pins = 1 // bias to over-hold on a flaky API call
		} else {
			st.PinCount = pins
		}
		graceExpired := st.WarmGraceUntil == nil || !now.Before(st.WarmGraceUntil.Time)
		if pins == 0 && graceExpired {
			err = r.unpin(ctx, vol, st)
		} else {
			err = r.trackProgress(ctx, vol, st, now)
		}
	}

	if !equality.Semantic.DeepEqual(orig.Status, fv.Status) {
		if perr := r.Status().Patch(ctx, &fv, client.MergeFrom(orig)); perr != nil && err == nil {
			err = perr
		}
	}
	if err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: r.requeueAfter(st, now)}, nil
}

func (r *FlashVolumeReconciler) requeueAfter(st *flashv1.FlashVolumeStatus, now time.Time) time.Duration {
	// Not pinned: wake at the end of a pending warm request (if any); otherwise
	// purely event driven (a pin bumping warmGraceUntil triggers us).
	if !st.Pinned {
		return 0
	}
	d := r.Config.VolumeResync
	if st.Phase == flashv1.PhaseResident && r.Config.ResidentReverify < d {
		d = r.Config.ResidentReverify
	}
	if st.WarmGraceUntil != nil {
		if until := st.WarmGraceUntil.Sub(now) + time.Second; until > 0 && until < d {
			d = until
		}
	}
	if d <= 0 {
		d = time.Second
	}
	return d
}

func (r *FlashVolumeReconciler) countPins(ctx context.Context, vol string) (int32, error) {
	var pins flashv1.VolumeFlashPinList
	if err := r.List(ctx, &pins, client.MatchingLabels{flashv1.PinVolumeLabel(vol): "true"}); err != nil {
		return 0, err
	}
	var n int32
	for i := range pins.Items {
		if pins.Items[i].DeletionTimestamp.IsZero() {
			n++
		}
	}
	return n, nil
}

func (r *FlashVolumeReconciler) promote(ctx context.Context, vol string, st *flashv1.FlashVolumeStatus, now time.Time) error {
	taskID, err := r.applyAndEnforce(ctx, vol)
	if err != nil {
		setFailure(&st.Conditions, condFlashSync, "PromoteFailed", fmt.Sprintf("Failed to promote volume %s: %v", vol, err))
		return err
	}
	st.Pinned = true
	st.WarmTaskID = taskID
	st.WarmAttempts = 1
	st.PinnedAt = ptrTime(now)
	st.MigrationProgress = 0
	st.WarmEtaSeconds = nil
	st.Phase = flashv1.PhasePromoting
	setPromoting(&st.Conditions, fmt.Sprintf("Promoting volume %s to SSD (task %s)", vol, taskID))
	logf.FromContext(ctx).Info("promoting volume", "volume", vol, "task", taskID)
	return nil
}

func (r *FlashVolumeReconciler) applyAndEnforce(ctx context.Context, vol string) (string, error) {
	if err := r.Quobyte.SetPlacement(ctx, vol, r.Config.PlacementLabelKey, r.Config.PlacementLabelValue); err != nil {
		return "", err
	}
	return r.Quobyte.EnforcePlacement(ctx, vol)
}

func (r *FlashVolumeReconciler) trackProgress(ctx context.Context, vol string, st *flashv1.FlashVolumeStatus, now time.Time) error {
	if st.Phase == flashv1.PhaseResident {
		// Residency is verified, never latched: periodically re-confirm the label.
		if st.LastVerifiedResidentAt != nil && now.Sub(st.LastVerifiedResidentAt.Time) < r.Config.ResidentReverify {
			setSynced(&st.Conditions, condFlashSync, "Resident", "Volume is SSD-resident")
			return nil
		}
		return r.verifyResident(ctx, vol, st, now, "SSD placement label missing on re-verify")
	}
	if st.WarmTaskID == "" {
		return r.reenforce(ctx, vol, st, "pinned with no warm task")
	}
	ws, err := r.Quobyte.WarmStatus(ctx, st.WarmTaskID)
	if err != nil {
		return fmt.Errorf("read warm task %s: %w", st.WarmTaskID, err)
	}
	if ws == nil {
		// Quobyte GCs finished tasks: a vanished task that was essentially done
		// is only a candidate for Resident; otherwise re-issue.
		if st.MigrationProgress >= 0.999 {
			return r.verifyResident(ctx, vol, st, now, fmt.Sprintf("task %s completed but SSD placement label missing", st.WarmTaskID))
		}
		return r.reenforce(ctx, vol, st, fmt.Sprintf("task %s vanished before completing", st.WarmTaskID))
	}
	st.MigrationProgress = ws.Fraction
	if ws.Finished && !ws.Succeeded {
		return r.reenforce(ctx, vol, st, fmt.Sprintf("task %s failed (state %s, fraction %.2f)", st.WarmTaskID, ws.State, ws.Fraction))
	}
	if ws.Finished {
		return r.verifyResident(ctx, vol, st, now, fmt.Sprintf("task %s completed but SSD placement label missing", st.WarmTaskID))
	}
	st.WarmEtaSeconds = ws.EtaSeconds
	st.Phase = flashv1.PhasePromoting
	setPromoting(&st.Conditions, "Migration in flight")
	return nil
}

func (r *FlashVolumeReconciler) verifyResident(ctx context.Context, vol string, st *flashv1.FlashVolumeStatus, now time.Time, regressedWhy string) error {
	present, err := r.Quobyte.HasPlacement(ctx, vol, r.Config.PlacementLabelKey, r.Config.PlacementLabelValue)
	if err != nil {
		return fmt.Errorf("verify placement on volume %s: %w", vol, err)
	}
	if !present {
		if st.Phase == flashv1.PhaseResident {
			st.PinnedAt = ptrTime(now) // restart the warm clock for the recovery
		}
		return r.reenforce(ctx, vol, st, regressedWhy)
	}
	if st.Phase != flashv1.PhaseResident {
		logf.FromContext(ctx).Info("volume verified SSD-resident", "volume", vol)
	}
	st.Phase = flashv1.PhaseResident
	st.MigrationProgress = 1
	st.LastVerifiedResidentAt = ptrTime(now)
	st.WarmEtaSeconds = nil
	setSynced(&st.Conditions, condFlashSync, "Resident", "Volume is SSD-resident")
	return nil
}

// reenforce re-applies the label and re-issues ENFORCE_PLACEMENT, or gives up
// with MigrationFailed past the attempt cap (without returning an error, so a
// permanently failing volume does not hot-loop).
func (r *FlashVolumeReconciler) reenforce(ctx context.Context, vol string, st *flashv1.FlashVolumeStatus, why string) error {
	st.LastVerifiedResidentAt = nil
	if st.WarmAttempts >= r.Config.MaxWarmAttempts {
		msg := fmt.Sprintf("Volume %s not resident after %d attempt(s): %s", vol, st.WarmAttempts, why)
		st.Phase = flashv1.PhasePromoting
		setFailure(&st.Conditions, condFlashSync, "MigrationFailed", msg)
		logf.FromContext(ctx).Info("migration failed", "volume", vol, "reason", why)
		return nil
	}
	taskID, err := r.applyAndEnforce(ctx, vol)
	if err != nil {
		return fmt.Errorf("re-enforce placement on %s: %w", vol, err)
	}
	st.WarmTaskID = taskID
	st.WarmAttempts++
	st.MigrationProgress = 0
	st.WarmEtaSeconds = nil
	st.Phase = flashv1.PhasePromoting
	msg := fmt.Sprintf("(Re)issued ENFORCE_PLACEMENT for %s (attempt %d): %s", vol, st.WarmAttempts, why)
	setPromoting(&st.Conditions, msg)
	logf.FromContext(ctx).Info(msg)
	return nil
}

func (r *FlashVolumeReconciler) unpin(ctx context.Context, vol string, st *flashv1.FlashVolumeStatus) error {
	if err := r.Quobyte.RemovePlacement(ctx, vol, r.Config.PlacementLabelKey, r.Config.PlacementLabelValue); err != nil {
		setFailure(&st.Conditions, condFlashSync, "UnpinFailed", fmt.Sprintf("Failed to remove placement on volume %s: %v", vol, err))
		return err
	}
	st.Pinned = false
	st.Phase = flashv1.PhaseCold
	st.WarmTaskID = ""
	st.WarmEtaSeconds = nil
	st.LastVerifiedResidentAt = nil
	setSynced(&st.Conditions, condFlashSync, "Cooled", fmt.Sprintf("Removed SSD placement on volume %s (no pins, warm grace expired)", vol))
	logf.FromContext(ctx).Info("cooled volume", "volume", vol)
	return nil
}

func (r *FlashVolumeReconciler) setCold(st *flashv1.FlashVolumeStatus) {
	st.Phase = flashv1.PhaseCold
	st.Pinned = false
	st.LastVerifiedResidentAt = nil
	setSynced(&st.Conditions, condFlashSync, "Idle", "No flash demand")
}

func (r *FlashVolumeReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if r.Now == nil {
		r.Now = time.Now
	}
	prefix := flashv1.PinVolumeLabel("")
	// A pin appearing/disappearing changes the demand of every volume it labels.
	pinToVolumes := handler.EnqueueRequestsFromMapFunc(func(_ context.Context, o client.Object) []reconcile.Request {
		var reqs []reconcile.Request
		for k := range o.GetLabels() {
			if strings.HasPrefix(k, prefix) {
				reqs = append(reqs, reconcile.Request{NamespacedName: client.ObjectKey{Name: strings.TrimPrefix(k, prefix)}})
			}
		}
		return reqs
	})
	return ctrl.NewControllerManagedBy(mgr).
		// Own status writes must not re-trigger us (progress polling is timed);
		// only spec/deletion changes and a pin's warm request do.
		For(&flashv1.FlashVolume{}, builder.WithPredicates(predicate.Funcs{
			UpdateFunc: func(e event.UpdateEvent) bool {
				o, n := e.ObjectOld.(*flashv1.FlashVolume), e.ObjectNew.(*flashv1.FlashVolume)
				return o.Generation != n.Generation ||
					!n.DeletionTimestamp.Equal(o.DeletionTimestamp) ||
					!o.Status.WarmGraceUntil.Equal(n.Status.WarmGraceUntil)
			},
		})).
		// Only pin create/delete/label changes alter demand. Pin status writes
		// (mirrored progress) must not wake us, or the two controllers would
		// poll Quobyte in a tight loop while a migration runs.
		Watches(&flashv1.VolumeFlashPin{}, pinToVolumes, builder.WithPredicates(predicate.Or(
			predicate.LabelChangedPredicate{},
			predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
				return !e.ObjectNew.GetDeletionTimestamp().Equal(e.ObjectOld.GetDeletionTimestamp())
			}},
		))).
		Named("flashvolume").
		Complete(r)
}

// ---------------------------------------------------------------------------
// condition helpers (Kubernetes-style, shared with the pin controller)
// ---------------------------------------------------------------------------

func setCond(conds *[]metav1.Condition, t string, s metav1.ConditionStatus, reason, msg string) {
	meta.SetStatusCondition(conds, metav1.Condition{Type: t, Status: s, Reason: reason, Message: msg})
}

func setSynced(conds *[]metav1.Condition, t, reason, msg string) {
	setCond(conds, t, metav1.ConditionTrue, reason, msg)
	setCond(conds, condReady, metav1.ConditionTrue, reason, msg)
}

func setFailure(conds *[]metav1.Condition, t, reason, msg string) {
	setCond(conds, t, metav1.ConditionFalse, reason, msg)
	setCond(conds, condReady, metav1.ConditionFalse, reason, msg)
}

func setUnknown(conds *[]metav1.Condition, t, reason, msg string) {
	setCond(conds, t, metav1.ConditionUnknown, reason, msg)
	setCond(conds, condReady, metav1.ConditionUnknown, reason, msg)
}

func setPromoting(conds *[]metav1.Condition, msg string) {
	setCond(conds, condFlashSync, metav1.ConditionTrue, "Promoting", msg)
	setCond(conds, condReady, metav1.ConditionFalse, "Promoting", msg)
}

func ptrTime(t time.Time) *metav1.Time {
	mt := metav1.NewTime(t.Truncate(time.Second))
	return &mt
}
