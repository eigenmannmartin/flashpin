package controller

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/eigenmannmartin/flashpin/internal/metrics"
	"github.com/eigenmannmartin/flashpin/internal/quobyte"
)

// pinned are the labels Prewarm sets.
var pinned = map[string]string{"flashpin": prefix, "tier": "flash"}

const (
	prefix = "eigenmannmartin.github.io"
	gate   = prefix + "/prewarm"
	driver = "csi.quobyte.com"
)

type fakeQuobyte struct {
	labels  quobyte.Labels
	sizes   map[string]int64 // data; replicas take three times that on disk
	free    int64
	pending map[string]string
	started [][]string
	state   quobyte.TaskState
	failAt  string
}

var errAPI = errors.New("connection refused")

func (f *fakeQuobyte) VolumeUUID(ctx context.Context, handle string) (string, error) {
	switch f.failAt {
	case "resolve":
		return "", errAPI
	case "hang":
		<-ctx.Done()
		return "", ctx.Err()
	}
	return strings.Split(handle, "|")[1], nil
}

func (f *fakeQuobyte) SetLabels(_ context.Context, labels quobyte.Labels) error {
	if f.failAt == "label" {
		return errAPI
	}
	for v, l := range labels {
		if f.labels[v] == nil {
			f.labels[v] = map[string]string{}
		}
		maps.Copy(f.labels[v], l)
	}
	return nil
}

func (f *fakeQuobyte) DeleteLabels(_ context.Context, names map[string][]string) error {
	if f.failAt == "unlabel" {
		return errAPI
	}
	for v, n := range names {
		for _, name := range n {
			delete(f.labels[v], name)
		}
		if len(f.labels[v]) == 0 {
			delete(f.labels, v)
		}
	}
	return nil
}

func (f *fakeQuobyte) VolumeLabels(context.Context) (quobyte.Labels, error) {
	if f.failAt == "list" {
		return nil, errAPI
	}
	labels := quobyte.Labels{}
	for v, l := range f.labels {
		labels[v] = maps.Clone(l)
	}
	return labels, nil
}

func (f *fakeQuobyte) Ping(context.Context) error { return nil }

func (f *fakeQuobyte) VolumeSizes(_ context.Context, volumes []string) (map[string]quobyte.VolumeSize, error) {
	if f.failAt == "size" {
		return nil, errAPI
	}
	sizes := map[string]quobyte.VolumeSize{}
	for _, v := range volumes {
		sizes[v] = quobyte.VolumeSize{Data: f.sizes[v], Disk: 3 * f.sizes[v]}
	}
	return sizes, nil
}

func (f *fakeQuobyte) FreeSpace(_ context.Context, tag string) (int64, error) {
	if f.failAt == "free" || tag != "ssd" {
		return 0, errAPI
	}
	return f.free, nil
}

func (f *fakeQuobyte) PendingPlacements(context.Context) (map[string]string, error) {
	if f.failAt == "pending" {
		return nil, errAPI
	}
	return f.pending, nil
}

func (f *fakeQuobyte) EnforcePlacement(_ context.Context, volumes []string) (string, error) {
	if f.failAt == "start" {
		return "", errAPI
	}
	f.started = append(f.started, volumes)
	return "7", nil
}

func (f *fakeQuobyte) Task(_ context.Context, id string) (quobyte.TaskState, string, error) {
	switch id {
	case "5":
		return quobyte.TaskFinished, "", nil
	case "7":
		return f.state, "FAILED: device gone", nil
	}
	return "", "", errors.New("unknown task")
}

func claim(name, pv string) *corev1.PersistentVolumeClaim {
	return &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
		Spec:       corev1.PersistentVolumeClaimSpec{VolumeName: pv},
	}
}

func volume(name, csiDriver, handle string) *corev1.PersistentVolume {
	return &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: corev1.PersistentVolumeSpec{
			PersistentVolumeSource: corev1.PersistentVolumeSource{
				CSI: &corev1.CSIPersistentVolumeSource{Driver: csiDriver, VolumeHandle: handle},
			},
			ClaimRef: &corev1.ObjectReference{Namespace: "default", Name: strings.TrimPrefix(name, "pv-")},
		},
	}
}

