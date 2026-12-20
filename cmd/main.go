package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/validation"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/eigenmannmartin/flashpin/internal/controller"
	"github.com/eigenmannmartin/flashpin/internal/quobyte"
	"github.com/eigenmannmartin/flashpin/internal/webhook"
)

// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups="",resources=pods/status,verbs=patch
// +kubebuilder:rbac:groups="",resources=persistentvolumeclaims;persistentvolumes,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch
// +kubebuilder:rbac:groups=storage.k8s.io,resources=storageclasses,verbs=get;list;watch
// +kubebuilder:rbac:groups=coordination.k8s.io,resources=leases,verbs=get;list;watch;create;update;patch;delete

func main() {
	var metricsAddr, probeAddr, flashLabel, prefix, claimsAnnotation, quobyteAPI string
	var maxWait, unpinAfter time.Duration
	var maxVolumeSize, flashReserve int64 = 10 << 40, 0
	var flashTag string
	var leaderElect bool
	wh := webhook.Options{}
	flag.StringVar(&metricsAddr, "metrics-bind-address", ":8080", "Metrics endpoint address (0 disables).")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "Health probe address.")
	flag.StringVar(&prefix, "prefix", "eigenmannmartin.github.io", "Prefix of the pod annotation (<prefix>/claims) and the scheduling gate it adds (<prefix>/prewarm).")
	flag.StringVar(&claimsAnnotation, "claims-annotation", "", "Pod annotation listing the claims to prewarm; defaults to <prefix>/claims.")
	flag.StringVar(&flashLabel, "flash-label", "tier=flash", "Quobyte volume label (name=value) that a policy rule maps to flash placement.")
	flag.StringVar(&wh.QuobyteDriver, "quobyte-driver", "csi.quobyte.com", "CSI driver of Quobyte volumes; only claims on it are gated.")
	flag.StringVar(&quobyteAPI, "quobyte-api", "", "Quobyte API URL, e.g. http://quobyte-api.quobyte:7860. Credentials are read from QUOBYTE_ACCESS_KEY_ID and QUOBYTE_ACCESS_KEY_SECRET, or QUOBYTE_USER and QUOBYTE_PASSWORD.")
	flag.DurationVar(&maxWait, "max-wait", 30*time.Minute, "How long a pod waits for its volumes at most before it starts anyway.")
	flag.DurationVar(&unpinAfter, "unpin-after", time.Hour, "How long no pod may use a volume before its label is removed again.")
	flag.Func("max-volume-size", "Volumes holding more data than this aren't moved to flash; 0 for no limit.", quantity(&maxVolumeSize))
	flag.StringVar(&flashTag, "flash-device-tag", "", "Tag of the flash devices, e.g. ssd. If set, volumes are only moved if --flash-reserve stays free on them.")
	flag.Func("flash-reserve", "Space, e.g. 1Ti, that must stay free on the flash devices.", quantity(&flashReserve))
	flag.BoolVar(&leaderElect, "leader-elect", true, "Only prewarm and unpin in the replica holding the lease named after the prefix; all replicas serve the webhook.")
	flag.IntVar(&wh.Port, "webhook-port", 9443, "Webhook server port.")
	flag.StringVar(&wh.CertDir, "webhook-cert-dir", "/tmp/k8s-webhook-server/serving-certs", "Directory the webhook serving cert (tls.crt, tls.key) is mounted at.")
	opts := zap.Options{}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()
	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))
	log := ctrl.Log.WithName("setup")

	if errs := validation.IsDNS1123Subdomain(prefix); len(errs) > 0 {
		log.Info("invalid --prefix", "prefix", prefix, "errors", errs)
		os.Exit(1)
	}
	if claimsAnnotation == "" {
		claimsAnnotation = prefix + "/claims"
	}
	if errs := validation.IsQualifiedName(claimsAnnotation); len(errs) > 0 || claimsAnnotation == prefix+"/task" {
		log.Info("invalid --claims-annotation", "claimsAnnotation", claimsAnnotation, "errors", errs)
		os.Exit(1)
	}
	labelName, labelValue, ok := strings.Cut(flashLabel, "=")
	if !ok || labelName == "" || labelValue == "" {
		log.Info("invalid --flash-label, want name=value", "flashLabel", flashLabel)
		os.Exit(1)
	}
	if maxWait <= 0 || unpinAfter <= 0 {
		log.Info("--max-wait and --unpin-after must be positive", "maxWait", maxWait, "unpinAfter", unpinAfter)
		os.Exit(1)
	}
	if u, err := url.ParseRequestURI(quobyteAPI); err != nil || u.Host == "" {
		log.Info("invalid --quobyte-api, want an http(s) URL", "quobyteAPI", quobyteAPI)
		os.Exit(1)
	}
	user, password, err := quobyte.Credentials(os.Getenv)
	if err != nil {
		log.Error(err, "no Quobyte credentials")
		os.Exit(1)
	}
	wh.Prefix = prefix
	wh.ClaimsAnnotation = claimsAnnotation

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Metrics:                metricsserver.Options{BindAddress: metricsAddr},
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         leaderElect,
		LeaderElectionID:       prefix,
		// The next replica takes over right away instead of after the lease expires.
		LeaderElectionReleaseOnCancel: true,
	})
	if err != nil {
		log.Error(err, "unable to create manager")
		os.Exit(1)
	}
	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		log.Error(err, "unable to add health check")
		os.Exit(1)
	}
	webhookReady, err := webhook.Setup(mgr, wh)
	if err != nil {
		log.Error(err, "unable to set up webhook")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("webhook", webhookReady); err != nil {
		log.Error(err, "unable to add ready check")
		os.Exit(1)
	}
	q := quobyte.New(quobyteAPI, user, password)
	if err := mgr.AddReadyzCheck("quobyte", quobyteReady(q)); err != nil {
		log.Error(err, "unable to add ready check")
		os.Exit(1)
	}
	err = (&controller.Prewarm{
		Client:     mgr.GetClient(),
		Quobyte:    q,
		Recorder:   mgr.GetEventRecorderFor("flashpin"),
		Prefix:     prefix,
		Driver:     wh.QuobyteDriver,
		LabelName:  labelName,
		LabelValue: labelValue,
		MaxWait:    maxWait,
		Poll:       5 * time.Second,

		ClaimsAnnotation: claimsAnnotation,

		MaxVolumeSize: maxVolumeSize,
		FlashTag:      flashTag,
		FlashReserve:  flashReserve,
	}).SetupWithManager(mgr)
	if err != nil {
		log.Error(err, "unable to set up prewarm controller")
		os.Exit(1)
	}
	err = mgr.Add(&controller.Unpin{
		Client:     mgr.GetClient(),
		APIReader:  mgr.GetAPIReader(),
		Informers:  mgr.GetCache(),
		Quobyte:    q,
		Prefix:     prefix,
		Driver:     wh.QuobyteDriver,
		LabelName:  labelName,
		LabelValue: labelValue,
		After:      unpinAfter,
	})
	if err != nil {
		log.Error(err, "unable to set up unpin")
		os.Exit(1)
	}

	log.Info("starting manager", "gate", prefix+"/prewarm", "annotation", claimsAnnotation,
		"flashLabelName", labelName, "flashLabelValue", labelValue, "quobyteAPI", quobyteAPI)
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		log.Error(err, "manager exited")
		os.Exit(1)
	}
}

