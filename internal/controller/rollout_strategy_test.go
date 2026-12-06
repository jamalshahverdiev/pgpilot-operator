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
	"strings"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"

	pgpilotv1 "github.com/jamalshahverdiev/pgpilot-operator/api/v1"
)

func withStrategy(monitor *pgpilotv1.PgpilotMonitor, strategy pgpilotv1.RolloutStrategy) *pgpilotv1.PgpilotMonitor {
	monitor.Spec.Rollout = &pgpilotv1.RolloutSpec{Strategy: strategy}
	return monitor
}

// setStrategyOf changes the strategy of the stored monitor, as an edit does;
// empty takes the field away.
func setStrategyOf(h *reconcileHarness, strategy pgpilotv1.RolloutStrategy) {
	h.t.Helper()
	stored := h.monitor()
	stored.Spec.Rollout = nil
	if strategy != "" {
		stored.Spec.Rollout = &pgpilotv1.RolloutSpec{Strategy: strategy}
	}
	stored.Generation++
	if err := h.client.Update(context.Background(), stored); err != nil {
		h.t.Fatal(err)
	}
}

func (h *reconcileHarness) expectApplied(want string) {
	h.t.Helper()
	if got := strings.Join(h.applied, ","); got != want {
		h.t.Errorf("applied %q, want %q", got, want)
	}
}

// refusedOverTheDefault is what the API server answers to Recreate on a
// Deployment that still has the rolling update it was created with.
func refusedOverTheDefault() error {
	return apierrors.NewInvalid(schema.GroupKind{Group: "apps", Kind: "Deployment"}, "pgpilot-db", field.ErrorList{
		field.Forbidden(field.NewPath("spec", "strategy", "rollingUpdate"),
			"may not be specified when strategy `type` is 'Recreate'"),
	})
}

// A monitor that says nothing of the rollout is applied as it always was:
// one apply of the Deployment, and nothing about its strategy.
func TestReconcile_WithoutARolloutTheStrategyIsNotTouched(t *testing.T) {
	h := newReconcileHarness(t, unitMonitor(), unitSecret())
	for range 2 {
		if _, err := h.reconcile(); err != nil {
			t.Fatal(err)
		}
		h.expectApplied("ConfigMap,Deployment,Service")
	}
	if strategy := h.storedDeployment().Spec.Strategy; strategy.Type != "" || strategy.RollingUpdate != nil {
		t.Errorf("the Deployment was applied with the strategy %+v", strategy)
	}
}

// The strategy is a second apply, of nothing but the strategy, made once.
func TestReconcile_TheStrategyOfANewCollector(t *testing.T) {
	for wanted, want := range map[pgpilotv1.RolloutStrategy]appsv1.DeploymentStrategy{
		pgpilotv1.RolloutStrategyRecreate: {Type: appsv1.RecreateDeploymentStrategyType},
		pgpilotv1.RolloutStrategyRollingUpdate: {
			Type: appsv1.RollingUpdateDeploymentStrategyType,
			RollingUpdate: &appsv1.RollingUpdateDeployment{
				MaxSurge: new(intstr.FromInt32(1)), MaxUnavailable: new(intstr.FromInt32(0)),
			},
		},
	} {
		t.Run(string(wanted), func(t *testing.T) {
			h := newReconcileHarness(t, withStrategy(unitMonitor(), wanted), unitSecret())
			if _, err := h.reconcile(); err != nil {
				t.Fatal(err)
			}
			// After the Deployment: there is none to set it on before.
			h.expectApplied("ConfigMap,Deployment,Deployment/strategy:" + string(wanted) + ",Service")
			stored := h.storedDeployment()
			if got := stored.Spec.Strategy; got.Type != want.Type ||
				(got.RollingUpdate == nil) != (want.RollingUpdate == nil) ||
				(got.RollingUpdate != nil && (*got.RollingUpdate.MaxSurge != *want.RollingUpdate.MaxSurge ||
					*got.RollingUpdate.MaxUnavailable != *want.RollingUpdate.MaxUnavailable)) {
				t.Errorf("the Deployment has the strategy %+v", got)
			}
			// What it was created with is still all there.
			if len(stored.Spec.Template.Spec.Containers) != 1 || stored.Spec.Selector == nil ||
				!metav1.IsControlledBy(stored, h.monitor()) {
				t.Errorf("the apply of the strategy took something of the Deployment away: %+v", stored.Spec)
			}

			// In place: nothing more is sent for it.
			if _, err := h.reconcile(); err != nil {
				t.Fatal(err)
			}
			h.expectApplied("ConfigMap,Deployment,Service")
		})
	}
}

