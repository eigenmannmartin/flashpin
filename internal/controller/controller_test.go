package controller

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	flashv1 "github.com/eigenmannmartin/quobyte-flashpin-operator/api/v1alpha1"
	"github.com/eigenmannmartin/quobyte-flashpin-operator/internal/quobyte"
	"github.com/eigenmannmartin/quobyte-flashpin-operator/test/fakequobyte"
)

const (
	ns  = "team-a"
	vol = "11111111-2222-4333-8444-555555555555"
)

type env struct {
	t    *testing.T
	c    client.Client
	qb   *fakequobyte.Server
	now  time.Time
	fvr  *FlashVolumeReconciler
	pinr *VolumeFlashPinReconciler
}

func newEnv(t *testing.T, objs ...client.Object) *env {
	t.Helper()
	s := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(s)
	_ = flashv1.AddToScheme(s)
	c := fake.NewClientBuilder().WithScheme(s).
		WithStatusSubresource(&flashv1.FlashVolume{}, &flashv1.VolumeFlashPin{}).
		WithObjects(objs...).Build()
	qb := fakequobyte.New()
	srv := httptest.NewServer(qb)
	t.Cleanup(srv.Close)
	e := &env{t: t, c: c, qb: qb, now: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	cfg := DefaultConfig()
	cfg.WarmGrace = time.Hour
	cfg.GateDeadline = 15 * time.Minute
	clock := func() time.Time { return e.now }
	e.fvr = &FlashVolumeReconciler{Client: c, Quobyte: quobyte.New(srv.URL, "admin", "quobyte"), Config: cfg, Now: clock}
	e.pinr = &VolumeFlashPinReconciler{Client: c, APIReader: c, Config: cfg, Now: clock}
	return e
}

func (e *env) reconcileFV() *flashv1.FlashVolume {
	e.t.Helper()
	if _, err := e.fvr.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKey{Name: vol}}); err != nil {
		e.t.Fatalf("flashvolume reconcile: %v", err)
	}
	var fv flashv1.FlashVolume
	if err := e.c.Get(context.Background(), client.ObjectKey{Name: vol}, &fv); err != nil {
		e.t.Fatalf("get flashvolume: %v", err)
	}
	return &fv
}

func (e *env) reconcilePin(name string) *flashv1.VolumeFlashPin {
	e.t.Helper()
	if _, err := e.pinr.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKey{Namespace: ns, Name: name}}); err != nil {
		e.t.Fatalf("pin reconcile: %v", err)
	}
	var pin flashv1.VolumeFlashPin
	if err := e.c.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: name}, &pin); err != nil {
		e.t.Fatalf("get pin: %v", err)
	}
	return &pin
}

func (e *env) gates(pod string) []corev1.PodSchedulingGate {
	var p corev1.Pod
	if err := e.c.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: pod}, &p); err != nil {
		e.t.Fatalf("get pod: %v", err)
	}
	return p.Spec.SchedulingGates
}

// quobyteClaim returns SC + PV + bound PVC backed by vol.
func quobyteClaim(claim string, size string) []client.Object {
	sc := "quobyte"
	return []client.Object{
		&storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: sc}, Provisioner: QuobyteCSIDriver},
		&corev1.PersistentVolume{
			ObjectMeta: metav1.ObjectMeta{Name: "pv-" + claim},
			Spec: corev1.PersistentVolumeSpec{
				Capacity:               corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(size)},
				PersistentVolumeSource: corev1.PersistentVolumeSource{CSI: &corev1.CSIPersistentVolumeSource{Driver: QuobyteCSIDriver, VolumeHandle: "tenant-x|" + vol}},
			},
		},
		&corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: claim},
			Spec:       corev1.PersistentVolumeClaimSpec{StorageClassName: &sc, VolumeName: "pv-" + claim},
		},
	}
}

func gatedPod(name string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, UID: "pod-uid-" + "x"},
		Spec: corev1.PodSpec{
			SchedulingGates: []corev1.PodSchedulingGate{{Name: "other/gate"}, {Name: "hpc.unisg.ch/prewarm"}},
			Containers:      []corev1.Container{{Name: "c", Image: "pause"}},
		},
	}
}

func pinFor(name, pod string, created time.Time, claims ...string) *flashv1.VolumeFlashPin {
	p := &flashv1.VolumeFlashPin{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, CreationTimestamp: metav1.NewTime(created)},
		Spec:       flashv1.VolumeFlashPinSpec{ClaimNames: claims},
	}
	if pod != "" {
		p.OwnerReferences = []metav1.OwnerReference{{APIVersion: "v1", Kind: "Pod", Name: pod, UID: "pod-uid-x"}}
	}
	return p
}

