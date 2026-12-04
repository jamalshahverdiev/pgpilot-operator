/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	monitoringv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	pgpilotv1 "github.com/jamalshahverdiev/pgpilot-operator/api/v1"
	"github.com/jamalshahverdiev/pgpilot-operator/internal/builder"
)

func imagePolicy(t *testing.T, entries ...string) builder.ImagePolicy {
	t.Helper()
	policy, err := builder.ParseImagePolicy(entries)
	if err != nil {
		t.Fatal(err)
	}
	return policy
}

func collectorRemovals(h *reconcileHarness) []string {
	var out []string
	for _, e := range drain(h.recorder) {
		if what, is := strings.CutPrefix(e, "Normal CollectorRemoved "); is {
			out = append(out, what)
		}
	}
	return out
}

// A monitor names the image of its collector, and the operator runs it.
// With a list of allowed repositories an image from elsewhere is not run.
func TestReconcile_AnImageThatIsNotAllowedIsNotRun(t *testing.T) {
	withImage := func(repository string) *pgpilotv1.PgpilotMonitor {
		monitor := unitMonitor()
		monitor.Spec.Image.Repository = repository
		return monitor
	}

	t.Run("nothing is made for it", func(t *testing.T) {
		h := newReconcileHarness(t, withImage("evil.example.com/miner"), unitSecret())
		h.r.ImagePolicy = imagePolicy(t, "registry.example.com/mirror/")
		result, err := h.reconcile()
		// A mistake in the monitor, or a decision of the operator's
		// administrator: looking again changes neither.
		if err != nil || result.RequeueAfter != 0 {
			t.Errorf("got %+v, %v", result, err)
		}
		if len(h.applied) != 0 || len(h.deleted) != 0 {
			t.Errorf("applied %v, deleted %v", h.applied, h.deleted)
		}
		for _, condition := range []string{"Ready", "ConfigGenerated"} {
			h.expectCondition(condition, metav1.ConditionFalse, "ImageNotAllowed",
				`Image "evil.example.com/miner:6.2.0" is of repository evil.example.com/miner, which is neither the `+
					`operator's default (docker.io/cybertecpostgresql/pgwatch) nor one of the repositories it is allowed `+
					`to run (registry.example.com/mirror/). Nothing is rolled out for this monitor until spec.image `+
					`names an image of one of them, or none at all; a collector that names an image that is not `+
					`allowed is removed`)
		}
		if events := drain(h.recorder); len(events) != 1 || !strings.HasPrefix(events[0], "Warning ImageNotAllowed ") {
			t.Errorf("events %q", events)
		}

		// Said once.
		writes := h.statusWrites
		if _, err := h.reconcile(); err != nil {
			t.Fatal(err)
		}
		if again := drain(h.recorder); len(again) != 0 || h.statusWrites != writes {
			t.Errorf("reported again: %q, %d status writes", again, h.statusWrites-writes)
		}
	})

	// Before anything else is looked at: also what would end the reconcile
	// of a monitor without anything being changed.
	t.Run("whatever else is wrong with the monitor", func(t *testing.T) {
		noSink := withImage("evil.example.com/miner")
		noSink.Spec.Sinks = pgpilotv1.SinksSpec{}
		for name, h := range map[string]*reconcileHarness{
			"its Secret is missing": newReconcileHarness(t, withImage("evil.example.com/miner")),
			"it has no sink":        newReconcileHarness(t, noSink, unitSecret()),
		} {
			h.r.ImagePolicy = imagePolicy(t, "registry.example.com/mirror/")
			if _, err := h.reconcile(); err != nil {
				t.Fatal(err)
			}
			h.expectCondition("Ready", metav1.ConditionFalse, "ImageNotAllowed", "")
			if len(h.applied) != 0 {
				t.Errorf("%s: applied %v", name, h.applied)
			}
		}
	})

	// Under a list the pod names the registry of its image: what was judged
	// is what a runtime pulls, however it reads a name without one.
	t.Run("what is allowed runs, named in full", func(t *testing.T) {
		for name, tc := range map[string]struct {
			monitor *pgpilotv1.PgpilotMonitor
			want    string
		}{
			"no image named":           {unitMonitor(), "docker.io/cybertecpostgresql/pgwatch:6.2.0"},
			"the default, named":       {withImage("cybertecpostgresql/pgwatch"), "docker.io/cybertecpostgresql/pgwatch:6.2.0"},
			"an image of the mirror":   {withImage("registry.example.com/mirror/pgwatch"), "registry.example.com/mirror/pgwatch:6.2.0"},
			"an image deeper below it": {withImage("registry.example.com/mirror/team/pgwatch"), "registry.example.com/mirror/team/pgwatch:6.2.0"},
			"the one allowed alone":    {withImage("ghcr.io/acme/pgwatch"), "ghcr.io/acme/pgwatch:6.2.0"},
		} {
			h := newReconcileHarness(t, tc.monitor, unitSecret())
			h.r.ImagePolicy = imagePolicy(t, "registry.example.com/mirror/", "ghcr.io/acme/pgwatch")
			if _, err := h.reconcile(); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(h.applied, ","); got != "ConfigMap,Deployment,Service" {
				t.Errorf("%s: applied %q", name, got)
			}
			if got := h.storedDeployment().Spec.Template.Spec.Containers[0].Image; got != tc.want {
				t.Errorf("%s: the pod names %q, want %q", name, got, tc.want)
			}
			h.expectCondition("ConfigGenerated", metav1.ConditionTrue, "ConfigMapUpdated", "")
		}
	})

	t.Run("without a list every image runs, as it is written", func(t *testing.T) {
		for repository, want := range map[string]string{
			"evil.example.com/miner": "evil.example.com/miner:6.2.0",
			"":                       "cybertecpostgresql/pgwatch:6.2.0",
			"acme/pgwatch":           "acme/pgwatch:6.2.0",
		} {
			h := newReconcileHarness(t, withImage(repository), unitSecret())
			if _, err := h.reconcile(); err != nil {
				t.Fatal(err)
			}
			if got := h.storedDeployment().Spec.Template.Spec.Containers[0].Image; got != want {
				t.Errorf("image %q, want %q", got, want)
			}
			// And the collector is not looked at ahead of everything else:
			// there is no list to hold it to.
			if slices.Index(h.read, "Deployment") < slices.Index(h.read, "Secret") {
				t.Errorf("read %v", h.read)
			}
		}
	})
}