// A Deployment starts with the rolling update the API server gives it, and
// Recreate is refused over that. The operator then takes the rolling update
// over first, written out, and takes it away with the second apply.
func TestReconcile_RecreateOverTheRollingUpdateOfTheAPIServer(t *testing.T) {
	h := newReconcileHarness(t, withStrategy(unitMonitor(), pgpilotv1.RolloutStrategyRecreate), unitSecret())
	refusals := 0
	h.applyError = func(obj client.Object) error {
		if strategyOf(obj) == "Recreate" && refusals == 0 {
			refusals++
			return refusedOverTheDefault()
		}
		return nil
	}
	if _, err := h.reconcile(); err != nil {
		t.Fatal(err)
	}
	h.expectApplied("ConfigMap,Deployment,Deployment/strategy:Recreate,Deployment/strategy:RollingUpdate," +
		"Deployment/strategy:Recreate,Service")
	if got := h.storedDeployment().Spec.Strategy.Type; got != appsv1.RecreateDeploymentStrategyType {
		t.Errorf("the Deployment has the strategy %q", got)
	}
	h.expectCondition("Ready", metav1.ConditionFalse, "RolloutInProgress", "")

	t.Run("a refusal that stays is the monitor's state, not a failure", func(t *testing.T) {
		h := newReconcileHarness(t, withStrategy(unitMonitor(), pgpilotv1.RolloutStrategyRecreate), unitSecret())
		h.applyError = func(obj client.Object) error {
			if strategyOf(obj) == "Recreate" {
				return refusedOverTheDefault()
			}
			return nil
		}
		result, err := h.reconcile()
		if err != nil || result.RequeueAfter == 0 {
			t.Errorf("got %+v, %v", result, err)
		}
		h.expectCondition("Ready", metav1.ConditionFalse, "ApplyRejected",
			"Deployment pgpilot-db was rejected by the API server")
		// The collector itself was applied.
		if len(h.storedDeployment().Spec.Template.Spec.Containers) != 1 {
			t.Error("the Deployment is not there")
		}
	})

	t.Run("a request that fails is retried", func(t *testing.T) {
		h := newReconcileHarness(t, withStrategy(unitMonitor(), pgpilotv1.RolloutStrategyRecreate), unitSecret())
		boom := apierrors.NewServiceUnavailable("etcd leader changed")
		h.applyError = func(obj client.Object) error {
			if strings.HasPrefix(strategyOf(obj), "a whole") {
				return nil
			}
			return boom
		}
		if _, err := h.reconcile(); !errors.Is(err, boom) {
			t.Errorf("got %v", err)
		}
		h.expectApplied("ConfigMap,Deployment,Deployment/strategy:Recreate")
		h.expectCondition("Ready", metav1.ConditionFalse, "ApplyFailed", "Deployment pgpilot-db could not be applied")
	})
}

