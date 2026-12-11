package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
)

var (
	GatedPods = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "flashpin_gated_pod_created_timestamp_seconds",
		Help: "Creation time of each pod waiting for its volumes.",
	}, []string{"namespace", "pod"})

	PrewarmDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "flashpin_prewarm_duration_seconds",
		Help:    "Time from pod creation until its gate was removed, by event reason.",
		Buckets: prometheus.ExponentialBuckets(1, 2, 13),
	}, []string{"reason"})

	PlacementTasks = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "flashpin_placement_tasks_total",
		Help: "Placement tasks started or shared with a pending one, per pod, and restored by the unpin check.",
	}, []string{"action"})

	VolumesOverLimit = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "flashpin_volumes_over_limit_total",
		Help: "Volumes not moved as they are too large or don't fit on flash, per pod.",
	})

	PinnedVolumes = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "flashpin_pinned_volume",
		Help: "Volumes labelled for flash, as of the last unpin check.",
	}, []string{"volume"})

	UnusedSince = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "flashpin_pinned_volume_unused_since_timestamp_seconds",
		Help: "Since when no pod has used a pinned volume, as of the last unpin check.",
	}, []string{"volume"})

	UnpinnedVolumes = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "flashpin_unpinned_volumes_total",
		Help: "Volumes whose flash label was removed.",
	})

	UnpinChecks = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "flashpin_unpin_checks_total",
		Help: "Unpin checks by result.",
	}, []string{"result"})

	QuobyteRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "flashpin_quobyte_requests_total",
		Help: "Quobyte API calls by method and result.",
	}, []string{"method", "result"})

	QuobyteRequestDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "flashpin_quobyte_request_duration_seconds",
		Help:    "Latency of Quobyte API calls.",
		Buckets: prometheus.DefBuckets,
	}, []string{"method"})
)

func init() {
	ctrlmetrics.Registry.MustRegister(GatedPods, PrewarmDuration, PlacementTasks, VolumesOverLimit,
		PinnedVolumes, UnusedSince, UnpinnedVolumes, UnpinChecks,
		QuobyteRequests, QuobyteRequestDuration)
}

func Result(err error) string {
	if err != nil {
		return "error"
	}
	return "success"
}
