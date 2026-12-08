package controller

// Use-case tests from the researcher's (gated job) and the admin's (SSD tier) side.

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
	ns      = "team-a"
	volA    = "aaaaaaaa-2222-4333-8444-555555555555"
	volB    = "bbbbbbbb-2222-4333-8444-555555555555"
	gate    = "hpc.unisg.ch/prewarm"
	grace   = time.Hour
	timeout = 15 * time.Minute // gate deadline
)

// world is a cluster with a Quobyte backend and both controllers, on a fake clock.
type world struct {
	t    *testing.T
	c    client.Client
	qb   *fakequobyte.Server
	now  time.Time
	fvr  *FlashVolumeReconciler
	pinr *VolumeFlashPinReconciler
}

func newWorld(t *testing.T) *world {
	t.Helper()
	s := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(s)
	_ = flashv1.AddToScheme(s)
	w := &world{t: t, qb: fakequobyte.New(), now: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	w.c = fake.NewClientBuilder().WithScheme(s).
		WithStatusSubresource(&flashv1.FlashVolume{}, &flashv1.VolumeFlashPin{}).
		WithObjects(
			&storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "quobyte"}, Provisioner: QuobyteCSIDriver},
			&storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "local"}, Provisioner: "example.com/local"},
		).Build()
	srv := httptest.NewServer(w.qb)
	t.Cleanup(srv.Close)
	cfg := DefaultConfig()
	cfg.WarmGrace, cfg.GateDeadline = grace, timeout
	clock := func() time.Time { return w.now }
	w.fvr = &FlashVolumeReconciler{Client: w.c, Quobyte: quobyte.New(srv.URL, "admin", "quobyte"), Config: cfg, Now: clock}
	w.pinr = &VolumeFlashPinReconciler{Client: w.c, APIReader: w.c, Config: cfg, Now: clock}
	return w
}

func (w *world) create(objs ...client.Object) {
	w.t.Helper()
	for _, o := range objs {
		if err := w.c.Create(context.Background(), o); err != nil {
			w.t.Fatalf("create %T: %v", o, err)
		}
	}
}

// claim creates a bound PVC in the given storage class, backed by a Quobyte volume.
func (w *world) claim(name, class, volumeID, size string) {
	w.create(
		&corev1.PersistentVolume{
			ObjectMeta: metav1.ObjectMeta{Name: "pv-" + name},
			Spec: corev1.PersistentVolumeSpec{
				Capacity:               corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(size)},
				PersistentVolumeSource: corev1.PersistentVolumeSource{CSI: &corev1.CSIPersistentVolumeSource{Driver: QuobyteCSIDriver, VolumeHandle: "tenant|" + volumeID}},
			},
		},
		&corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
			Spec:       corev1.PersistentVolumeClaimSpec{StorageClassName: &class, VolumeName: "pv-" + name},
		},
	)
}

// submitJob creates a gated pod and the pin Kyverno would mint for it.
func (w *world) submitJob(name string, claims ...string) {
	w.create(
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
			Spec: corev1.PodSpec{
				SchedulingGates: []corev1.PodSchedulingGate{{Name: "other/gate"}, {Name: gate}},
				Containers:      []corev1.Container{{Name: "c", Image: "pause"}},
			},
		},
		&flashv1.VolumeFlashPin{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: ns, Name: name, CreationTimestamp: metav1.NewTime(w.now),
				OwnerReferences: []metav1.OwnerReference{{APIVersion: "v1", Kind: "Pod", Name: name, UID: "uid"}},
			},
			Spec: flashv1.VolumeFlashPinSpec{ClaimNames: claims},
		},
	)
}

// finishJob deletes the pod; its pin goes with it (owner-reference GC).
func (w *world) finishJob(name string) {
	w.t.Helper()
	meta := metav1.ObjectMeta{Namespace: ns, Name: name}
	for _, o := range []client.Object{&corev1.Pod{ObjectMeta: meta}, &flashv1.VolumeFlashPin{ObjectMeta: meta}} {
		if err := w.c.Delete(context.Background(), o); err != nil {
			w.t.Fatalf("delete %T: %v", o, err)
		}
	}
}