// A monitor that is edited to another strategy and another pod at once: the
// strategy goes first, so that the pod is replaced the way the monitor asks
// for now.
func TestReconcile_TheStrategyIsSetBeforeThePodTemplateChanges(t *testing.T) {
	h := newReconcileHarness(t, unitMonitor(), unitSecret(), runningPod("pgpilot-db-abc"))
	h.deploymentStatus = rolledOut
	if _, err := h.reconcile(); err != nil {
		t.Fatal(err)
	}
	h.expectApplied("ConfigMap,Deployment,Service")

	stored := h.monitor()
	stored.Spec.Rollout = &pgpilotv1.RolloutSpec{Strategy: pgpilotv1.RolloutStrategyRecreate}
	stored.Spec.Database.CustomTags = map[string]string{"env": "changed"}
	stored.Generation++
	if err := h.client.Update(context.Background(), stored); err != nil {
		t.Fatal(err)
	}
	if _, err := h.reconcile(); err != nil {
		t.Fatal(err)
	}
	h.expectApplied("ConfigMap,Deployment/strategy:Recreate,Deployment,Service")

	t.Run("and is taken back when the field is emptied", func(t *testing.T) {
		setStrategyOf(h, "")
		if _, err := h.reconcile(); err != nil {
			t.Fatal(err)
		}
		// After the Deployment: only what the apply returns says whose the
		// strategy is.
		h.expectApplied("ConfigMap,Deployment,Deployment/strategy:none,Service")
		if _, err := h.reconcile(); err != nil {
			t.Fatal(err)
		}
		h.expectApplied("ConfigMap,Deployment,Service")
	})

	t.Run("from one strategy to the other in one apply", func(t *testing.T) {
		setStrategyOf(h, pgpilotv1.RolloutStrategyRollingUpdate)
		if _, err := h.reconcile(); err != nil {
			t.Fatal(err)
		}
		h.expectApplied("ConfigMap,Deployment/strategy:RollingUpdate,Deployment,Service")
		setStrategyOf(h, pgpilotv1.RolloutStrategyRecreate)
		if _, err := h.reconcile(); err != nil {
			t.Fatal(err)
		}
		h.expectApplied("ConfigMap,Deployment/strategy:Recreate,Deployment,Service")
	})
}

// A Deployment of the monitor's name that is not the monitor's is not
// written to, its strategy included.
func TestReconcile_TheStrategyOfSomeoneElsesDeploymentIsLeftAlone(t *testing.T) {
	foreign := &appsv1.Deployment{}
	foreign.Name, foreign.Namespace = "pgpilot-db", "team"
	h := newReconcileHarness(t, withStrategy(unitMonitor(), pgpilotv1.RolloutStrategyRecreate), unitSecret(), foreign)
	if _, err := h.reconcile(); err != nil {
		t.Fatal(err)
	}
	h.expectApplied("ConfigMap")
	h.expectCondition("Ready", metav1.ConditionFalse, "NameConflict", "Deployment pgpilot-db already exists")
}

// What a rollout that is under way is said to be depends on the strategy:
// under Recreate nothing keeps running.
func TestCollectorState_SaysWhatTheStrategyDoesToThePreviousPod(t *testing.T) {
	rolling := &appsv1.Deployment{}
	rolling.Spec.Replicas = new(int32(1))
	rolling.Status = appsv1.DeploymentStatus{Replicas: 2, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1}
	_, reason, message := collectorState(rolling, nil)
	if reason != reasonRolloutInProgress || !strings.HasSuffix(message, "the pod of the previous spec keeps running until then") {
		t.Errorf("a rolling update: %s, %s", reason, message)
	}

	for name, status := range map[string]appsv1.DeploymentStatus{
		"the old pod is still counted": {Replicas: 1, UpdatedReplicas: 0, ReadyReplicas: 1, AvailableReplicas: 1},
		"the old pod is gone":          {},
		"the new pod is not ready yet": {Replicas: 1, UpdatedReplicas: 1},
	} {
		recreated := &appsv1.Deployment{}
		recreated.Spec.Replicas = new(int32(1))
		recreated.Spec.Strategy.Type = appsv1.RecreateDeploymentStrategyType
		recreated.Status = status
		ready, reason, message := collectorState(recreated, nil)
		if ready || strings.Contains(message, "keeps running") {
			t.Errorf("%s: ready %v, %s: %s", name, ready, reason, message)
		}
		if status.UpdatedReplicas == 0 && !strings.HasSuffix(message, "with the Recreate strategy the pod of the "+
			"previous spec is stopped first, and no collector runs until then") {
			t.Errorf("%s: %s: %s", name, reason, message)
		}
	}
}

