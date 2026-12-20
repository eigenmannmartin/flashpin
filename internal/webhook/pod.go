package webhook

import (
	"context"
	"fmt"
	"strings"

	"gomodules.xyz/jsonpatch/v2"
	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

type PodGater struct {
	Annotation string
	Gate       string
	Driver     string
	Client     client.Reader
	decoder    admission.Decoder
}

// NewPodGater gates pods listing claims in the annotation, <prefix>/claims if empty.
func NewPodGater(scheme *runtime.Scheme, c client.Reader, prefix, annotation, driver string) *PodGater {
	if annotation == "" {
		annotation = prefix + "/claims"
	}
	return &PodGater{
		Annotation: annotation,
		Gate:       prefix + "/prewarm",
		Driver:     driver,
		Client:     c,
		decoder:    admission.NewDecoder(scheme),
	}
}

func (g *PodGater) Handle(ctx context.Context, req admission.Request) admission.Response {
	log := logf.FromContext(ctx)

	if req.Operation != admissionv1.Create {
		return admission.Allowed("")
	}
	pod := &corev1.Pod{}
	if err := g.decoder.Decode(req, pod); err != nil {
		log.Error(err, "cannot decode pod, allowing it unchanged")
		return admission.Allowed("")
	}

	claims := ParseClaims(pod.Annotations[g.Annotation])
	if len(claims) == 0 {
		return admission.Allowed("")
	}

	volumes := map[string]bool{}
	for _, v := range pod.Spec.Volumes {
		if v.PersistentVolumeClaim != nil {
			volumes[v.PersistentVolumeClaim.ClaimName] = true
		}
	}
	var quobyte, unmounted, other, missing, failed []string
	for _, c := range claims {
		if !volumes[c] {
			unmounted = append(unmounted, c)
			continue
		}
		ok, err := g.onQuobyte(ctx, req.Namespace, c)
		switch {
		case apierrors.IsNotFound(err):
			missing = append(missing, c)
		case err != nil:
			log.Error(err, "cannot check claim", "claim", c)
			failed = append(failed, c)
		case ok:
			quobyte = append(quobyte, c)
		default:
			other = append(other, c)
		}
	}
	var warnings []string
	warn := func(names []string, why string) {
		if len(names) > 0 {
			warnings = append(warnings, fmt.Sprintf("%s: %s %s, ignored", g.Annotation, strings.Join(names, ","), why))
		}
	}
	warn(unmounted, "not used as PVC volume by this pod")
	warn(missing, "not found")
	warn(other, "not on Quobyte")
	warn(failed, "could not be checked")

	if len(quobyte) == 0 {
		return admission.Allowed("no listed claim is a Quobyte volume of the pod").WithWarnings(warnings...)
	}
	for _, sg := range pod.Spec.SchedulingGates {
		if sg.Name == g.Gate {
			return admission.Allowed("gate already present").WithWarnings(warnings...)
		}
	}

	gate := corev1.PodSchedulingGate{Name: g.Gate}
	var op jsonpatch.JsonPatchOperation
	if len(pod.Spec.SchedulingGates) == 0 {
		op = jsonpatch.NewOperation("add", "/spec/schedulingGates", []corev1.PodSchedulingGate{gate})
	} else {
		op = jsonpatch.NewOperation("add", "/spec/schedulingGates/-", gate)
	}
	log.V(1).Info("adding scheduling gate", "claims", quobyte)
	return admission.Patched("", op).WithWarnings(warnings...)
}

func (g *PodGater) onQuobyte(ctx context.Context, namespace, name string) (bool, error) {
	pvc := &corev1.PersistentVolumeClaim{}
	if err := g.Client.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, pvc); err != nil {
		return false, err
	}
	if pvc.Spec.VolumeName != "" {
		pv := &corev1.PersistentVolume{}
		if err := g.Client.Get(ctx, client.ObjectKey{Name: pvc.Spec.VolumeName}, pv); err != nil {
			return false, err
		}
		return pv.Spec.CSI != nil && pv.Spec.CSI.Driver == g.Driver, nil
	}
	if pvc.Spec.StorageClassName == nil || *pvc.Spec.StorageClassName == "" {
		return false, nil
	}
	sc := &storagev1.StorageClass{}
	if err := g.Client.Get(ctx, client.ObjectKey{Name: *pvc.Spec.StorageClassName}, sc); err != nil {
		return false, err
	}
	return sc.Provisioner == g.Driver, nil
}

// ParseClaims splits a comma-separated list of claim names, dropping blanks and duplicates.
func ParseClaims(s string) []string {
	var claims []string
	seen := map[string]bool{}
	for _, c := range strings.Split(s, ",") {
		c = strings.TrimSpace(c)
		if c == "" || seen[c] {
			continue
		}
		seen[c] = true
		claims = append(claims, c)
	}
	return claims
}
