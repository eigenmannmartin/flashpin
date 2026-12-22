package webhook

import (
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	ctrlwebhook "sigs.k8s.io/controller-runtime/pkg/webhook"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

const PodPath = "/mutate-v1-pod"

type Options struct {
	Prefix           string
	ClaimsAnnotation string
	QuobyteDriver    string
	Port             int
	CertDir          string
}

func Setup(mgr manager.Manager, o Options) (healthz.Checker, error) {
	srv := ctrlwebhook.NewServer(ctrlwebhook.Options{Port: o.Port, CertDir: o.CertDir})
	srv.Register(PodPath, &admission.Webhook{Handler: NewPodGater(mgr.GetScheme(), mgr.GetAPIReader(), o.Prefix, o.ClaimsAnnotation, o.QuobyteDriver)})
	if err := mgr.Add(srv); err != nil {
		return nil, err
	}
	return srv.StartedChecker(), nil
}