// step reconciles every pin and every volume once; it returns the last error.
func (w *world) step() error {
	ctx := context.Background()
	var last error
	var pins flashv1.VolumeFlashPinList
	_ = w.c.List(ctx, &pins)
	for _, p := range pins.Items {
		if _, err := w.pinr.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(&p)}); err != nil {
			last = err
		}
	}
	var fvs flashv1.FlashVolumeList
	_ = w.c.List(ctx, &fvs)
	for _, fv := range fvs.Items {
		if _, err := w.fvr.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(&fv)}); err != nil {
			last = err
		}
	}
	return last
}

// reconcileVolume runs only the FlashVolume controller, as if the pin controller lagged behind.
func (w *world) reconcileVolume(id string) error {
	_, err := w.fvr.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKey{Name: id}})
	return err
}

func (w *world) pin(job string) *flashv1.VolumeFlashPin {
	w.t.Helper()
	var pin flashv1.VolumeFlashPin
	if err := w.c.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: job}, &pin); err != nil {
		w.t.Fatalf("get pin: %v", err)
	}
	return &pin
}

// settle lets the system run long enough for any migration to finish.
func (w *world) settle() error {
	var err error
	for i := 0; i < 8; i++ {
		err = w.step()
	}
	return err
}

func (w *world) started(job string) bool {
	w.t.Helper()
	var p corev1.Pod
	if err := w.c.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: job}, &p); err != nil {
		w.t.Fatalf("get pod: %v", err)
	}
	for _, g := range p.Spec.SchedulingGates {
		if g.Name == gate {
			return false
		}
	}
	return true
}

func (w *world) onSSD(volumeID string) bool { return w.qb.Labels(volumeID)["tier"] == "ssd" }

// volume returns the FlashVolume, or nil if there is none.
func (w *world) volume(id string) *flashv1.FlashVolume {
	var fv flashv1.FlashVolume
	if err := w.c.Get(context.Background(), client.ObjectKey{Name: id}, &fv); err != nil {
		return nil
	}
	return &fv
}

func (w *world) mountPhase(job string) string {
	w.t.Helper()
	pin := w.pin(job)
	if len(pin.Status.Mounts) == 0 {
		w.t.Fatalf("pin %s has no mounts", job)
	}
	return pin.Status.Mounts[0].Phase
}

func reason(fv *flashv1.FlashVolume) string {
	if c := meta.FindStatusCondition(fv.Status.Conditions, condFlashSync); c != nil {
		return c.Reason
	}
	return ""
}

// Researcher: my job starts with its data already on SSD, and it always starts.

func TestJobStartsOnceItsVolumeIsOnSSD(t *testing.T) {
	w := newWorld(t)
	w.claim("data", "quobyte", volA, "1Gi")
	w.submitJob("job", "data")

	_ = w.step()
	_ = w.step()
	if w.started("job") || w.pin("job").Status.GateReleased {
		t.Fatal("job must wait while its volume is still migrating")
	}
	if p := w.volume(volA).Status.MigrationProgress; p <= 0 || p >= 1 {
		t.Fatalf("migration progress should be visible while warming, got %v", p)
	}

	_ = w.settle()
	if !w.onSSD(volA) || w.volume(volA).Status.Phase != flashv1.PhaseResident {
		t.Fatalf("volume should be SSD-resident, got %+v", w.volume(volA).Status)
	}
	if !w.started("job") || !w.pin("job").Status.GateReleased {
		t.Fatal("job should start once its volume is on SSD")
	}
	var pod corev1.Pod
	_ = w.c.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: "job"}, &pod)
	if g := pod.Spec.SchedulingGates; len(g) != 1 || g[0].Name != "other/gate" {
		t.Fatalf("gates owned by others must be left alone, got %v", g)
	}
}

func TestJobWithSeveralVolumesWaitsForAllOfThem(t *testing.T) {
	w := newWorld(t)
	w.claim("warm", "quobyte", volA, "1Gi")
	w.claim("cold", "quobyte", volB, "1Gi")
	w.submitJob("earlier", "warm")
	_ = w.settle() // volA is already resident

	w.submitJob("job", "warm", "cold")
	_ = w.step()
	if w.started("job") {
		t.Fatal("job must wait for its second volume")
	}
	_ = w.settle()
	if !w.started("job") || !w.onSSD(volB) {
		t.Fatal("job should start once both volumes are on SSD")
	}
}

