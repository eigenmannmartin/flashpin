package controller

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
	corev1 "k8s.io/api/core/v1"
	toolscache "k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/eigenmannmartin/flashpin/internal/metrics"
	"github.com/eigenmannmartin/flashpin/internal/quobyte"
)

const (
	// OwnerLabel marks the volumes an operator labelled; its value is the prefix.
	OwnerLabel = "flashpin"
	// UnusedSinceLabel holds the unix time since when no pod has used the volume.
	UnusedSinceLabel = "flashpin-unused-since"
)

// Unpin removes the labels of volumes no pod has used for After, timed by labels in Quobyte,
// and puts the flash label back on volumes still in use that lost it.
type Unpin struct {
	client.Client
	// APIReader rechecks pods before labels are removed, as the cache may lag.
	APIReader client.Reader
	Informers cache.Informers
	Quobyte   quobyte.Client

	Prefix     string
	Driver     string
	LabelName  string
	LabelValue string
	After      time.Duration

	mu    sync.Mutex
	ended map[string]time.Time // CSI handle -> when its last pod ended
}

// Start checks every After/4 (at most 10m) and notes pod ends, so short pods count too.
func (r *Unpin) Start(ctx context.Context) error {
	informer, err := r.Informers.GetInformer(ctx, &corev1.Pod{})
	if err != nil {
		return err
	}
	_, err = informer.AddEventHandler(toolscache.ResourceEventHandlerFuncs{
		UpdateFunc: func(old, obj any) {
			if pod, ok := obj.(*corev1.Pod); ok && finished(pod) && !finished(old.(*corev1.Pod)) {
				r.podEnded(ctx, pod, time.Now())
			}
		},
		DeleteFunc: func(obj any) {
			if d, ok := obj.(toolscache.DeletedFinalStateUnknown); ok {
				obj = d.Obj
			}
			if pod, ok := obj.(*corev1.Pod); ok {
				r.podEnded(ctx, pod, time.Now())
			}
		},
	})
	if err != nil {
		return err
	}

	ticker := time.NewTicker(min(r.After/4, 10*time.Minute))
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := r.Sweep(ctx, time.Now()); err != nil {
				logf.FromContext(ctx).Error(err, "unpin check failed")
			}
		}
	}
}

func finished(pod *corev1.Pod) bool {
	return pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed
}

func (r *Unpin) podEnded(ctx context.Context, pod *corev1.Pod, at time.Time) {
	for _, claim := range claimNames(pod) {
		handle, _, err := claimVolume(ctx, r.Client, pod.Namespace, claim, r.Driver)
		if err != nil || handle == "" {
			continue
		}
		r.noteEnded(map[string]time.Time{handle: at})
	}
}

func (r *Unpin) noteEnded(ended map[string]time.Time) {
	if len(ended) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ended == nil {
		r.ended = map[string]time.Time{}
	}
	for handle, at := range ended {
		if at.After(r.ended[handle]) {
			r.ended[handle] = at
		}
	}
}

// Sweep removes nothing if it can't tell which volumes are in use.
func (r *Unpin) Sweep(ctx context.Context, now time.Time) error {
	r.mu.Lock()
	endedHandles := r.ended
	r.ended = nil
	r.mu.Unlock()
	err := r.sweep(ctx, now, endedHandles)
	if err != nil {
		r.noteEnded(endedHandles)
	}
	metrics.UnpinChecks.WithLabelValues(metrics.Result(err)).Inc()
	return err
}

