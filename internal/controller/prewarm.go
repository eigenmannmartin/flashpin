package controller

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	"github.com/eigenmannmartin/flashpin/internal/metrics"
	"github.com/eigenmannmartin/flashpin/internal/quobyte"
	"github.com/eigenmannmartin/flashpin/internal/webhook"
)

type Prewarm struct {
	client.Client
	Quobyte  quobyte.Client
	Recorder record.EventRecorder

	Prefix     string
	Driver     string
	LabelName  string
	LabelValue string
	MaxWait    time.Duration
	Poll       time.Duration
	// MaxVolumeSize limits the data in one volume, 0 for no limit.
	MaxVolumeSize int64
	// FlashTag names the flash devices; if set, volumes are only moved if FlashReserve stays free on them.
	FlashTag     string
	FlashReserve int64
	// ClaimsAnnotation lists the claims to prewarm; <prefix>/claims if empty.
	ClaimsAnnotation string
}

func (r *Prewarm) gate() string           { return r.Prefix + "/prewarm" }
func (r *Prewarm) taskAnnotation() string { return r.Prefix + "/task" }

func (r *Prewarm) claimsAnnotation() string {
	if r.ClaimsAnnotation != "" {
		return r.ClaimsAnnotation
	}
	return r.Prefix + "/claims"
}

func (r *Prewarm) SetupWithManager(mgr ctrl.Manager) error {
	gated := predicate.NewPredicateFuncs(func(o client.Object) bool {
		pod, ok := o.(*corev1.Pod)
		return ok && r.hasGate(pod)
	})
	return ctrl.NewControllerManagedBy(mgr).
		Named("prewarm").
		For(&corev1.Pod{}, builder.WithPredicates(gated)).
		Complete(r)
}

func (r *Prewarm) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	pod := &corev1.Pod{}
	if err := r.Get(ctx, req.NamespacedName, pod); err != nil {
		if apierrors.IsNotFound(err) {
			metrics.GatedPods.DeleteLabelValues(req.Namespace, req.Name)
		}
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !r.hasGate(pod) {
		metrics.GatedPods.DeleteLabelValues(pod.Namespace, pod.Name)
		return ctrl.Result{}, nil
	}
	metrics.GatedPods.WithLabelValues(pod.Namespace, pod.Name).Set(float64(pod.CreationTimestamp.Unix()))
	deadline := pod.CreationTimestamp.Add(r.MaxWait)
	if time.Now().After(deadline) {
		return r.release(ctx, pod, corev1.EventTypeWarning, "PrewarmTimeout",
			fmt.Sprintf("volumes not on flash after %s, starting anyway", r.MaxWait))
	}
	// Quobyte calls must not outlast max wait.
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()

	if ids := pod.Annotations[r.taskAnnotation()]; ids != "" {
		return r.wait(ctx, pod, strings.Split(ids, ","))
	}

	handles, unbound, err := r.quobyteHandles(ctx, pod)
	if err != nil {
		return ctrl.Result{}, err
	}
	if unbound != "" {
		logf.FromContext(ctx).V(1).Info("waiting for claim to be bound", "claim", unbound)
		return ctrl.Result{RequeueAfter: r.Poll}, nil
	}
	var volumes []string
	for _, handle := range handles {
		uuid, err := r.Quobyte.VolumeUUID(ctx, handle)
		if err != nil {
			return r.quobyteError(ctx, pod, fmt.Errorf("resolving volume %s: %w", handle, err))
		}
		if !slices.Contains(volumes, uuid) {
			volumes = append(volumes, uuid)
		}
	}
	if len(volumes) == 0 {
		return r.release(ctx, pod, corev1.EventTypeNormal, "Prewarmed", "no Quobyte volumes to move")
	}
	volumes, skipped, err := r.withinLimits(ctx, volumes)
	if err != nil {
		return r.quobyteError(ctx, pod, fmt.Errorf("checking volume sizes: %w", err))
	}
	metrics.VolumesOverLimit.Add(float64(len(skipped)))
	if len(volumes) == 0 {
		return r.release(ctx, pod, corev1.EventTypeWarning, "OverLimit", strings.Join(skipped, "; ")+", starting without moving them")
	}
	if len(skipped) > 0 {
		r.Recorder.Event(pod, corev1.EventTypeWarning, "OverLimit", strings.Join(skipped, "; ")+", not moving them")
	}
	return r.prewarm(ctx, pod, volumes)
}

