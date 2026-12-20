package webhook

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

const (
	prefix     = "eigenmannmartin.github.io"
	annotation = prefix + "/claims"
	gate       = prefix + "/prewarm"
	driver     = "csi.quobyte.com"
)

func claim(name, class, volume string) *corev1.PersistentVolumeClaim {
	c := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
		Spec:       corev1.PersistentVolumeClaimSpec{VolumeName: volume},
	}
	if class != "" {
		c.Spec.StorageClassName = &class
	}
	return c
}

func volume(name, csiDriver string) *corev1.PersistentVolume {
	pv := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: name}}
	if csiDriver != "" {
		pv.Spec.CSI = &corev1.CSIPersistentVolumeSource{Driver: csiDriver, VolumeHandle: name}
	}
	return pv
}

// Lookups of "broken" fail.
func newClient() client.Client {
	return fake.NewClientBuilder().WithObjects(
		&storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "quobyte"}, Provisioner: driver},
		&storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "local"}, Provisioner: "rancher.io/local-path"},
		claim("dataset", "quobyte", ""),
		claim("scratch", "local", ""),
		claim("noclass", "", ""),
		claim("lostclass", "gone", ""),
		claim("bound", "", "pv-quobyte"),
		claim("boundlocal", "quobyte", "pv-local"),
		claim("dangling", "quobyte", "pv-gone"),
		volume("pv-quobyte", driver),
		volume("pv-local", ""),
	).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if key.Name == "broken" {
				return errors.New("apiserver unavailable")
			}
			return c.Get(ctx, key, obj, opts...)
		},
	}).Build()
}

// pod is the input of a test case: the claims annotation, the PVCs it mounts and
// the scheduling gates it already has.
type pod struct {
	claims  string
	key     string // annotation the claims are in, <prefix>/claims if empty
	mounted []string
	gates   []string
}

func (p pod) build(prefix string) *corev1.Pod {
	if p.key == "" {
		p.key = prefix + "/claims"
	}
	out := &corev1.Pod{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
		ObjectMeta: metav1.ObjectMeta{Name: "train", Namespace: "default"},
		Spec: corev1.PodSpec{Volumes: []corev1.Volume{
			{Name: "tmp", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
		}},
	}
	if p.claims != "" {
		out.Annotations = map[string]string{p.key: p.claims}
	}
	for _, c := range p.mounted {
		out.Spec.Volumes = append(out.Spec.Volumes, corev1.Volume{
			Name:         c,
			VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: c}},
		})
	}
	for _, g := range p.gates {
		out.Spec.SchedulingGates = append(out.Spec.SchedulingGates, corev1.PodSchedulingGate{Name: g})
	}
	return out
}

// result is what the webhook answers; an empty patch means the pod is left alone.
type result struct {
	patch    string
	warnings []string
}