func TestJobIsNeverStranded(t *testing.T) {
	t.Run("claim does not exist (typo)", func(t *testing.T) {
		w := newWorld(t)
		w.submitJob("job", "typo")
		_ = w.step()
		if !w.started("job") || w.mountPhase("job") != flashv1.MountNotPinned {
			t.Fatalf("job should start right away, mount %q", w.mountPhase("job"))
		}
	})

	t.Run("claim is not on Quobyte storage", func(t *testing.T) {
		w := newWorld(t)
		w.claim("scratch", "local", volA, "1Gi")
		w.submitJob("job", "scratch")
		_ = w.step()
		if !w.started("job") || w.volume(volA) != nil {
			t.Fatal("job should start right away and nothing should be warmed")
		}
	})

	t.Run("volume is larger than the flash size cap", func(t *testing.T) {
		w := newWorld(t)
		w.claim("huge", "quobyte", volA, "20Ti")
		w.submitJob("job", "huge")
		_ = w.settle()
		if !w.started("job") || w.onSSD(volA) || w.mountPhase("job") != flashv1.MountTooLarge {
			t.Fatalf("job should start without warming the volume, mount %q", w.mountPhase("job"))
		}
	})

	t.Run("size cap disabled: a huge volume is warmed like any other", func(t *testing.T) {
		w := newWorld(t)
		w.pinr.Config.MaxVolumeBytes = 0
		w.claim("huge", "quobyte", volA, "20Ti")
		w.submitJob("job", "huge")
		_ = w.settle()
		if !w.started("job") || !w.onSSD(volA) {
			t.Fatal("with the cap disabled the volume should be warmed")
		}
	})

	t.Run("migration keeps failing", func(t *testing.T) {
		w := newWorld(t)
		w.qb.FailTasks = 100
		w.claim("data", "quobyte", volA, "1Gi")
		w.submitJob("job", "data")
		for i := 0; i < 20; i++ {
			_ = w.step()
			if w.volume(volA).Status.Phase == flashv1.PhaseResident {
				t.Fatal("a volume whose migration failed must never be reported as SSD-resident")
			}
		}
		if got := reason(w.volume(volA)); got != "MigrationFailed" || w.qb.CallCount("createTask") != 3 {
			t.Fatalf("volume should report MigrationFailed after 3 attempts, got %q after %d", got, w.qb.CallCount("createTask"))
		}
		if !w.started("job") {
			t.Fatal("job should start once the migration is given up, without waiting for the deadline")
		}
	})

	t.Run("warm-up takes longer than the deadline", func(t *testing.T) {
		w := newWorld(t)
		w.qb.StepsToFinish = 1000
		w.claim("data", "quobyte", volA, "1Gi")
		w.submitJob("job", "data")
		_ = w.settle()
		if w.started("job") {
			t.Fatal("job must wait before the deadline")
		}
		w.now = w.now.Add(timeout + time.Minute)
		_ = w.step()
		if !w.started("job") {
			t.Fatal("job should start at the deadline")
		}
	})

	t.Run("Quobyte is down", func(t *testing.T) {
		w := newWorld(t)
		w.qb.SetDown(true)
		w.claim("data", "quobyte", volA, "1Gi")
		w.submitJob("job", "data")
		_ = w.settle()
		w.now = w.now.Add(timeout + time.Minute)
		_ = w.step()
		if !w.started("job") {
			t.Fatal("job should start at the deadline even if Quobyte is unreachable")
		}
	})
}

// Admin: SSD is used exactly as long as jobs need it, and never by accident.

func TestVolumeStaysOnSSDWhileAnyJobUsesIt(t *testing.T) {
	w := newWorld(t)
	w.claim("data", "quobyte", volA, "1Gi")
	w.submitJob("job-1", "data")
	w.submitJob("job-2", "data")
	_ = w.settle()

	w.finishJob("job-1")
	w.now = w.now.Add(48 * time.Hour) // far beyond the grace period
	if err := w.reconcileVolume(volA); err != nil {
		t.Fatal(err)
	}
	if !w.onSSD(volA) || w.qb.CallCount("deleteLabels") != 0 || w.volume(volA).Status.PinCount != 1 {
		t.Fatalf("volume must stay on SSD for the remaining job, got %+v", w.volume(volA).Status)
	}
}