type pod struct {
	claims  string
	mounted []string
	task    string
	age     time.Duration
	noGate  bool
}

func (p pod) build() *corev1.Pod {
	out := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Name: "train", Namespace: "default",
		Annotations:       map[string]string{prefix + "/claims": p.claims},
		CreationTimestamp: metav1.NewTime(time.Now().Add(-p.age)),
	}}
	if p.task != "" {
		out.Annotations[prefix+"/task"] = p.task
	}
	if !p.noGate {
		out.Spec.SchedulingGates = []corev1.PodSchedulingGate{{Name: "example.com/other"}, {Name: gate}}
	}
	for _, c := range p.mounted {
		out.Spec.Volumes = append(out.Spec.Volumes, corev1.Volume{
			Name:         c,
			VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: c}},
		})
	}
	return out
}

// series maps the label values of each series to its value, or its count for histograms.
func series(c prometheus.Collector) map[string]float64 {
	ch := make(chan prometheus.Metric, 100)
	c.Collect(ch)
	close(ch)
	out := map[string]float64{}
	for m := range ch {
		d := &dto.Metric{}
		_ = m.Write(d)
		var values []string
		for _, l := range d.Label {
			values = append(values, l.GetValue())
		}
		switch {
		case d.Gauge != nil:
			out[strings.Join(values, "/")] = d.Gauge.GetValue()
		case d.Counter != nil:
			out[strings.Join(values, "/")] = d.Counter.GetValue()
		case d.Histogram != nil:
			out[strings.Join(values, "/")] = float64(d.Histogram.GetSampleCount())
		}
	}
	return out
}

// result is the state after one reconcile.
type result struct {
	gated   bool
	task    string
	labels  quobyte.Labels
	started [][]string
	shared  int
	requeue bool
	events  []string
	err     bool
}