// collectorOfImage is a ready monitor whose collector runs an image of the
// given repository, rolled out before the operator had a list.
func collectorOfImage(t *testing.T, repository string) *reconcileHarness {
	t.Helper()
	monitor := unitMonitor()
	monitor.Spec.Image.Repository = repository
	h := newReconcileHarness(t, monitor, unitSecret(), runningPod("pgpilot-db-abc"))
	h.deploymentStatus = rolledOut
	if _, err := h.reconcile(); err != nil {
		t.Fatal(err)
	}
	if !h.monitor().Status.Ready {
		t.Fatal("the monitor did not become ready")
	}
	drain(h.recorder)
	return h
}

func setImageRepository(h *reconcileHarness, repository string) {
	h.t.Helper()
	stored := h.monitor()
	stored.Spec.Image.Repository = repository
	stored.Generation++
	if err := h.client.Update(context.Background(), stored); err != nil {
		h.t.Fatal(err)
	}
}

// withoutItsSecret holds a monitor up: it is not reconciled as far as its
// Deployment.
func withoutItsSecret(h *reconcileHarness) {
	h.t.Helper()
	if err := h.client.Delete(context.Background(), unitSecret()); err != nil {
		h.t.Fatal(err)
	}
}

const collectorRemoved = "Deployment pgpilot-db removed: it names an image that is not of a repository the " +
	"operator is allowed to run"