func cond(conds []metav1.Condition, t string) *metav1.Condition {
	return meta.FindStatusCondition(conds, t)
}

func TestNormalizeVolumeID(t *testing.T) {
	for in, want := range map[string]string{"abc": "abc", "tenant|abc": "abc", "reg/abc": "abc", "t|": ""} {
		if got := NormalizeVolumeID(in); got != want {
			t.Errorf("NormalizeVolumeID(%q)=%q want %q", in, got, want)
		}
	}
}

func TestPinWithoutPodOwnerIsNotHonoured(t *testing.T) {
	e := newEnv(t, append(quobyteClaim("data", "1Gi"), pinFor("p", "", e0(), "data"))...)
	pin := e.reconcilePin("p")
	if c := cond(pin.Status.Conditions, condPinSynced); c == nil || c.Reason != "NoPodOwner" {
		t.Fatalf("want NoPodOwner condition, got %+v", c)
	}
	var fvs flashv1.FlashVolumeList
	_ = e.c.List(context.Background(), &fvs)
	if len(fvs.Items) != 0 {
		t.Fatalf("no FlashVolume expected, got %d", len(fvs.Items))
	}
}

func e0() time.Time { return time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC) }

func TestFullWarmCycleReleasesGateAndCools(t *testing.T) {
	objs := append(quobyteClaim("data", "1Gi"), gatedPod("job-0"), pinFor("p", "job-0", e0(), "data"))
	e := newEnv(t, objs...)

	// Pin creates the FlashVolume with a warm request and labels itself.
	pin := e.reconcilePin("p")
	if pin.Labels[flashv1.PinVolumeLabel(vol)] != "true" {
		t.Fatalf("pin not labelled: %v", pin.Labels)
	}
	if len(pin.Status.Mounts) != 1 || pin.Status.Mounts[0].Phase != "Promoting" || pin.Status.Mounts[0].Volume != vol {
		t.Fatalf("unexpected mounts %+v", pin.Status.Mounts)
	}
	if pin.Status.GateReleased || len(e.gates("job-0")) != 2 {
		t.Fatal("gate must be held while warming")
	}

	// FlashVolume promotes: label set, task issued.
	fv := e.reconcileFV()
	if !fv.Status.Pinned || fv.Status.Phase != flashv1.PhasePromoting || fv.Status.WarmTaskID == "" {
		t.Fatalf("expected promoting, got %+v", fv.Status)
	}
	if e.qb.Labels(vol)["tier"] != "ssd" {
		t.Fatalf("placement label not set: %v", e.qb.Labels(vol))
	}

	// Track progress until Resident (fake finishes after 2 RUNNING polls).
	for i := 0; i < 5 && fv.Status.Phase != flashv1.PhaseResident; i++ {
		fv = e.reconcileFV()
	}
	if fv.Status.Phase != flashv1.PhaseResident || fv.Status.PinCount != 1 {
		t.Fatalf("expected resident with 1 pin, got %+v", fv.Status)
	}

	// Pin mirrors residency and releases only the prewarm gate.
	pin = e.reconcilePin("p")
	if !pin.Status.GateReleased {
		t.Fatal("gate should be released once resident")
	}
	if g := e.gates("job-0"); len(g) != 1 || g[0].Name != "other/gate" {
		t.Fatalf("only the prewarm gate must be removed, got %v", g)
	}

	// Pod gone -> pin GC'd. Still within grace: held.
	if err := e.c.Delete(context.Background(), pin); err != nil {
		t.Fatal(err)
	}
	e.now = e.now.Add(30 * time.Minute)
	if fv = e.reconcileFV(); !fv.Status.Pinned || fv.Status.PinCount != 0 {
		t.Fatalf("must hold during warm grace, got %+v", fv.Status)
	}
	// Grace expired -> cooled, label removed.
	e.now = e.now.Add(time.Hour)
	fv = e.reconcileFV()
	if fv.Status.Pinned || fv.Status.Phase != flashv1.PhaseCold {
		t.Fatalf("expected cold, got %+v", fv.Status)
	}
	if _, ok := e.qb.Labels(vol)["tier"]; ok {
		t.Fatal("placement label should be removed")
	}
}

func TestLivePinHoldsPastGrace(t *testing.T) {
	e := newEnv(t, append(quobyteClaim("data", "1Gi"), gatedPod("job-0"), pinFor("p", "job-0", e0(), "data"))...)
	e.reconcilePin("p")
	e.reconcileFV()
	e.now = e.now.Add(48 * time.Hour) // way past grace, but the pin still exists
	if fv := e.reconcileFV(); !fv.Status.Pinned {
		t.Fatalf("a live pin must hold the volume, got %+v", fv.Status)
	}
}