// quobyteReady keeps the operator unready while Quobyte can't be reached with
// its credentials, so its webhook doesn't gate pods it can't prewarm. Until it
// passed once, it also checks the user may read what the operator needs.
func quobyteReady(q quobyte.Client) healthz.Checker {
	var failing, checked atomic.Bool
	log := ctrl.Log.WithName("quobyte")
	return func(req *http.Request) error {
		// Shorter than the probe's timeout, so the error says why.
		ctx, cancel := context.WithTimeout(req.Context(), 3*time.Second)
		defer cancel()
		err := q.Ping(ctx)
		if err == nil && !checked.Load() {
			err = checkAccess(ctx, q)
			checked.Store(err == nil)
		}
		if err != nil && !failing.Swap(true) {
			log.Error(err, "Quobyte not ready")
		}
		if err == nil && failing.Swap(false) {
			log.Info("Quobyte ready")
		}
		return err
	}
}

func checkAccess(ctx context.Context, q quobyte.Client) error {
	if _, err := q.VolumeLabels(ctx); err != nil {
		return fmt.Errorf("user can't read volume labels: %w", err)
	}
	if _, err := q.PendingPlacements(ctx); err != nil {
		return fmt.Errorf("user can't list tasks: %w", err)
	}
	return nil
}

// quantity parses a size like 10Ti into bytes.
func quantity(dst *int64) func(string) error {
	return func(s string) error {
		q, err := resource.ParseQuantity(s)
		if err != nil {
			return err
		}
		if q.Sign() < 0 {
			return fmt.Errorf("%s is negative", s)
		}
		*dst = q.Value()
		return nil
	}
}