// What other mistakes in a monitor leave running is harmless. A collector
// that names an image that is not allowed is what the list is there to keep
// out: where the reconcile of its monitor does not replace it, it goes,
// whether the monitor was changed or the list was.
func TestReconcile_TheCollectorOfAnImageThatIsNotAllowedIsRemoved(t *testing.T) {
	t.Run("the list is turned on over a collector that runs", func(t *testing.T) {
		h := collectorOfImage(t, "ghcr.io/acme/pgwatch")
		h.r.ImagePolicy = imagePolicy(t, "registry.example.com/mirror/")
		result, err := h.reconcile()
		// The pod of the Deployment takes a moment to go, and the status
		// names it until then: looked at again soon.
		if err != nil || result.RequeueAfter != notReadyRequeue {
			t.Errorf("got %+v, %v", result, err)
		}
		h.expectCondition("Ready", metav1.ConditionFalse, "ImageNotAllowed", "ghcr.io/acme/pgwatch")
		if h.monitor().Status.Ready {
			t.Error("status.ready is true")
		}
		if !slices.Equal(h.deleted, []string{"*v1.Deployment pgpilot-db"}) || len(h.applied) != 0 {
			t.Errorf("deleted %v, applied %v", h.deleted, h.applied)
		}
		if got := collectorRemovals(h); !slices.Equal(got, []string{collectorRemoved}) {
			t.Errorf("events %q", got)
		}

		// The Deployment is gone and its pod is not yet: nothing to remove
		// or to say, and still something to wait for.
		result, err = h.reconcile()
		if err != nil || result.RequeueAfter != notReadyRequeue || len(h.deleted) != 0 || len(drain(h.recorder)) != 0 {
			t.Errorf("got %+v, %v; deleted %v", result, err, h.deleted)
		}

		// The pod is gone: nothing left to wait for either.
		pod := runningPod("pgpilot-db-abc")
		if err := h.client.Delete(context.Background(), pod); err != nil {
			t.Fatal(err)
		}
		result, err = h.reconcile()
		if err != nil || result.RequeueAfter != 0 || len(h.deleted) != 0 || len(drain(h.recorder)) != 0 {
			t.Errorf("got %+v, %v; deleted %v", result, err, h.deleted)
		}
		if name := h.monitor().Status.PodName; name != "" {
			t.Errorf("status.podName still names %q", name)
		}

		// The image is put right: the collector comes back.
		setImageRepository(h, "registry.example.com/mirror/pgwatch")
		if _, err := h.reconcile(); err != nil {
			t.Fatal(err)
		}
		if got := h.storedDeployment().Spec.Template.Spec.Containers[0].Image; got != "registry.example.com/mirror/pgwatch:6.2.0" {
			t.Errorf("image %q", got)
		}
	})

	// A pod that is on its way out is not one to wait for.
	t.Run("its pod is already going", func(t *testing.T) {
		h := collectorOfImage(t, "ghcr.io/acme/pgwatch")
		pod := runningPod("pgpilot-db-abc")
		if err := h.client.Get(context.Background(), client.ObjectKeyFromObject(pod), pod); err != nil {
			t.Fatal(err)
		}
		pod.Finalizers = []string{"example.com/hold"}
		if err := h.client.Update(context.Background(), pod); err != nil {
			t.Fatal(err)
		}
		if err := h.client.Delete(context.Background(), pod); err != nil {
			t.Fatal(err)
		}
		h.r.ImagePolicy = imagePolicy(t, "registry.example.com/mirror/")
		if result, err := h.reconcile(); err != nil || result.RequeueAfter != 0 {
			t.Errorf("got %+v, %v", result, err)
		}
		if name := h.monitor().Status.PodName; name != "" {
			t.Errorf("status.podName names %q, a pod that is being deleted", name)
		}
	})
}

// A change that cannot be rolled out leaves what runs, here as for any other
// mistake in a monitor: what runs is an image that is allowed.
func TestReconcile_AMonitorThatTurnsToAnImageThatIsNotAllowedKeepsItsCollector(t *testing.T) {
	h := collectorOfImage(t, "registry.example.com/mirror/pgwatch")
	h.r.ImagePolicy = imagePolicy(t, "registry.example.com/mirror/")
	setImageRepository(h, "evil.example.com/miner")
	result, err := h.reconcile()
	if err != nil || result.RequeueAfter != 0 {
		t.Errorf("got %+v, %v", result, err)
	}
	h.expectCondition("Ready", metav1.ConditionFalse, "ImageNotAllowed", "evil.example.com/miner")
	if len(h.deleted) != 0 || len(h.applied) != 0 {
		t.Errorf("deleted %v, applied %v", h.deleted, h.applied)
	}
	if got := h.storedDeployment().Spec.Template.Spec.Containers[0].Image; got != "registry.example.com/mirror/pgwatch:6.2.0" {
		t.Errorf("the collector runs %q", got)
	}
	if name := h.monitor().Status.PodName; name != "pgpilot-db-abc" {
		t.Errorf("status.podName %q: the collector still runs", name)
	}
}