func TestUnresolvableClaimReleasesGateImmediately(t *testing.T) {
	e := newEnv(t, gatedPod("job-0"), pinFor("p", "job-0", e0(), "typo"))
	pin := e.reconcilePin("p")
	if !pin.Status.GateReleased || pin.Status.Mounts[0].Phase != flashv1.MountNotPinned {
		t.Fatalf("typo'd claim must not strand the pod: %+v", pin.Status)
	}
	if c := cond(pin.Status.Conditions, condPinSynced); c == nil || c.Reason != "NoWarmableVolumes" {
		t.Fatalf("want NoWarmableVolumes, got %+v", c)
	}
}

func TestTooLargeVolumeIsNotWarmed(t *testing.T) {
	e := newEnv(t, append(quobyteClaim("big", "20Ti"), gatedPod("job-0"), pinFor("p", "job-0", e0(), "big"))...)
	pin := e.reconcilePin("p")
	if pin.Status.Mounts[0].Phase != flashv1.MountTooLarge || !pin.Status.GateReleased {
		t.Fatalf("expected TooLarge + released, got %+v", pin.Status)
	}
}

func TestGateDeadlineForceReleases(t *testing.T) {
	e := newEnv(t, append(quobyteClaim("data", "1Gi"), gatedPod("job-0"), pinFor("p", "job-0", e0(), "data"))...)
	if pin := e.reconcilePin("p"); pin.Status.GateReleased {
		t.Fatal("must hold before the deadline")
	}
	e.now = e.now.Add(16 * time.Minute)
	if pin := e.reconcilePin("p"); !pin.Status.GateReleased {
		t.Fatal("deadline must force-release the gate")
	}
}

func TestResidencyRegressionReenforces(t *testing.T) {
	e := newEnv(t, append(quobyteClaim("data", "1Gi"), gatedPod("job-0"), pinFor("p", "job-0", e0(), "data"))...)
	e.reconcilePin("p")
	fv := e.reconcileFV()
	for i := 0; i < 5 && fv.Status.Phase != flashv1.PhaseResident; i++ {
		fv = e.reconcileFV()
	}
	firstTask := fv.Status.WarmTaskID
	e.qb.DropLabel(vol, "tier")
	e.now = e.now.Add(10 * time.Minute) // past reverify interval
	fv = e.reconcileFV()
	if fv.Status.Phase != flashv1.PhasePromoting || fv.Status.WarmTaskID == firstTask || e.qb.Labels(vol)["tier"] != "ssd" {
		t.Fatalf("regression should re-apply label and re-enforce, got %+v", fv.Status)
	}
}

func TestMigrationFailedAfterMaxAttemptsReleasesGate(t *testing.T) {
	e := newEnv(t, append(quobyteClaim("data", "1Gi"), gatedPod("job-0"), pinFor("p", "job-0", e0(), "data"))...)
	e.pinr.Config.MaxWarmAttempts, e.fvr.Config.MaxWarmAttempts = 2, 2
	e.reconcilePin("p")
	e.reconcileFV()
	// Label keeps vanishing: every finished task fails verification.
	var fv *flashv1.FlashVolume
	for i := 0; i < 10; i++ {
		e.qb.DropLabel(vol, "tier")
		fv = e.reconcileFV()
	}
	if c := cond(fv.Status.Conditions, condFlashSync); c == nil || c.Reason != "MigrationFailed" {
		t.Fatalf("want MigrationFailed, got %+v", fv.Status)
	}
	if pin := e.reconcilePin("p"); !pin.Status.GateReleased || pin.Status.Mounts[0].Phase != flashv1.MountFailed {
		t.Fatalf("failed migration must release the gate, got %+v", pin.Status)
	}
}

func TestDeleteRemovesPlacement(t *testing.T) {
	e := newEnv(t, append(quobyteClaim("data", "1Gi"), gatedPod("job-0"), pinFor("p", "job-0", e0(), "data"))...)
	e.reconcilePin("p")
	fv := e.reconcileFV()
	if err := e.c.Delete(context.Background(), fv); err != nil {
		t.Fatal(err)
	}
	if _, err := e.fvr.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKey{Name: vol}}); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.qb.Labels(vol)["tier"]; ok {
		t.Fatal("finalizer must remove the placement label")
	}
	if err := e.c.Get(context.Background(), client.ObjectKey{Name: vol}, fv); err == nil {
		t.Fatal("FlashVolume should be gone after finalizer")
	}
}
