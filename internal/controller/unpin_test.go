package controller

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/eigenmannmartin/flashpin/internal/metrics"
	"github.com/eigenmannmartin/flashpin/internal/quobyte"
)

func usingPods(pods map[string]corev1.PodPhase) []client.Object {
	var objs []client.Object
	for c, phase := range pods {
		p := pod{mounted: []string{c}, noGate: true}.build()
		p.Name = "uses-" + c
		p.Status.Phase = phase
		objs = append(objs, p)
	}
	return objs
}

func TestUnpinSweep(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	long, recent := now.Add(-2*time.Hour), now.Add(-10*time.Minute)
	unusedSince := func(at time.Time) map[string]string {
		l := maps.Clone(pinned)
		l[UnusedSinceLabel] = formatUnix(at)
		return l
	}

	tests := []struct {
		name    string
		labels  quobyte.Labels
		pods    map[string]corev1.PodPhase // claim -> phase, in the cache
		apiPods map[string]corev1.PodPhase // not in the cache yet
		pending map[string]string
		ended   map[string]time.Time // CSI handle -> when its pod ended
		failAt  string

		want        quobyte.Labels
		wantStarted [][]string
		wantErr     bool
	}{
		{
			name: "in use",
			pods: map[string]corev1.PodPhase{"dataset": corev1.PodRunning},
			want: quobyte.Labels{"vol-dataset": pinned},
		},
		{
			name:   "in use again",
			labels: quobyte.Labels{"vol-dataset": unusedSince(long)},
			pods:   map[string]corev1.PodPhase{"dataset": corev1.PodRunning},
			want:   quobyte.Labels{"vol-dataset": pinned},
		},
		{
			name:   "gated pods count",
			labels: quobyte.Labels{"vol-dataset": unusedSince(long)},
			pods:   map[string]corev1.PodPhase{"dataset": corev1.PodPending},
			want:   quobyte.Labels{"vol-dataset": pinned},
		},
		{
			name: "newly unused",
			want: quobyte.Labels{"vol-dataset": unusedSince(now)},
		},
		{
			name:   "unused for a while",
			labels: quobyte.Labels{"vol-dataset": unusedSince(recent)},
			want:   quobyte.Labels{"vol-dataset": unusedSince(recent)},
		},
		{
			name:   "unused long enough",
			labels: quobyte.Labels{"vol-dataset": unusedSince(long)},
			pods:   map[string]corev1.PodPhase{"dataset": corev1.PodSucceeded},
			want:   quobyte.Labels{},
		},
		{
			name:   "in use through another claim on the same volume",
			labels: quobyte.Labels{"vol-dataset": unusedSince(long)},
			pods:   map[string]corev1.PodPhase{"alias": corev1.PodRunning},
			want:   quobyte.Labels{"vol-dataset": pinned},
		},
		{
			name:   "labelled by another operator",
			labels: quobyte.Labels{"vol-models": {OwnerLabel: "other", "tier": "flash", UnusedSinceLabel: formatUnix(long)}},
			want:   quobyte.Labels{"vol-models": {OwnerLabel: "other", "tier": "flash", UnusedSinceLabel: formatUnix(long)}},
		},
		{
			name:    "still being moved",
			labels:  quobyte.Labels{"vol-dataset": unusedSince(long)},
			pending: map[string]string{"vol-dataset": "5"},
			want:    quobyte.Labels{"vol-dataset": pinned},
		},
		{
			name:    "pod not in the cache yet",
			labels:  quobyte.Labels{"vol-dataset": unusedSince(long)},
			apiPods: map[string]corev1.PodPhase{"dataset": corev1.PodRunning},
			want:    quobyte.Labels{"vol-dataset": unusedSince(long)},
		},
		{
			name:  "pod ended between two checks",
			ended: map[string]time.Time{"tenant|vol-dataset": recent},
			want:  quobyte.Labels{"vol-dataset": unusedSince(recent)},
		},
		{
			name:   "pod ended after the volume was unused",
			labels: quobyte.Labels{"vol-dataset": unusedSince(long)},
			ended:  map[string]time.Time{"tenant|vol-dataset|subdir": recent},
			want:   quobyte.Labels{"vol-dataset": unusedSince(recent)},
		},
		{
			name:        "in use but lost its flash label",
			labels:      quobyte.Labels{"vol-dataset": {OwnerLabel: prefix}},
			pods:        map[string]corev1.PodPhase{"dataset": corev1.PodRunning},
			want:        quobyte.Labels{"vol-dataset": pinned},
			wantStarted: [][]string{{"vol-dataset"}},
		},
		{
			name:        "in use with another flash label value",
			labels:      quobyte.Labels{"vol-dataset": {OwnerLabel: prefix, "tier": "ssd"}},
			pods:        map[string]corev1.PodPhase{"dataset": corev1.PodRunning},
			want:        quobyte.Labels{"vol-dataset": pinned},
			wantStarted: [][]string{{"vol-dataset"}},
		},
		{
			name:    "lost its flash label while being moved",
			labels:  quobyte.Labels{"vol-dataset": {OwnerLabel: prefix}},
			pending: map[string]string{"vol-dataset": "5"},
			want:    quobyte.Labels{"vol-dataset": pinned},
		},
		{
			name:    "placement can't be started after restoring the label",
			labels:  quobyte.Labels{"vol-dataset": {OwnerLabel: prefix}},
			pods:    map[string]corev1.PodPhase{"dataset": corev1.PodRunning},
			failAt:  "start",
			want:    quobyte.Labels{"vol-dataset": pinned},
			wantErr: true,
		},
		{
			name:    "labels can't be listed",
			labels:  quobyte.Labels{"vol-dataset": unusedSince(long)},
			ended:   map[string]time.Time{"tenant|vol-dataset": recent},
			failAt:  "list",
			want:    quobyte.Labels{"vol-dataset": unusedSince(long)},
			wantErr: true,
		},
		{
			name:    "volume can't be resolved",
			labels:  quobyte.Labels{"vol-dataset": unusedSince(long)},
			pods:    map[string]corev1.PodPhase{"dataset": corev1.PodRunning},
			failAt:  "resolve",
			want:    quobyte.Labels{"vol-dataset": unusedSince(long)},
			wantErr: true,
		},
		{
			name:    "label can't be removed",
			labels:  quobyte.Labels{"vol-dataset": unusedSince(long)},
			failAt:  "unlabel",
			want:    quobyte.Labels{"vol-dataset": unusedSince(long)},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cached := append([]client.Object{
				claim("dataset", "pv-dataset"),
				claim("alias", "pv-alias"),
				volume("pv-dataset", driver, "tenant|vol-dataset"),
				volume("pv-alias", driver, "tenant|vol-dataset|subdir"),
			}, usingPods(tt.pods)...)
			all := append(append([]client.Object{}, cached...), usingPods(tt.apiPods)...)

			labels := tt.labels
			if labels == nil {
				labels = quobyte.Labels{"vol-dataset": pinned}
			}
			q := &fakeQuobyte{labels: quobyte.Labels{}, pending: tt.pending, failAt: tt.failAt}
			for v, l := range labels {
				q.labels[v] = maps.Clone(l)
			}
			r := &Unpin{
				Client:    fake.NewClientBuilder().WithObjects(cached...).Build(),
				APIReader: fake.NewClientBuilder().WithObjects(all...).Build(),
				Quobyte:   q,
				Prefix:    prefix, Driver: driver, LabelName: "tier", LabelValue: "flash", After: time.Hour,
			}
			r.noteEnded(tt.ended)
			metrics.PinnedVolumes.Reset()
			metrics.UnusedSince.Reset()
			unpinned := testutil.ToFloat64(metrics.UnpinnedVolumes)
			checks := series(metrics.UnpinChecks)

			err := r.Sweep(context.Background(), now)

			if !reflect.DeepEqual(q.labels, tt.want) || (err != nil) != tt.wantErr {
				t.Errorf("labels %v, err %v; want %v", q.labels, err, tt.want)
			}
			if !slices.EqualFunc(q.started, tt.wantStarted, slices.Equal) {
				t.Errorf("started %v, want %v", q.started, tt.wantStarted)
			}
			if err != nil && !reflect.DeepEqual(r.ended, tt.ended) {
				t.Errorf("ended = %v after a failed check, want %v", r.ended, tt.ended)
			}

			if c := series(metrics.UnpinChecks); c[metrics.Result(err)] != checks[metrics.Result(err)]+1 {
				t.Errorf("checks %v, was %v", c, checks)
			}
			wantPinned, wantUnused, wantUnpinned := map[string]float64{}, map[string]float64{}, 0.0
			for v, l := range labels {
				if l[OwnerLabel] == prefix && tt.want[v] == nil {
					wantUnpinned++
				}
			}
			if err == nil {
				for v, l := range tt.want {
					if l[OwnerLabel] != prefix {
						continue
					}
					wantPinned[v] = 1
					if since, ok := parseUnix(l[UnusedSinceLabel]); ok {
						wantUnused[v] = float64(since.Unix())
					}
				}
			}
			if p := series(metrics.PinnedVolumes); !maps.Equal(p, wantPinned) {
				t.Errorf("pinned volumes %v, want %v", p, wantPinned)
			}
			if u := series(metrics.UnusedSince); !maps.Equal(u, wantUnused) {
				t.Errorf("unused since %v, want %v", u, wantUnused)
			}
			if n := testutil.ToFloat64(metrics.UnpinnedVolumes) - unpinned; n != wantUnpinned {
				t.Errorf("%v volumes unpinned, want %v", n, wantUnpinned)
			}
		})
	}
}

func TestUnpinPodEnded(t *testing.T) {
	r := &Unpin{
		Client: fake.NewClientBuilder().WithObjects(
			claim("dataset", "pv-dataset"), claim("scratch", "pv-scratch"),
			volume("pv-dataset", driver, "tenant|vol-dataset"), volume("pv-scratch", "rancher.io/local-path", "local"),
		).Build(),
		Driver: driver,
	}
	at := time.Unix(1_800_000_000, 0)
	r.podEnded(context.Background(), pod{mounted: []string{"dataset", "scratch", "gone"}}.build(), at)
	r.podEnded(context.Background(), pod{mounted: []string{"dataset"}}.build(), at.Add(-time.Minute))

	if want := map[string]time.Time{"tenant|vol-dataset": at}; !reflect.DeepEqual(r.ended, want) {
		t.Errorf("ended = %v, want %v", r.ended, want)
	}
}