// A collector that the reconcile of its monitor writes names what the monitor
// asks for, which was judged. It is not judged a second time by what the API
// server stored: where the images of Deployments are rewritten when they are
// admitted, to a mirror for example, the operator would remove and recreate
// every Deployment at every reconcile.
func TestReconcile_ACollectorThatIsWrittenIsNotJudgedByWhatIsStored(t *testing.T) {
	h := collectorOfImage(t, "")
	h.r.ImagePolicy = imagePolicy(t, "registry.example.com/mirror/")
	for pass := range 4 {
		// What an admission policy makes of the image after every apply,
		// and a container it adds.
		dep := h.storedDeployment()
		dep.Spec.Template.Spec.Containers[0].Image = "mirror.internal/cybertecpostgresql/pgwatch:6.2.0"
		dep.Spec.Template.Spec.InitContainers = []corev1.Container{{Name: "injected", Image: "mesh.internal/init:1"}}
		if err := h.client.Update(context.Background(), dep); err != nil {
			t.Fatal(err)
		}
		if _, err := h.reconcile(); err != nil {
			t.Fatal(err)
		}
		if len(h.deleted) != 0 || len(collectorRemovals(h)) != 0 {
			t.Fatalf("pass %d: deleted %v", pass, h.deleted)
		}
		h.expectCondition("Ready", metav1.ConditionTrue, "PodRunning", "")
	}
}