// withinLimits drops volumes over MaxVolumeSize and those that don't fit on flash.
func (r *Prewarm) withinLimits(ctx context.Context, volumes []string) (kept, skipped []string, err error) {
	if r.MaxVolumeSize <= 0 && r.FlashTag == "" {
		return volumes, nil, nil
	}
	var pinned quobyte.Labels
	if r.FlashTag != "" {
		if pinned, err = r.Quobyte.VolumeLabels(ctx); err != nil {
			return nil, nil, err
		}
	}
	sizes, err := r.Quobyte.VolumeSizes(ctx, volumes)
	if err != nil {
		return nil, nil, err
	}
	var free int64
	if r.FlashTag != "" {
		if free, err = r.Quobyte.FreeSpace(ctx, r.FlashTag); err != nil {
			return nil, nil, err
		}
	}
	for _, v := range volumes {
		size := sizes[v]
		switch {
		case r.MaxVolumeSize > 0 && size.Data > r.MaxVolumeSize:
			skipped = append(skipped, fmt.Sprintf("volume %s holds %s, more than %s", v, quantity(size.Data), quantity(r.MaxVolumeSize)))
		case r.FlashTag == "" || pinned[v][OwnerLabel] == r.Prefix:
			kept = append(kept, v)
		case free-size.Disk < r.FlashReserve:
			skipped = append(skipped, fmt.Sprintf("volume %s needs %s on flash, %s free", v, quantity(size.Disk), quantity(free)))
		default:
			free -= size.Disk
			kept = append(kept, v)
		}
	}
	return kept, skipped, nil
}

func quantity(n int64) string {
	return resource.NewQuantity(n, resource.BinarySI).String()
}

// quobyteHandles returns the CSI handles of the pod's Quobyte claims, or its first unbound claim.
func (r *Prewarm) quobyteHandles(ctx context.Context, pod *corev1.Pod) (handles []string, unbound string, err error) {
	mounted := claimNames(pod)
	for _, claim := range webhook.ParseClaims(pod.Annotations[r.claimsAnnotation()]) {
		if !slices.Contains(mounted, claim) {
			continue
		}
		handle, bound, err := claimVolume(ctx, r.Client, pod.Namespace, claim, r.Driver)
		if err != nil || !bound {
			return nil, claim, err
		}
		if handle != "" {
			handles = append(handles, handle)
		}
	}
	return handles, "", nil
}

// prewarm labels the volumes and starts a task for those no task is moving yet.
func (r *Prewarm) prewarm(ctx context.Context, pod *corev1.Pod, volumes []string) (ctrl.Result, error) {
	labels := quobyte.Labels{}
	for _, v := range volumes {
		labels[v] = map[string]string{r.LabelName: r.LabelValue, OwnerLabel: r.Prefix}
	}
	if err := r.Quobyte.SetLabels(ctx, labels); err != nil {
		return r.quobyteError(ctx, pod, fmt.Errorf("labelling volumes: %w", err))
	}

	// Moving can take hours, so pods share pending tasks; after a failure the next pod starts a new one.
	pending, err := r.Quobyte.PendingPlacements(ctx)
	if err != nil {
		return r.quobyteError(ctx, pod, fmt.Errorf("listing placement tasks: %w", err))
	}
	var tasks, unmoved []string
	for _, v := range volumes {
		id, ok := pending[v]
		switch {
		case !ok:
			unmoved = append(unmoved, v)
		case !slices.Contains(tasks, id):
			tasks = append(tasks, id)
		}
	}
	shared := len(tasks)
	if len(unmoved) > 0 {
		id, err := r.Quobyte.EnforcePlacement(ctx, unmoved)
		if err != nil {
			return r.quobyteError(ctx, pod, fmt.Errorf("starting placement task: %w", err))
		}
		metrics.PlacementTasks.WithLabelValues("started").Inc()
		tasks = append(tasks, id)
	}
	orig := pod.DeepCopy()
	pod.Annotations[r.taskAnnotation()] = strings.Join(tasks, ",")
	if err := r.Patch(ctx, pod, client.MergeFrom(orig)); err != nil {
		return ctrl.Result{}, err
	}
	metrics.PlacementTasks.WithLabelValues("shared").Add(float64(shared))
	r.Recorder.Eventf(pod, corev1.EventTypeNormal, "Prewarming", "moving %d volume(s) to flash, task %s", len(volumes), strings.Join(tasks, ", "))
	return ctrl.Result{RequeueAfter: r.Poll}, nil
}