// What the API server does with the strategy of a Deployment is its own: the
// refusal of Recreate over its defaults, who owns a field after which apply,
// what an apply of nothing gives back. The specs below run the operator
// against a real one.
var _ = Describe("Rollout strategy of a collector", func() {
	var ns string

	deployment := func(g Gomega, name string) *appsv1.Deployment {
		var dep appsv1.Deployment
		g.Expect(k8sClient.Get(context.TODO(), types.NamespacedName{Namespace: ns, Name: "pgpilot-" + name}, &dep)).
			To(Succeed())
		return &dep
	}
	// strategy returns the type and, for a rolling update, surge and
	// unavailable as written.
	strategy := func(g Gomega, name string) string {
		s := deployment(g, name).Spec.Strategy
		if s.RollingUpdate == nil {
			return string(s.Type)
		}
		return string(s.Type) + " " + s.RollingUpdate.MaxSurge.String() + "/" + s.RollingUpdate.MaxUnavailable.String()
	}
	const (
		byDefault = "RollingUpdate 25%/25%"
		rolling   = "RollingUpdate 1/0"
		recreated = "Recreate"
	)
	edit := func(name string, change func(spec map[string]any)) {
		GinkgoHelper()
		Eventually(func(g Gomega) {
			monitor := minimalMonitor(ns, name)
			g.Expect(k8sClient.Get(context.TODO(), client.ObjectKeyFromObject(monitor), monitor)).To(Succeed())
			spec, _ := monitor.Object["spec"].(map[string]any)
			change(spec)
			g.Expect(k8sClient.Update(context.TODO(), monitor)).To(Succeed())
		}, timeout, interval).Should(Succeed())
	}
	setStrategy := func(value string) func(spec map[string]any) {
		return func(spec map[string]any) {
			if value == "" {
				delete(spec, "rollout")
				return
			}
			spec["rollout"] = map[string]any{"strategy": value}
		}
	}
	monitorWithSink := func(name string) *unstructured.Unstructured {
		return withSpec(minimalMonitor(ns, name), map[string]any{"enabled": true}, "sinks", "prometheus")
	}

	BeforeEach(func() {
		ns = testNamespace("test-rollout-")
		secret := &corev1.Secret{StringData: map[string]string{"username": "pgwatch", "password": "secret"}}
		secret.Name, secret.Namespace = "pg-creds", ns
		createForSpec(secret)
	})

	It("is left to the API server for a monitor that names none", func() {
		createForSpec(monitorWithSink("plain"))
		Eventually(func(g Gomega) { g.Expect(strategy(g, "plain")).To(Equal(byDefault)) }, timeout, interval).
			Should(Succeed())
		Expect(deployment(Default, "plain").ManagedFields).To(HaveLen(1), "one apply, under one name")
	})

	It("is Recreate from the start for a monitor that asks for it", func() {
		createForSpec(withSpec(monitorWithSink("fresh"), "Recreate", "rollout", "strategy"))
		Eventually(func(g Gomega) { g.Expect(strategy(g, "fresh")).To(Equal(recreated)) }, timeout, interval).
			Should(Succeed())
	})

	It("is changed on the Deployment a monitor already has, back and forth, without touching the pod", func() {
		createForSpec(monitorWithSink("existing"))
		Eventually(func(g Gomega) { g.Expect(strategy(g, "existing")).To(Equal(byDefault)) }, timeout, interval).
			Should(Succeed())
		template := deployment(Default, "existing").Spec.Template

		By("asking for Recreate, which the API server refuses over its own rolling update")
		edit("existing", setStrategy("Recreate"))
		Eventually(func(g Gomega) { g.Expect(strategy(g, "existing")).To(Equal(recreated)) }, timeout, interval).
			Should(Succeed())

		By("asking for a rolling update")
		edit("existing", setStrategy("RollingUpdate"))
		Eventually(func(g Gomega) { g.Expect(strategy(g, "existing")).To(Equal(rolling)) }, timeout, interval).
			Should(Succeed())

		By("and for Recreate again")
		edit("existing", setStrategy("Recreate"))
		Eventually(func(g Gomega) { g.Expect(strategy(g, "existing")).To(Equal(recreated)) }, timeout, interval).
			Should(Succeed())

		By("emptying the field: the API server's default is back")
		edit("existing", setStrategy(""))
		Eventually(func(g Gomega) { g.Expect(strategy(g, "existing")).To(Equal(byDefault)) }, timeout, interval).
			Should(Succeed())
		Expect(deployment(Default, "existing").ManagedFields).To(HaveLen(1), "nothing is left of the second apply")

		Expect(deployment(Default, "existing").Spec.Template).To(Equal(template),
			"a change of the strategy must not replace the pod")
		// And the monitor says nothing went wrong on the way.
		var monitor pgpilotv1.PgpilotMonitor
		Expect(k8sClient.Get(context.TODO(), types.NamespacedName{Namespace: ns, Name: "existing"}, &monitor)).
			To(Succeed())
		for _, condition := range monitor.Status.Conditions {
			Expect(condition.Reason).NotTo(BeElementOf("ApplyRejected", "ApplyFailed"), condition.Message)
		}
	})

	It("takes a change of the pod and of the strategy in one edit", func() {
		createForSpec(monitorWithSink("both"))
		Eventually(func(g Gomega) { g.Expect(strategy(g, "both")).To(Equal(byDefault)) }, timeout, interval).
			Should(Succeed())
		generation := deployment(Default, "both").Spec.Template.Annotations["pgpilot.io/config-hash"]

		edit("both", func(spec map[string]any) {
			setStrategy("Recreate")(spec)
			spec["database"].(map[string]any)["customTags"] = map[string]any{"env": "changed"}
		})
		Eventually(func(g Gomega) {
			g.Expect(strategy(g, "both")).To(Equal(recreated))
			g.Expect(deployment(g, "both").Spec.Template.Annotations["pgpilot.io/config-hash"]).NotTo(Equal(generation))
		}, timeout, interval).Should(Succeed())
	})

	// Someone set the strategy on the Deployment by hand, before there was
	// a field for it. A monitor that names none leaves that as it is.
	It("leaves a strategy that was patched onto the Deployment alone while the monitor names none", func() {
		createForSpec(monitorWithSink("by-hand"))
		Eventually(func(g Gomega) { g.Expect(strategy(g, "by-hand")).To(Equal(byDefault)) }, timeout, interval).
			Should(Succeed())
		patched := deployment(Default, "by-hand")
		Expect(k8sClient.Patch(context.TODO(), patched, client.RawPatch(types.MergePatchType,
			[]byte(`{"spec":{"strategy":{"type":"Recreate","rollingUpdate":null}}}`)))).To(Succeed())

		By("changing the monitor, which applies the Deployment again")
		edit("by-hand", func(spec map[string]any) {
			spec["database"].(map[string]any)["customTags"] = map[string]any{"env": "changed"}
		})
		Eventually(func(g Gomega) {
			g.Expect(deployment(g, "by-hand").Spec.Template.Annotations["pgpilot.io/config-hash"]).
				NotTo(Equal(patched.Spec.Template.Annotations["pgpilot.io/config-hash"]))
		}, timeout, interval).Should(Succeed())
		Consistently(func(g Gomega) { g.Expect(strategy(g, "by-hand")).To(Equal(recreated)) }, "3s", interval).
			Should(Succeed())

		By("naming a strategy on the monitor, which wins")
		edit("by-hand", setStrategy("RollingUpdate"))
		Eventually(func(g Gomega) { g.Expect(strategy(g, "by-hand")).To(Equal(rolling)) }, timeout, interval).
			Should(Succeed())
	})

	It("is refused by the API server when it is neither of the two", func() {
		expectInvalid(withSpec(monitorWithSink("typo"), "recreate", "rollout", "strategy"), "spec.rollout.strategy")
		expectInvalid(withSpec(monitorWithSink("typo"), "OnDelete", "rollout", "strategy"), "spec.rollout.strategy")
		// An empty block is a monitor that names none.
		createForSpec(withSpec(monitorWithSink("empty"), map[string]any{}, "rollout"))
		Eventually(func(g Gomega) { g.Expect(strategy(g, "empty")).To(Equal(byDefault)) }, timeout, interval).
			Should(Succeed())
	})
})