// Where a monitor is not reconciled as far as its Deployment, the Deployment
// it has is of an earlier spec, perhaps of a time before there was a list.
// The list is held against what it names.
func TestReconcile_TheListIsHeldAgainstCollectorsOfMonitorsThatAreHeldUp(t *testing.T) {
	// The monitor no longer asks for the image, and cannot be rolled out for
	// another reason. The Deployment still names it.
	t.Run("whatever the monitor asks for now", func(t *testing.T) {
		for name, hold := range map[string]func(*reconcileHarness){
			"its Secret is gone": withoutItsSecret,
			"its sink is turned off": func(h *reconcileHarness) {
				stored := h.monitor()
				stored.Spec.Sinks = pgpilotv1.SinksSpec{}
				if err := h.client.Update(context.Background(), stored); err != nil {
					h.t.Fatal(err)
				}
			},
		} {
			h := collectorOfImage(t, "ghcr.io/acme/pgwatch")
			h.r.ImagePolicy = imagePolicy(t, "registry.example.com/mirror/")
			setImageRepository(h, "") // the operator's default, which is allowed
			hold(h)
			result, err := h.reconcile()
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(h.deleted, []string{"*v1.Deployment pgpilot-db"}) {
				t.Errorf("%s: deleted %v", name, h.deleted)
			}
			if cond := meta.FindStatusCondition(h.monitor().Status.Conditions, "Ready"); cond.Reason == "ImageNotAllowed" {
				t.Errorf("%s: the monitor asks for nothing that is refused, and reports %s", name, cond.Reason)
			}
			// Its pod is still listed: looked at again soon, however long
			// the monitor would otherwise have waited.
			if result.RequeueAfter != notReadyRequeue {
				t.Errorf("%s: another look in %s", name, result.RequeueAfter)
			}
		}
	})

	// One that names only what is allowed stays, as it always did.
	t.Run("a collector of an allowed image is left alone", func(t *testing.T) {
		h := collectorOfImage(t, "registry.example.com/mirror/pgwatch")
		h.r.ImagePolicy = imagePolicy(t, "registry.example.com/mirror/")
		withoutItsSecret(h)
		if _, err := h.reconcile(); err != nil {
			t.Fatal(err)
		}
		h.expectCondition("Ready", metav1.ConditionFalse, "SecretNotFound", "")
		if len(h.deleted) != 0 {
			t.Errorf("deleted %v", h.deleted)
		}
	})

	// A Deployment is judged by every image it names: a container or an
	// init container next to the collector's runs in the same pod.
	t.Run("for an image next to the collector's", func(t *testing.T) {
		for name, add := range map[string]func(*corev1.PodSpec){
			"a container": func(pod *corev1.PodSpec) {
				pod.Containers = append(pod.Containers, corev1.Container{Name: "extra", Image: "evil.example.com/miner:1"})
			},
			"an init container": func(pod *corev1.PodSpec) {
				pod.InitContainers = []corev1.Container{{Name: "extra", Image: "evil.example.com/miner:1"}}
			},
		} {
			h := collectorOfImage(t, "registry.example.com/mirror/pgwatch")
			dep := h.storedDeployment()
			add(&dep.Spec.Template.Spec)
			if err := h.client.Update(context.Background(), dep); err != nil {
				t.Fatal(err)
			}
			h.r.ImagePolicy = imagePolicy(t, "registry.example.com/mirror/")
			withoutItsSecret(h)
			if _, err := h.reconcile(); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(h.deleted, []string{"*v1.Deployment pgpilot-db"}) {
				t.Errorf("%s: deleted %v", name, h.deleted)
			}
		}
	})

	// A monitor of an earlier release whose name can no longer be used has
	// a Deployment that is not applied any more, with whatever image.
	t.Run("of a monitor whose name cannot be used", func(t *testing.T) {
		monitor := unitMonitor()
		monitor.Name, monitor.UID = "db.prod", "the-monitor"
		leftover := &appsv1.Deployment{}
		leftover.Name, leftover.Namespace, leftover.Labels = "pgpilot-db.prod", "team", builder.SystemLabels("db.prod")
		leftover.OwnerReferences = []metav1.OwnerReference{{
			APIVersion: pgpilotv1.GroupVersion.String(), Kind: "PgpilotMonitor", Name: "db.prod", UID: "the-monitor",
			Controller: new(true),
		}}
		leftover.Spec.Template.Spec.Containers = []corev1.Container{{Name: "pgwatch", Image: "evil.example.com/miner:1"}}
		pod := runningPod("pgpilot-db.prod-abc")
		pod.Labels = builder.SystemLabels("db.prod")
		h := newReconcileHarness(t, monitor, unitSecret(), leftover, pod)
		h.r.ImagePolicy = imagePolicy(t, "registry.example.com/mirror/")
		result, err := h.reconcile()
		// Nothing else brings the operator back to such a monitor, and its
		// status would name the pod for good.
		if err != nil || result.RequeueAfter != notReadyRequeue {
			t.Errorf("got %+v, %v", result, err)
		}
		h.expectCondition("Ready", metav1.ConditionFalse, "InvalidName", "")
		if !slices.Equal(h.deleted, []string{"*v1.Deployment pgpilot-db.prod"}) {
			t.Errorf("deleted %v", h.deleted)
		}
	})

	// Garbage collection takes the objects of a monitor that is deleted,
	// but not while a finalizer of someone else's holds the monitor.
	t.Run("of a monitor that is being deleted and held", func(t *testing.T) {
		held := func(t *testing.T) *reconcileHarness {
			h := collectorOfImage(t, "ghcr.io/acme/pgwatch")
			stored := h.monitor()
			stored.Finalizers = []string{"example.com/hold"}
			if err := h.client.Update(context.Background(), stored); err != nil {
				t.Fatal(err)
			}
			if err := h.client.Delete(context.Background(), stored); err != nil {
				t.Fatal(err)
			}
			return h
		}
		h := held(t)
		// Without a list such a monitor is left alone, as it always was,
		// and its collector is not even looked at.
		if _, err := h.reconcile(); err != nil || len(h.deleted) != 0 || slices.Contains(h.read, "Deployment") {
			t.Fatalf("without a list: %v, deleted %v, read %v", err, h.deleted, h.read)
		}
		h.r.ImagePolicy = imagePolicy(t, "registry.example.com/mirror/")
		if _, err := h.reconcile(); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(h.deleted, []string{"*v1.Deployment pgpilot-db"}) {
			t.Errorf("deleted %v", h.deleted)
		}
		if got := collectorRemovals(h); !slices.Equal(got, []string{collectorRemoved}) {
			t.Errorf("events %q", got)
		}

		// A removal that fails is tried again: the error goes back.
		failing := held(t)
		failing.r.ImagePolicy = imagePolicy(t, "registry.example.com/mirror/")
		boom := apierrors.NewServiceUnavailable("etcd leader changed")
		failing.deleteError = func(client.Object) error { return boom }
		if _, err := failing.reconcile(); !errors.Is(err, boom) {
			t.Errorf("got %v", err)
		}
	})

	// Not the monitor's collector, and not the operator's to judge. Its
	// pods are not the monitor's either: nothing to wait for.
	t.Run("a Deployment of that name that is not the monitor's stays", func(t *testing.T) {
		monitor := unitMonitor()
		monitor.Spec.Image.Repository = "evil.example.com/miner"
		theirs := someoneElses(t, "Deployment")
		h := newReconcileHarness(t, monitor, unitSecret(), theirs, runningPod("pgpilot-db-theirs"))
		h.r.ImagePolicy = imagePolicy(t, "registry.example.com/mirror/")
		for range 2 {
			result, err := h.reconcile()
			if err != nil || result.RequeueAfter != 0 {
				t.Errorf("got %+v, %v", result, err)
			}
		}
		h.expectCondition("Ready", metav1.ConditionFalse, "ImageNotAllowed", "")
		if len(h.deleted) != 0 {
			t.Errorf("deleted %v", h.deleted)
		}
	})
}