func TestPodGater(t *testing.T) {
	const (
		addGates   = `[{"op":"add","path":"/spec/schedulingGates","value":[{"name":"` + gate + `"}]}]`
		appendGate = `[{"op":"add","path":"/spec/schedulingGates/-","value":{"name":"` + gate + `"}}]`
	)

	tests := []struct {
		name       string
		prefix     string
		annotation string
		op         admissionv1.Operation
		pod        pod
		want       result
	}{
		{
			name: "no annotation",
			pod:  pod{mounted: []string{"dataset"}},
		},
		{
			name: "update is ignored",
			op:   admissionv1.Update,
			pod:  pod{claims: "dataset", mounted: []string{"dataset"}},
		},
		{
			name: "quobyte claim",
			pod:  pod{claims: "dataset", mounted: []string{"dataset", "scratch"}},
			want: result{patch: addGates},
		},
		{
			name: "bound claim on quobyte pv",
			pod:  pod{claims: "bound", mounted: []string{"bound"}},
			want: result{patch: addGates},
		},
		{
			name: "other gates present",
			pod:  pod{claims: "dataset", mounted: []string{"dataset"}, gates: []string{"example.com/other"}},
			want: result{patch: appendGate},
		},
		{
			name: "gate already present",
			pod:  pod{claims: "dataset", mounted: []string{"dataset"}, gates: []string{"example.com/other", gate}},
		},
		{
			name: "not on quobyte",
			pod:  pod{claims: "scratch,noclass,boundlocal", mounted: []string{"scratch", "noclass", "boundlocal"}},
			want: result{warnings: []string{annotation + ": scratch,noclass,boundlocal not on Quobyte, ignored"}},
		},
		{
			name: "claim, pv or storage class not found",
			pod:  pod{claims: "gone,dangling,lostclass", mounted: []string{"gone", "dangling", "lostclass"}},
			want: result{warnings: []string{annotation + ": gone,dangling,lostclass not found, ignored"}},
		},
		{
			name: "every kind of warning",
			pod:  pod{claims: "dataset,unmounted,gone,scratch,broken", mounted: []string{"dataset", "gone", "scratch", "broken"}},
			want: result{patch: addGates, warnings: []string{
				annotation + ": unmounted not used as PVC volume by this pod, ignored",
				annotation + ": gone not found, ignored",
				annotation + ": scratch not on Quobyte, ignored",
				annotation + ": broken could not be checked, ignored",
			}},
		},
		{
			name:   "custom prefix",
			prefix: "example.com",
			pod:    pod{claims: "dataset", mounted: []string{"dataset"}},
			want:   result{patch: `[{"op":"add","path":"/spec/schedulingGates","value":[{"name":"example.com/prewarm"}]}]`},
		},
		{
			name:       "custom annotation",
			prefix:     "hpc.unisg.ch",
			annotation: "hpc.unisg.ch/prewarm",
			pod:        pod{claims: "dataset,unmounted", key: "hpc.unisg.ch/prewarm", mounted: []string{"dataset"}},
			want: result{
				patch:    `[{"op":"add","path":"/spec/schedulingGates","value":[{"name":"hpc.unisg.ch/prewarm"}]}]`,
				warnings: []string{"hpc.unisg.ch/prewarm: unmounted not used as PVC volume by this pod, ignored"},
			},
		},
		{
			name:       "custom annotation named like the gate, gate present",
			prefix:     "hpc.unisg.ch",
			annotation: "hpc.unisg.ch/prewarm",
			pod:        pod{claims: "dataset", key: "hpc.unisg.ch/prewarm", mounted: []string{"dataset"}, gates: []string{"hpc.unisg.ch/prewarm"}},
			want:       result{},
		},
		{
			name:       "custom annotation ignores the default one",
			annotation: "hpc.unisg.ch/prewarm",
			pod:        pod{claims: "dataset", mounted: []string{"dataset"}},
			want:       result{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.prefix == "" {
				tt.prefix = prefix
			}
			if tt.op == "" {
				tt.op = admissionv1.Create
			}
			raw, err := json.Marshal(tt.pod.build(tt.prefix))
			if err != nil {
				t.Fatal(err)
			}

			g := NewPodGater(clientgoscheme.Scheme, newClient(), tt.prefix, tt.annotation, driver)
			req := admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
				Operation: tt.op,
				Namespace: "default",
				Object:    runtime.RawExtension{Raw: raw},
			}}
			resp := g.Handle(context.Background(), req)
			if err := resp.Complete(req); err != nil {
				t.Fatal(err)
			}

			if !resp.Allowed {
				t.Fatalf("pod denied: %+v", resp.Result)
			}
			got := result{patch: string(resp.Patch), warnings: resp.Warnings}
			if got.patch != tt.want.patch || !slices.Equal(got.warnings, tt.want.warnings) {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestPodGaterUndecodable(t *testing.T) {
	g := NewPodGater(clientgoscheme.Scheme, newClient(), prefix, "", driver)
	resp := g.Handle(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Operation: admissionv1.Create,
		Object:    runtime.RawExtension{Raw: []byte("{not json")},
	}})
	if !resp.Allowed || len(resp.Patches) != 0 {
		t.Errorf("resp = %+v", resp)
	}
}

func TestParseClaims(t *testing.T) {
	for in, want := range map[string][]string{
		"":               nil,
		" , ,":           nil,
		" a, b ,,a, c ,": {"a", "b", "c"},
	} {
		if got := ParseClaims(in); !slices.Equal(got, want) {
			t.Errorf("ParseClaims(%q) = %q, want %q", in, got, want)
		}
	}
}
