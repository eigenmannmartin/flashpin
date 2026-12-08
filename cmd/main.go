// Command manager runs the Quobyte flash-pin operator.
package main

import (
	"flag"
	"os"

	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	flashv1 "github.com/eigenmannmartin/quobyte-flashpin-operator/api/v1alpha1"
	"github.com/eigenmannmartin/quobyte-flashpin-operator/internal/controller"
	"github.com/eigenmannmartin/quobyte-flashpin-operator/internal/quobyte"
)

func main() {
	var metricsAddr, probeAddr string
	var leaderElect bool
	flag.StringVar(&metricsAddr, "metrics-bind-address", ":8080", "Metrics endpoint address (0 disables).")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "Health probe address.")
	flag.BoolVar(&leaderElect, "leader-elect", false, "Enable leader election (only needed with >1 replica).")
	opts := zap.Options{}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()
	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))
	log := ctrl.Log.WithName("setup")

	cfg, err := controller.ConfigFromEnv()
	if err != nil {
		log.Error(err, "invalid configuration")
		os.Exit(1)
	}
	apiURL, user, pass := os.Getenv("QUOBYTE_API_URL"), os.Getenv("QUOBYTE_ADMIN_USER"), os.Getenv("QUOBYTE_ADMIN_PASSWORD")
	if apiURL == "" || user == "" || pass == "" {
		log.Error(nil, "QUOBYTE_API_URL, QUOBYTE_ADMIN_USER and QUOBYTE_ADMIN_PASSWORD are required")
		os.Exit(1)
	}

	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(flashv1.AddToScheme(scheme))

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: metricsAddr},
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         leaderElect,
		LeaderElectionID:       "quobyte-flashpin-operator.hpc.unisg.ch",
	})
	if err != nil {
		log.Error(err, "unable to create manager")
		os.Exit(1)
	}

	qb := quobyte.New(apiURL, user, pass)
	if err := (&controller.FlashVolumeReconciler{Client: mgr.GetClient(), Quobyte: qb, Config: cfg}).SetupWithManager(mgr); err != nil {
		log.Error(err, "unable to set up FlashVolume controller")
		os.Exit(1)
	}
	if err := (&controller.VolumeFlashPinReconciler{Client: mgr.GetClient(), APIReader: mgr.GetAPIReader(), Config: cfg}).SetupWithManager(mgr); err != nil {
		log.Error(err, "unable to set up VolumeFlashPin controller")
		os.Exit(1)
	}
	utilruntime.Must(mgr.AddHealthzCheck("healthz", healthz.Ping))
	utilruntime.Must(mgr.AddReadyzCheck("readyz", healthz.Ping))

	log.Info("starting manager", "config", cfg)
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		log.Error(err, "manager exited")
		os.Exit(1)
	}
}