func TestVolumeCoolsDownAfterTheGracePeriod(t *testing.T) {
	w := newWorld(t)
	w.claim("data", "quobyte", volA, "1Gi")
	w.submitJob("job", "data")
	_ = w.settle()
	w.finishJob("job")

	w.now = w.now.Add(grace / 2)
	_ = w.settle()
	if !w.onSSD(volA) || w.qb.CallCount("deleteLabels") != 0 || w.qb.CallCount("createTask") != 1 {
		t.Fatal("volume should stay warm, untouched, during the grace period")
	}

	w.now = w.now.Add(grace)
	_ = w.settle()
	if fv := w.volume(volA); w.onSSD(volA) || fv.Status.Phase != flashv1.PhaseCold || fv.Status.Pinned {
		t.Fatalf("volume should be taken off SSD after the grace period, got %+v", w.volume(volA).Status)
	}
}

func TestNextJobReusesAVolumeThatIsStillWarm(t *testing.T) {
	w := newWorld(t)
	w.claim("data", "quobyte", volA, "1Gi")
	w.submitJob("first", "data")
	_ = w.settle()
	w.finishJob("first")

	w.now = w.now.Add(grace / 2)
	w.submitJob("second", "data")
	_ = w.step()
	if !w.started("second") {
		t.Fatal("job should start immediately on a volume that is still warm")
	}
	w.finishJob("second")

	w.now = w.now.Add(grace * 3 / 4) // past the first job's grace, within the second's
	_ = w.settle()
	if !w.onSSD(volA) || w.qb.CallCount("createTask") != 1 || w.qb.CallCount("deleteLabels") != 0 {
		t.Fatal("the second job should have renewed the grace period, without a second migration")
	}
	w.now = w.now.Add(grace)
	_ = w.settle()
	if w.onSSD(volA) {
		t.Fatal("volume should cool once the renewed grace period is over")
	}
}

func TestNothingMovesToSSDWithoutAJobAskingForIt(t *testing.T) {
	t.Run("FlashVolume without a warm request stays cold", func(t *testing.T) {
		w := newWorld(t)
		w.create(&flashv1.FlashVolume{ObjectMeta: metav1.ObjectMeta{Name: volA}, Spec: flashv1.FlashVolumeSpec{QuobyteVolumeID: volA}})
		_ = w.settle()
		if w.onSSD(volA) || w.qb.CallCount("createTask") != 0 || w.volume(volA).Status.Phase != flashv1.PhaseCold {
			t.Fatalf("volume must stay cold, got %+v", w.volume(volA).Status)
		}
	})

	for name, owners := range map[string][]metav1.OwnerReference{
		"pin without an owner is ignored":              nil,
		"pin owned by something long-lived is ignored": {{APIVersion: "v1", Kind: "ConfigMap", Name: "forever", UID: "uid"}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.claim("data", "quobyte", volA, "1Gi")
			w.create(&flashv1.VolumeFlashPin{
				ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "forged", OwnerReferences: owners},
				Spec:       flashv1.VolumeFlashPinSpec{ClaimNames: []string{"data"}},
			})
			_ = w.settle()
			if w.onSSD(volA) || w.volume(volA) != nil {
				t.Fatal("only a pin that goes away with its pod may hold SSD capacity")
			}
		})
	}
}

func TestSSDPlacementIsRepaired(t *testing.T) {
	t.Run("placement label removed behind the operator's back", func(t *testing.T) {
		w := newWorld(t)
		w.claim("data", "quobyte", volA, "1Gi")
		w.submitJob("job", "data")
		_ = w.settle()

		w.qb.DropLabel(volA, "tier")
		w.now = w.now.Add(10 * time.Minute) // past the re-verify interval
		_ = w.settle()
		if !w.onSSD(volA) || w.volume(volA).Status.Phase != flashv1.PhaseResident || w.qb.CallCount("createTask") != 2 {
			t.Fatalf("placement should be re-applied and re-enforced, got %+v", w.volume(volA).Status)
		}
	})

	t.Run("migration task fails once", func(t *testing.T) {
		w := newWorld(t)
		w.qb.FailTasks = 1
		w.claim("data", "quobyte", volA, "1Gi")
		w.submitJob("job", "data")
		_ = w.settle()
		_ = w.settle()
		if w.volume(volA).Status.Phase != flashv1.PhaseResident || w.qb.CallCount("createTask") != 2 || !w.started("job") {
			t.Fatalf("migration should be retried and complete, got %+v", w.volume(volA).Status)
		}
	})

	t.Run("migration task lost mid-flight", func(t *testing.T) {
		w := newWorld(t)
		w.claim("data", "quobyte", volA, "1Gi")
		w.submitJob("job", "data")
		_ = w.step()

		w.qb.ForgetTasks()
		_ = w.settle()
		if w.volume(volA).Status.Phase != flashv1.PhaseResident || w.qb.CallCount("createTask") != 2 || !w.started("job") {
			t.Fatalf("migration should be re-issued and complete, got %+v", w.volume(volA).Status)
		}
	})
}