// wait releases the pod once all its tasks are done.
func (r *Prewarm) wait(ctx context.Context, pod *corev1.Pod, ids []string) (ctrl.Result, error) {
	for _, id := range ids {
		state, reason, err := r.Quobyte.Task(ctx, id)
		switch {
		case err != nil:
			return r.quobyteError(ctx, pod, fmt.Errorf("checking task %s: %w", id, err))
		case state == quobyte.TaskFailed:
			return r.release(ctx, pod, corev1.EventTypeWarning, "PrewarmFailed",
				fmt.Sprintf("task %s %s, starting anyway", id, reason))
		case state != quobyte.TaskFinished:
			return ctrl.Result{RequeueAfter: r.Poll}, nil
		}
	}
	return r.release(ctx, pod, corev1.EventTypeNormal, "Prewarmed", "volumes are on flash")
}

func claimNames(pod *corev1.Pod) []string {
	var names []string
	for _, v := range pod.Spec.Volumes {
		if v.PersistentVolumeClaim != nil {
			names = append(names, v.PersistentVolumeClaim.ClaimName)
		}
	}
	return names
}

// claimVolume returns the claim's CSI handle, "" if it's gone or not on the driver.
func claimVolume(ctx context.Context, c client.Reader, namespace, name, driver string) (handle string, bound bool, err error) {
	pvc := &corev1.PersistentVolumeClaim{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, pvc); err != nil {
		return "", true, client.IgnoreNotFound(err)
	}
	if pvc.Spec.VolumeName == "" {
		return "", false, nil
	}
	pv := &corev1.PersistentVolume{}
	if err := c.Get(ctx, client.ObjectKey{Name: pvc.Spec.VolumeName}, pv); err != nil {
		return "", true, err
	}
	if pv.Spec.CSI == nil || pv.Spec.CSI.Driver != driver {
		return "", true, nil
	}
	return pv.Spec.CSI.VolumeHandle, true, nil
}

// quobyteError retries at the next poll, not with backoff, so pods start soon after Quobyte is back.
func (r *Prewarm) quobyteError(ctx context.Context, pod *corev1.Pod, err error) (ctrl.Result, error) {
	logf.FromContext(ctx).Error(err, "Quobyte call failed")
	r.Recorder.Event(pod, corev1.EventTypeWarning, "QuobyteError", err.Error())
	return ctrl.Result{RequeueAfter: r.Poll}, nil
}

func (r *Prewarm) release(ctx context.Context, pod *corev1.Pod, eventType, reason, message string) (ctrl.Result, error) {
	orig := pod.DeepCopy()
	pod.Spec.SchedulingGates = slices.DeleteFunc(pod.Spec.SchedulingGates, func(g corev1.PodSchedulingGate) bool {
		return g.Name == r.gate()
	})
	// A stale patch must fail, not put back a gate another controller removed.
	if err := r.Patch(ctx, pod, client.MergeFromWithOptions(orig, client.MergeFromWithOptimisticLock{})); err != nil {
		return ctrl.Result{}, err
	}
	r.Recorder.Event(pod, eventType, reason, message)
	metrics.GatedPods.DeleteLabelValues(pod.Namespace, pod.Name)
	metrics.PrewarmDuration.WithLabelValues(reason).Observe(time.Since(pod.CreationTimestamp.Time).Seconds())
	return ctrl.Result{}, nil
}

func (r *Prewarm) hasGate(pod *corev1.Pod) bool {
	return slices.ContainsFunc(pod.Spec.SchedulingGates, func(g corev1.PodSchedulingGate) bool {
		return g.Name == r.gate()
	})
}