func TestPrewarm(t *testing.T) {
	const gi = int64(1) << 30
	tests := []struct {
		name    string
		pod     pod
		labels  quobyte.Labels
		sizes   map[string]int64
		maxSize int64
		free    int64 // on flash; checked if set
		pending map[string]string
		state   quobyte.TaskState
		failAt  string
		want    result
	}{
		{
			name: "starts a task for the quobyte volumes",
			pod:  pod{claims: "dataset,models,scratch,gone,unmounted", mounted: []string{"dataset", "models", "scratch", "gone"}},
			want: result{gated: true, task: "7", requeue: true, events: []string{"Prewarming"},
				labels:  quobyte.Labels{"vol-dataset": pinned, "vol-models": pinned},
				started: [][]string{{"vol-dataset", "vol-models"}},
			},
		},
		{
			name: "same volume listed twice",
			pod:  pod{claims: "dataset,alias", mounted: []string{"dataset", "alias"}},
			want: result{gated: true, task: "7", requeue: true, events: []string{"Prewarming"},
				labels:  quobyte.Labels{"vol-dataset": pinned},
				started: [][]string{{"vol-dataset"}},
			},
		},
		{
			name:    "shares the task already moving a volume",
			pod:     pod{claims: "dataset,models", mounted: []string{"dataset", "models"}},
			pending: map[string]string{"vol-dataset": "5", "vol-other": "6"},
			want: result{gated: true, task: "5,7", shared: 1, requeue: true, events: []string{"Prewarming"},
				labels:  quobyte.Labels{"vol-dataset": pinned, "vol-models": pinned},
				started: [][]string{{"vol-models"}},
			},
		},
		{
			name:    "all volumes already moving",
			pod:     pod{claims: "dataset", mounted: []string{"dataset"}},
			pending: map[string]string{"vol-dataset": "5"},
			want: result{gated: true, task: "5", shared: 1, requeue: true, events: []string{"Prewarming"},
				labels: quobyte.Labels{"vol-dataset": pinned},
			},
		},
		{
			name:   "pending tasks can't be listed",
			pod:    pod{claims: "dataset", mounted: []string{"dataset"}},
			failAt: "pending",
			want:   result{gated: true, labels: quobyte.Labels{"vol-dataset": pinned}, requeue: true, events: []string{"QuobyteError"}},
		},
		{
			name:  "waits for all tasks",
			pod:   pod{claims: "dataset,models", mounted: []string{"dataset", "models"}, task: "5,7"},
			state: quobyte.TaskRunning,
			want:  result{gated: true, task: "5,7", requeue: true},
		},
		{
			name:  "all tasks finished",
			pod:   pod{claims: "dataset,models", mounted: []string{"dataset", "models"}, task: "5,7"},
			state: quobyte.TaskFinished,
			want:  result{task: "5,7", events: []string{"Prewarmed"}},
		},
		{
			name:  "one of the tasks failed",
			pod:   pod{claims: "dataset,models", mounted: []string{"dataset", "models"}, task: "5,7"},
			state: quobyte.TaskFailed,
			want:  result{task: "5,7", events: []string{"PrewarmFailed"}},
		},
		{
			name: "waits for an unbound claim",
			pod:  pod{claims: "dataset,pending", mounted: []string{"dataset", "pending"}},
			want: result{gated: true, requeue: true},
		},
		{
			name: "no quobyte volumes",
			pod:  pod{claims: "scratch", mounted: []string{"scratch"}},
			want: result{events: []string{"Prewarmed"}},
		},
		{
			name:  "task still running",
			pod:   pod{claims: "dataset", mounted: []string{"dataset"}, task: "7"},
			state: quobyte.TaskRunning,
			want:  result{gated: true, task: "7", requeue: true},
		},
		{
			name:  "task finished",
			pod:   pod{claims: "dataset", mounted: []string{"dataset"}, task: "7"},
			state: quobyte.TaskFinished,
			want:  result{task: "7", events: []string{"Prewarmed"}},
		},
		{
			name:  "task failed",
			pod:   pod{claims: "dataset", mounted: []string{"dataset"}, task: "7"},
			state: quobyte.TaskFailed,
			want:  result{task: "7", events: []string{"PrewarmFailed"}},
		},
		{
			name: "task lookup fails",
			pod:  pod{claims: "dataset", mounted: []string{"dataset"}, task: "8"},
			want: result{gated: true, task: "8", requeue: true, events: []string{"QuobyteError"}},
		},
		{
			name:   "volume can't be resolved",
			pod:    pod{claims: "dataset", mounted: []string{"dataset"}},
			failAt: "resolve",
			want:   result{gated: true, requeue: true, events: []string{"QuobyteError"}},
		},
		{
			name:   "label can't be set",
			pod:    pod{claims: "dataset", mounted: []string{"dataset"}},
			failAt: "label",
			want:   result{gated: true, requeue: true, events: []string{"QuobyteError"}},
		},
		{
			name:   "task can't be started",
			pod:    pod{claims: "dataset", mounted: []string{"dataset"}},
			failAt: "start",
			want:   result{gated: true, labels: quobyte.Labels{"vol-dataset": pinned}, requeue: true, events: []string{"QuobyteError"}},
		},
		{
			name:   "quobyte hangs until the deadline",
			pod:    pod{claims: "dataset", mounted: []string{"dataset"}, age: 30*time.Minute - 2*time.Second},
			failAt: "hang",
			want:   result{gated: true, requeue: true, events: []string{"QuobyteError"}},
		},
		{
			name: "claim bound to a missing pv",
			pod:  pod{claims: "dangling", mounted: []string{"dangling"}},
			want: result{gated: true, err: true},
		},
		{
			name: "waited too long",
			pod:  pod{claims: "dataset", mounted: []string{"dataset"}, task: "7", age: time.Hour},
			want: result{task: "7", events: []string{"PrewarmTimeout"}},
		},
		{
			name:    "volume over the size limit is not moved",
			pod:     pod{claims: "dataset,models", mounted: []string{"dataset", "models"}},
			sizes:   map[string]int64{"vol-dataset": 2048 * gi, "vol-models": gi},
			maxSize: 1024 * gi,
			want: result{gated: true, task: "7", requeue: true, events: []string{"OverLimit", "Prewarming"},
				labels:  quobyte.Labels{"vol-models": pinned},
				started: [][]string{{"vol-models"}},
			},
		},
		{
			name:    "all volumes over the size limit",
			pod:     pod{claims: "dataset", mounted: []string{"dataset"}},
			sizes:   map[string]int64{"vol-dataset": 2048 * gi},
			maxSize: 1024 * gi,
			want:    result{events: []string{"OverLimit"}},
		},
		{
			name:  "only what fits on flash is moved",
			pod:   pod{claims: "dataset,models", mounted: []string{"dataset", "models"}},
			sizes: map[string]int64{"vol-dataset": 4 * gi, "vol-models": gi},
			free:  12 * gi,
			want: result{gated: true, task: "7", requeue: true, events: []string{"OverLimit", "Prewarming"},
				labels:  quobyte.Labels{"vol-models": pinned},
				started: [][]string{{"vol-models"}},
			},
		},
		{
			name:   "volumes already on flash need no space",
			pod:    pod{claims: "dataset", mounted: []string{"dataset"}},
			labels: quobyte.Labels{"vol-dataset": pinned},
			sizes:  map[string]int64{"vol-dataset": 4 * gi},
			free:   gi,
			want: result{gated: true, task: "7", requeue: true, events: []string{"Prewarming"},
				labels:  quobyte.Labels{"vol-dataset": pinned},
				started: [][]string{{"vol-dataset"}},
			},
		},
		{
			name:  "nothing fits on flash",
			pod:   pod{claims: "dataset", mounted: []string{"dataset"}},
			sizes: map[string]int64{"vol-dataset": 4 * gi},
			free:  12 * gi,
			want:  result{events: []string{"OverLimit"}},
		},
		{
			name:   "free space can't be read",
			pod:    pod{claims: "dataset", mounted: []string{"dataset"}},
			free:   gi,
			failAt: "free",
			want:   result{gated: true, requeue: true, events: []string{"QuobyteError"}},
		},
		{
			name:    "sizes can't be read",
			pod:     pod{claims: "dataset", mounted: []string{"dataset"}},
			maxSize: 1024 * gi,
			failAt:  "size",
			want:    result{gated: true, requeue: true, events: []string{"QuobyteError"}},
		},
		{
			name: "pod without gate",
			pod:  pod{claims: "dataset", mounted: []string{"dataset"}, noGate: true},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := fake.NewClientBuilder().WithObjects(
				tt.pod.build(),
				claim("dataset", "pv-dataset"),
				claim("alias", "pv-dataset"),
				claim("models", "pv-models"),
				claim("scratch", "pv-scratch"),
				claim("pending", ""),
				claim("dangling", "pv-gone"),
				volume("pv-dataset", driver, "tenant|vol-dataset"),
				volume("pv-models", driver, "tenant|vol-models"),
				volume("pv-scratch", "rancher.io/local-path", "local"),
			).Build()
			q := &fakeQuobyte{labels: quobyte.Labels{}, sizes: tt.sizes, free: tt.free, pending: tt.pending, state: tt.state, failAt: tt.failAt}
			for v, l := range tt.labels {
				q.labels[v] = maps.Clone(l)
			}
			events := record.NewFakeRecorder(10)
			r := &Prewarm{
				Client: c, Quobyte: q, Recorder: events,
				Prefix: prefix, Driver: driver, LabelName: "tier", LabelValue: "flash",
				MaxWait: 30 * time.Minute, Poll: time.Second,
				MaxVolumeSize: tt.maxSize,
			}
			if tt.free > 0 {
				r.FlashTag, r.FlashReserve = "ssd", gi
			}

			metrics.GatedPods.Reset()
			metrics.PrewarmDuration.Reset()
			started := testutil.ToFloat64(metrics.PlacementTasks.WithLabelValues("started"))
			shared := testutil.ToFloat64(metrics.PlacementTasks.WithLabelValues("shared"))

			res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "default", Name: "train"}})

			after := &corev1.Pod{}
			if err := c.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: "train"}, after); err != nil {
				t.Fatal(err)
			}
			var reasons []string
			for len(events.Events) > 0 {
				reasons = append(reasons, strings.Fields(<-events.Events)[1])
			}
			got := result{
				gated:   r.hasGate(after),
				task:    after.Annotations[prefix+"/task"],
				labels:  q.labels,
				started: q.started,
				shared:  int(testutil.ToFloat64(metrics.PlacementTasks.WithLabelValues("shared")) - shared),
				requeue: res.RequeueAfter > 0,
				events:  reasons,
				err:     err != nil,
			}
			if tt.want.labels == nil {
				tt.want.labels = quobyte.Labels{}
			}
			if got.gated != tt.want.gated || got.task != tt.want.task || got.shared != tt.want.shared || got.requeue != tt.want.requeue || got.err != tt.want.err ||
				!reflect.DeepEqual(got.labels, tt.want.labels) || !slices.EqualFunc(got.started, tt.want.started, slices.Equal) ||
				!slices.Equal(got.events, tt.want.events) {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
			if !tt.pod.noGate && !slices.ContainsFunc(after.Spec.SchedulingGates, func(g corev1.PodSchedulingGate) bool {
				return g.Name == "example.com/other"
			}) {
				t.Error("removed a gate that isn't ours")
			}

			wantGated, wantDone := map[string]float64{}, map[string]float64{}
			switch {
			case got.gated:
				wantGated["default/train"] = float64(after.CreationTimestamp.Unix())
			case !tt.pod.noGate:
				wantDone[got.events[len(got.events)-1]] = 1
			}
			if g := series(metrics.GatedPods); !maps.Equal(g, wantGated) {
				t.Errorf("gated pods %v, want %v", g, wantGated)
			}
			if d := series(metrics.PrewarmDuration); !maps.Equal(d, wantDone) {
				t.Errorf("prewarm durations %v, want %v", d, wantDone)
			}
			if n := testutil.ToFloat64(metrics.PlacementTasks.WithLabelValues("started")) - started; int(n) != len(tt.want.started) {
				t.Errorf("%v tasks started, want %d", n, len(tt.want.started))
			}
		})
	}
}