// A collector that could not be removed still names what it must not: that
// is the operator's to try again, whatever else the reconcile ended with.
func TestReconcile_ACollectorThatCannotBeHeldToTheList(t *testing.T) {
	boom := apierrors.NewServiceUnavailable("etcd leader changed")

	t.Run("the removal fails", func(t *testing.T) {
		for name, tc := range map[string]struct {
			change func(*reconcileHarness)
			reason string
		}{
			"and the monitor still asks for the image": {func(*reconcileHarness) {}, "ImageNotAllowed"},
			"and the monitor is held up for another reason": {func(h *reconcileHarness) {
				setImageRepository(h, "")
				withoutItsSecret(h)
			}, "SecretNotFound"},
		} {
			h := collectorOfImage(t, "ghcr.io/acme/pgwatch")
			h.r.ImagePolicy = imagePolicy(t, "registry.example.com/mirror/")
			tc.change(h)
			h.deleteError = func(client.Object) error { return boom }
			result, err := h.reconcile()
			// The error decides when it is tried again, not the wait the
			// reconcile would have ended with.
			if !errors.Is(err, boom) || result.RequeueAfter != 0 {
				t.Errorf("%s: got %+v, %v", name, result, err)
			}
			if len(h.applied) != 0 || len(collectorRemovals(h)) != 0 {
				t.Errorf("%s: applied %v", name, h.applied)
			}
			h.expectCondition("Ready", metav1.ConditionFalse, tc.reason, "")
		}
	})

	t.Run("the collector cannot be read", func(t *testing.T) {
		h := collectorOfImage(t, "ghcr.io/acme/pgwatch")
		h.r.ImagePolicy = imagePolicy(t, "registry.example.com/mirror/")
		h.getError = func(obj client.Object) error {
			if _, isDeployment := obj.(*appsv1.Deployment); isDeployment {
				return boom
			}
			return nil
		}
		result, err := h.reconcile()
		if !errors.Is(err, boom) || result.RequeueAfter != 0 || !strings.Contains(err.Error(), "allowed image repositories") {
			t.Errorf("got %+v, %v", result, err)
		}
		h.expectCondition("Ready", metav1.ConditionFalse, "ImageNotAllowed", "")
		if len(h.applied) != 0 || len(h.deleted) != 0 {
			t.Errorf("applied %v, deleted %v", h.applied, h.deleted)
		}
	})

	// The pods are not known: nothing is concluded from them.
	t.Run("the pods cannot be listed", func(t *testing.T) {
		h := collectorOfImage(t, "ghcr.io/acme/pgwatch")
		h.r.ImagePolicy = imagePolicy(t, "registry.example.com/mirror/")
		h.podListError = boom
		if result, err := h.reconcile(); err != nil || result.RequeueAfter != 0 {
			t.Errorf("got %+v, %v", result, err)
		}
		if !slices.Equal(h.deleted, []string{"*v1.Deployment pgpilot-db"}) {
			t.Errorf("deleted %v", h.deleted)
		}
	})
}