func (r *Unpin) sweep(ctx context.Context, now time.Time, endedHandles map[string]time.Time) error {
	labels, err := r.Quobyte.VolumeLabels(ctx)
	if err != nil {
		return err
	}
	pending, err := r.Quobyte.PendingPlacements(ctx)
	if err != nil {
		return err
	}
	inUse, err := r.inUse(ctx, r.Client, nil)
	if err != nil {
		return err
	}
	uuids, err := r.resolve(ctx, slices.Collect(maps.Keys(endedHandles)))
	if err != nil {
		return err
	}
	ended := map[string]time.Time{}
	for handle, at := range endedHandles {
		if at.After(ended[uuids[handle]]) {
			ended[uuids[handle]] = at
		}
	}

	mark := quobyte.Labels{}
	unmark := map[string][]string{}
	var expired, restore []string
	pinned := map[string]time.Time{} // volume -> unused since, zero if in use
	for v, l := range labels {
		if l[OwnerLabel] != r.Prefix {
			continue
		}
		since, marked := parseUnix(l[UnusedSinceLabel])
		if inUse[v] || pending[v] != "" {
			pinned[v] = time.Time{}
			if marked {
				unmark[v] = []string{UnusedSinceLabel}
			}
			if l[r.LabelName] != r.LabelValue {
				mark[v] = map[string]string{r.LabelName: r.LabelValue}
				if pending[v] == "" {
					restore = append(restore, v)
				}
			}
			continue
		}
		switch {
		case !marked && !ended[v].IsZero():
			since = ended[v]
		case !marked:
			since = now
		case ended[v].After(since):
			since = ended[v]
		}
		pinned[v] = since
		if now.Sub(since) >= r.After {
			expired = append(expired, v)
		} else if l[UnusedSinceLabel] != formatUnix(since) {
			mark[v] = map[string]string{UnusedSinceLabel: formatUnix(since)}
		}
	}

	if len(expired) > 0 {
		namespaces, err := r.claimNamespaces(ctx, expired)
		if err != nil {
			return err
		}
		inUse, err := r.inUse(ctx, r.APIReader, namespaces)
		if err != nil {
			return err
		}
		for _, v := range expired {
			if !inUse[v] {
				unmark[v] = []string{r.LabelName, OwnerLabel, UnusedSinceLabel}
			}
		}
	}
	if err := r.Quobyte.SetLabels(ctx, mark); err != nil {
		return err
	}
	if len(restore) > 0 {
		slices.Sort(restore)
		id, err := r.Quobyte.EnforcePlacement(ctx, restore)
		if err != nil {
			return err
		}
		metrics.PlacementTasks.WithLabelValues("restored").Inc()
		logf.FromContext(ctx).Info("restored flash label", "volumes", restore, "task", id)
	}
	if err := r.Quobyte.DeleteLabels(ctx, unmark); err != nil {
		return err
	}
	for v, names := range unmark {
		if len(names) > 1 {
			logf.FromContext(ctx).Info("removed flash label", "volume", v)
			metrics.UnpinnedVolumes.Inc()
			delete(pinned, v)
		}
	}
	metrics.PinnedVolumes.Reset()
	metrics.UnusedSince.Reset()
	for v, since := range pinned {
		metrics.PinnedVolumes.WithLabelValues(v).Set(1)
		if !since.IsZero() {
			metrics.UnusedSince.WithLabelValues(v).Set(float64(since.Unix()))
		}
	}
	return nil
}

// inUse returns the volumes of unfinished pods in the namespaces, or in all if nil.
func (r *Unpin) inUse(ctx context.Context, c client.Reader, namespaces []string) (map[string]bool, error) {
	var pods []corev1.Pod
	if namespaces == nil {
		namespaces = []string{""}
	}
	for _, ns := range namespaces {
		list := &corev1.PodList{}
		if err := c.List(ctx, list, client.InNamespace(ns)); err != nil {
			return nil, err
		}
		pods = append(pods, list.Items...)
	}
	var handles []string
	for _, pod := range pods {
		if finished(&pod) {
			continue
		}
		for _, claim := range claimNames(&pod) {
			handle, _, err := claimVolume(ctx, c, pod.Namespace, claim, r.Driver)
			if err != nil {
				return nil, err
			}
			if handle != "" {
				handles = append(handles, handle)
			}
		}
	}
	uuids, err := r.resolve(ctx, handles)
	if err != nil {
		return nil, err
	}
	volumes := map[string]bool{}
	for _, uuid := range uuids {
		volumes[uuid] = true
	}
	return volumes, nil
}

// claimNamespaces returns the namespaces of the claims bound to the volumes.
func (r *Unpin) claimNamespaces(ctx context.Context, volumes []string) ([]string, error) {
	pvs := &corev1.PersistentVolumeList{}
	if err := r.List(ctx, pvs); err != nil {
		return nil, err
	}
	claims := map[string]string{} // CSI handle -> namespace
	for _, pv := range pvs.Items {
		if pv.Spec.CSI != nil && pv.Spec.CSI.Driver == r.Driver && pv.Spec.ClaimRef != nil {
			claims[pv.Spec.CSI.VolumeHandle] = pv.Spec.ClaimRef.Namespace
		}
	}
	uuids, err := r.resolve(ctx, slices.Collect(maps.Keys(claims)))
	if err != nil {
		return nil, err
	}
	namespaces := []string{}
	for handle, ns := range claims {
		if slices.Contains(volumes, uuids[handle]) && !slices.Contains(namespaces, ns) {
			namespaces = append(namespaces, ns)
		}
	}
	return namespaces, nil
}

// resolve looks up several volumes at once.
func (r *Unpin) resolve(ctx context.Context, handles []string) (map[string]string, error) {
	var mu sync.Mutex
	uuids := map[string]string{}
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(8)
	for _, handle := range handles {
		g.Go(func() error {
			uuid, err := r.Quobyte.VolumeUUID(ctx, handle)
			if err != nil {
				return fmt.Errorf("resolving volume %s: %w", handle, err)
			}
			mu.Lock()
			uuids[handle] = uuid
			mu.Unlock()
			return nil
		})
	}
	return uuids, g.Wait()
}

func parseUnix(s string) (time.Time, bool) {
	sec, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(sec, 0), true
}

func formatUnix(t time.Time) string {
	return strconv.FormatInt(t.Unix(), 10)
}