func TestPrewarmClaimsAnnotation(t *testing.T) {
	const custom = "hpc.unisg.ch/prewarm"
	for _, tt := range []struct {
		name        string
		annotations map[string]string
		want        [][]string
	}{
		{name: "reads the configured annotation", annotations: map[string]string{custom: "dataset,models"}, want: [][]string{{"vol-dataset", "vol-models"}}},
		{name: "ignores the default annotation", annotations: map[string]string{prefix + "/claims": "dataset"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := pod{mounted: []string{"dataset", "models"}}.build()
			p.Annotations = tt.annotations
			c := fake.NewClientBuilder().WithObjects(
				p,
				claim("dataset", "pv-dataset"),
				claim("models", "pv-models"),
				volume("pv-dataset", driver, "tenant|vol-dataset"),
				volume("pv-models", driver, "tenant|vol-models"),
			).Build()
			q := &fakeQuobyte{labels: quobyte.Labels{}}
			r := &Prewarm{
				Client: c, Quobyte: q, Recorder: record.NewFakeRecorder(10),
				Prefix: prefix, ClaimsAnnotation: custom, Driver: driver, LabelName: "tier", LabelValue: "flash",
				MaxWait: 30 * time.Minute, Poll: time.Second,
			}
			if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "default", Name: "train"}}); err != nil {
				t.Fatal(err)
			}
			if !slices.EqualFunc(q.started, tt.want, slices.Equal) {
				t.Errorf("started %v, want %v", q.started, tt.want)
			}
		})
	}
}

func TestPrewarmPodGone(t *testing.T) {
	metrics.GatedPods.WithLabelValues("default", "gone").Set(1)
	r := &Prewarm{Client: fake.NewClientBuilder().Build(), Prefix: prefix}
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "default", Name: "gone"}})
	if err != nil || res.RequeueAfter != 0 {
		t.Errorf("got %+v, %v", res, err)
	}
	if g := series(metrics.GatedPods); g["default/gone"] != 0 {
		t.Errorf("gated pods %v after the pod is gone", g)
	}
}