// A ServiceMonitor is generated unless the monitor says no. Where the
// collector is scraped another way, a Prometheus that also selects the
// ServiceMonitor would scrape every series twice.
func TestReconcile_TheServiceMonitorCanBeTurnedOff(t *testing.T) {
	lifecycleScheme(t)
	settings := func(h *reconcileHarness, serviceMonitor *pgpilotv1.ServiceMonitorSpec) {
		h.t.Helper()
		stored := h.monitor()
		stored.Spec.ServiceMonitor = serviceMonitor
		stored.Generation++
		if err := h.client.Update(context.Background(), stored); err != nil {
			h.t.Fatal(err)
		}
	}

	h := healthyHarness(t)
	h.r.ServiceMonitorEnabled = true
	if _, err := h.reconcile(); err != nil {
		t.Fatal(err)
	}
	if !exists(h, &monitoringv1.ServiceMonitor{}) {
		t.Fatal("no ServiceMonitor to begin with")
	}
	drain(h.recorder)

	settings(h, &pgpilotv1.ServiceMonitorSpec{Enabled: new(false)})
	if _, err := h.reconcile(); err != nil {
		t.Fatal(err)
	}
	if exists(h, &monitoringv1.ServiceMonitor{}) || !exists(h, &corev1.Service{}) {
		t.Error("the ServiceMonitor is still there, or the Service went with it")
	}
	if !slices.Equal(h.deleted, []string{"*v1.ServiceMonitor pgpilot-db"}) {
		t.Errorf("deleted %v", h.deleted)
	}
	if got := removals(h); !slices.Equal(got, []string{"ServiceMonitor pgpilot-db removed: spec.serviceMonitor.enabled is false"}) {
		t.Errorf("events %q", got)
	}
	if cond := meta.FindStatusCondition(h.monitor().Status.Conditions, "ServiceMonitorApplied"); cond != nil {
		t.Errorf("a monitor that is to have no ServiceMonitor still reports on one: %+v", cond)
	}
	h.expectCondition("Ready", metav1.ConditionTrue, "PodRunning", "")

	// Not made again, and nothing more said.
	if _, err := h.reconcile(); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(h.applied, "ServiceMonitor") || len(h.deleted) != 0 || len(removals(h)) != 0 {
		t.Errorf("applied %v, deleted %v", h.applied, h.deleted)
	}

	// Turned on again, with settings of its own.
	settings(h, &pgpilotv1.ServiceMonitorSpec{
		Enabled:  new(true),
		Interval: &metav1.Duration{Duration: 60e9},
		Labels:   map[string]pgpilotv1.LabelValue{"release": "kube-prometheus-stack"},
	})
	if _, err := h.reconcile(); err != nil {
		t.Fatal(err)
	}
	var sm monitoringv1.ServiceMonitor
	if err := h.client.Get(context.Background(), client.ObjectKey{Namespace: "team", Name: "pgpilot-db"}, &sm); err != nil {
		t.Fatal(err)
	}
	if sm.Labels["release"] != "kube-prometheus-stack" || sm.Spec.Endpoints[0].Interval != "60s" ||
		sm.Spec.Endpoints[0].ScrapeTimeout != "10s" {
		t.Errorf("ServiceMonitor %+v, labels %v", sm.Spec.Endpoints[0], sm.Labels)
	}
	h.expectCondition("ServiceMonitorApplied", metav1.ConditionTrue, "Applied", "")

	// A cluster without the API: nothing to remove, nothing to ask.
	off := healthyHarness(t)
	settings(off, &pgpilotv1.ServiceMonitorSpec{Enabled: new(false)})
	if _, err := off.reconcile(); err != nil {
		t.Fatal(err)
	}
	if len(off.deleted) != 0 || slices.Contains(off.read, "ServiceMonitor") {
		t.Errorf("deleted %v, read %v", off.deleted, off.read)
	}
}
