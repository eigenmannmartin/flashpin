package main

import (
	"flag"
	"os"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/eigenmannmartin/flashpin/internal/webhook"
)

// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups="",resources=pods/status,verbs=patch
// +kubebuilder:rbac:groups="",resources=persistentvolumeclaims;persistentvolumes,verbs=get;list;watch
// +kubebuilder:rbac:groups=storage.k8s.io,resources=storageclasses,verbs=get;list;watch
// +kubebuilder:rbac:groups=eigenmannmartin.github.io,resources=flashvolumes,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=eigenmannmartin.github.io,resources=flashvolumes/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=eigenmannmartin.github.io,resources=flashvolumes/finalizers,verbs=update

func main() {
	var metricsAddr, probeAddr, flashLabel, prefix string
	wh := webhook.Options{}
	flag.StringVar(&metricsAddr, "metrics-bind-address", ":8080", "Metrics endpoint address (0 disables).")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "Health probe address.")
	flag.StringVar(&prefix, "prefix", "eigenmannmartin.github.io", "Prefix of the pod annotation (<prefix>/claims) and the scheduling gate it adds (<prefix>/prewarm).")
	flag.StringVar(&flashLabel, "flash-label", "tier=flash", "Quobyte volume label (name=value) that a policy rule maps to flash placement.")
	flag.StringVar(&wh.QuobyteDriver, "quobyte-driver", "csi.quobyte.com", "CSI driver of Quobyte volumes; only claims on it are gated.")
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
	labelName, labelValue, ok := strings.Cut(flashLabel, "=")
	if !ok || labelName == "" || labelValue == "" {
		log.Info("invalid --flash-label, want name=value", "flashLabel", flashLabel)
		os.Exit(1)
	}
	wh.Prefix = prefix

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Metrics:                metricsserver.Options{BindAddress: metricsAddr},
		HealthProbeBindAddress: probeAddr,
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

	log.Info("starting manager", "gate", prefix+"/prewarm", "annotation", prefix+"/claims",
		"flashLabelName", labelName, "flashLabelValue", labelValue)
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		log.Error(err, "manager exited")
		os.Exit(1)
	}
}