func TestDeletingAFlashVolumeTakesTheVolumeOffSSD(t *testing.T) {
	w := newWorld(t)
	w.claim("data", "quobyte", volA, "1Gi")
	w.submitJob("job", "data")
	_ = w.settle()
	w.finishJob("job")

	if err := w.c.Delete(context.Background(), w.volume(volA)); err != nil {
		t.Fatal(err)
	}
	_ = w.step()
	if w.onSSD(volA) || w.volume(volA) != nil {
		t.Fatal("deleting the FlashVolume must remove the SSD placement first")
	}
}

func TestQuobyteOutageIsReportedAndRecoveredFrom(t *testing.T) {
	w := newWorld(t)
	w.qb.SetDown(true)
	w.claim("data", "quobyte", volA, "1Gi")
	w.submitJob("job", "data")

	if err := w.settle(); err == nil {
		t.Fatal("the failure should be returned so the reconcile is retried")
	}
	if fv := w.volume(volA); reason(fv) != "PromoteFailed" || fv.Status.Pinned {
		t.Fatalf("volume should report PromoteFailed and not claim to be pinned, got %+v", fv.Status)
	}

	w.qb.SetDown(false)
	if err := w.settle(); err != nil || !w.started("job") || !w.onSSD(volA) {
		t.Fatalf("should recover once Quobyte is back (err %v)", err)
	}
}

func TestVolumeIsNotReportedOffSSDWhileQuobyteStillHasItThere(t *testing.T) {
	warmThenFinish := func(t *testing.T) *world {
		w := newWorld(t)
		w.claim("data", "quobyte", volA, "1Gi")
		w.submitJob("job", "data")
		_ = w.settle()
		w.finishJob("job")
		w.qb.SetDown(true)
		return w
	}

	t.Run("outage during cool-down", func(t *testing.T) {
		w := warmThenFinish(t)
		w.now = w.now.Add(2 * grace)
		if err := w.settle(); err == nil {
			t.Fatal("the failure should be returned so the cool-down is retried")
		}
		if fv := w.volume(volA); !fv.Status.Pinned || reason(fv) != "UnpinFailed" {
			t.Fatalf("volume must still count as pinned and report UnpinFailed, got %+v", fv.Status)
		}
		w.qb.SetDown(false)
		if err := w.settle(); err != nil || w.onSSD(volA) || w.volume(volA).Status.Pinned {
			t.Fatalf("should cool once Quobyte is back (err %v)", err)
		}
	})

	t.Run("outage while the FlashVolume is being deleted", func(t *testing.T) {
		w := warmThenFinish(t)
		if err := w.c.Delete(context.Background(), w.volume(volA)); err != nil {
			t.Fatal(err)
		}
		if err := w.step(); err == nil || w.volume(volA) == nil {
			t.Fatal("the FlashVolume must not go away while its volume is still on SSD")
		}
		w.qb.SetDown(false)
		if err := w.step(); err != nil || w.onSSD(volA) || w.volume(volA) != nil {
			t.Fatalf("delete should complete once Quobyte is back (err %v)", err)
		}
	})
}

func TestSettingsComeFromTheEnvironment(t *testing.T) {
	t.Setenv("FLASH_PLACEMENT_LABEL_VALUE", "nvme")
	t.Setenv("FLASH_WARM_GRACE_SECONDS", "60")
	t.Setenv("FLASH_MAX_VOLUME_BYTES", "0")
	t.Setenv("FLASH_MAX_WARM_ATTEMPTS", "5")
	cfg, err := ConfigFromEnv()
	if err != nil || cfg.PlacementLabelValue != "nvme" || cfg.WarmGrace != time.Minute || cfg.MaxVolumeBytes != 0 ||
		cfg.MaxWarmAttempts != 5 || cfg.GateDeadline != DefaultConfig().GateDeadline {
		t.Fatalf("overrides should apply on top of defaults, got %+v (err %v)", cfg, err)
	}

	for _, bad := range []string{"soon", "-1"} {
		t.Setenv("FLASH_GATE_DEADLINE_SECONDS", bad)
		if _, err := ConfigFromEnv(); err == nil {
			t.Fatalf("invalid value %q must stop the operator at startup instead of being ignored", bad)
		}
	}
}
