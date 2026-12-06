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

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	pgpilotv1 "github.com/jamalshahverdiev/pgpilot-operator/api/v1"
	"github.com/jamalshahverdiev/pgpilot-operator/internal/builder"
)

// rolloutFieldOwner is the name under which the operator sets the strategy
// of a collector's Deployment, and nothing else of it.
//
// The Deployment itself is applied as fieldOwner without a strategy, as it
// always was: the API server fills in a rolling update, and those values
// belong to nobody. Recreate cannot be applied over them
// ("spec.strategy.rollingUpdate: Forbidden: may not be specified when
// strategy `type` is 'Recreate'"): whoever applies it has to own the block of
// the rolling update first, to be able to take it away. Doing that under the
// name the Deployment is applied with would put the strategy into that apply
// for good, for every monitor, and a strategy that someone patched onto a
// Deployment by hand would be overwritten at the next reconcile.
//
// Under a name of its own the strategy is a second, small apply. What it set
// is known from the object (the entry of this manager), so that leaving the
// field of the monitor empty again gives the strategy back, and a Deployment
// this manager never wrote to is left as it is found.
const rolloutFieldOwner = "pgpilot-operator-rollout"

// wantedStrategy is the strategy the monitor asks for; empty when it leaves
// the strategy alone.
func wantedStrategy(monitor *pgpilotv1.PgpilotMonitor) pgpilotv1.RolloutStrategy {
	if monitor.Spec.Rollout == nil {
		return ""
	}
	return monitor.Spec.Rollout.Strategy
}

// rollingUpdate is a rolling update written out: the new pod first, and the
// old one only once the new one is available. With the one replica of a
// collector it is what the percentages of the API server's default come to.
func rollingUpdate() map[string]any {
	return map[string]any{
		"type":          string(appsv1.RollingUpdateDeploymentStrategyType),
		"rollingUpdate": map[string]any{"maxSurge": int64(1), "maxUnavailable": int64(0)},
	}
}

func recreate() map[string]any {
	return map[string]any{"type": string(appsv1.RecreateDeploymentStrategyType)}
}

// hasStrategy reports whether the Deployment has the strategy that is wanted.
func hasStrategy(dep *appsv1.Deployment, wanted pgpilotv1.RolloutStrategy) bool {
	strategy := dep.Spec.Strategy
	switch wanted {
	case pgpilotv1.RolloutStrategyRecreate:
		return strategy.Type == appsv1.RecreateDeploymentStrategyType
	case pgpilotv1.RolloutStrategyRollingUpdate:
		rolling := strategy.RollingUpdate
		return strategy.Type == appsv1.RollingUpdateDeploymentStrategyType && rolling != nil &&
			rolling.MaxSurge != nil && *rolling.MaxSurge == intstr.FromInt32(1) &&
			rolling.MaxUnavailable != nil && *rolling.MaxUnavailable == intstr.FromInt32(0)
	}
	return false
}

// setsStrategy reports whether the strategy of the Deployment was set by the
// operator: only an apply leaves an entry under that name.
func setsStrategy(dep *appsv1.Deployment) bool {
	for _, entry := range dep.ManagedFields {
		if entry.Manager == rolloutFieldOwner && entry.Operation == metav1.ManagedFieldsOperationApply {
			return true
		}
	}
	return false
}

// applyStrategy applies the strategy, and nothing but the strategy, to the
// Deployment of the monitor, and returns the Deployment as it is then. A nil
// strategy applies nothing at all, which gives up what an earlier apply set:
// the API server then goes back to its default.
//
// The object that is sent holds no selector and no template. It is not a
// Deployment that could be created, so the request cannot make one where
// none is.
func (r *PgpilotMonitorReconciler) applyStrategy(
	ctx context.Context, monitor *pgpilotv1.PgpilotMonitor, strategy map[string]any,
) (*appsv1.Deployment, error) {
	partial := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]any{
			"name":      builder.ResourceName(monitor.Name),
			"namespace": monitor.Namespace,
		},
	}}
	if strategy != nil {
		partial.Object["spec"] = map[string]any{"strategy": strategy}
	}
	//nolint:staticcheck // SA1019: as serverSideApply
	if err := r.Patch(ctx, partial, client.Apply, client.FieldOwner(rolloutFieldOwner), client.ForceOwnership); err != nil {
		return nil, err
	}
	stored := &appsv1.Deployment{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(partial.Object, stored); err != nil {
		return nil, err
	}
	return stored, nil
}

// setStrategy gives the Deployment the strategy that is wanted.
//
// Recreate is refused while the Deployment carries the block of a rolling
// update that this manager does not own, which is how every Deployment
// starts. It is then applied in two steps: the rolling update written out,
// which takes the block over without changing what the Deployment does, and
// Recreate, which takes it away.
func (r *PgpilotMonitorReconciler) setStrategy(
	ctx context.Context, monitor *pgpilotv1.PgpilotMonitor, wanted pgpilotv1.RolloutStrategy,
) (*appsv1.Deployment, error) {
	if wanted != pgpilotv1.RolloutStrategyRecreate {
		return r.applyStrategy(ctx, monitor, rollingUpdate())
	}
	stored, err := r.applyStrategy(ctx, monitor, recreate())
	if !apierrors.IsInvalid(err) {
		return stored, err
	}
	if _, err := r.applyStrategy(ctx, monitor, rollingUpdate()); err != nil {
		return nil, err
	}
	return r.applyStrategy(ctx, monitor, recreate())
}

// strategyBeforeTheRollout sets the strategy a monitor asks for on the
// Deployment it already has, before that Deployment is applied: a change of
// the monitor that also changes the pod is then rolled out the way the
// monitor asks for now, not the way the Deployment was set up before.
//
// It looks at the cache, which is where a Deployment of the monitor is. One
// that is not there yet gets its strategy once it has been created
// (strategyAfterTheRollout).
func (r *PgpilotMonitorReconciler) strategyBeforeTheRollout(
	ctx context.Context, monitor *pgpilotv1.PgpilotMonitor,
) error {
	wanted := wantedStrategy(monitor)
	if wanted == "" {
		return nil
	}
	existing := &appsv1.Deployment{}
	key := client.ObjectKey{Namespace: monitor.Namespace, Name: builder.ResourceName(monitor.Name)}
	if err := r.Get(ctx, key, existing); err != nil {
		return client.IgnoreNotFound(err)
	}
	// Not the monitor's: the apply that follows says so, and leaves it.
	if !metav1.IsControlledBy(existing, monitor) || hasStrategy(existing, wanted) {
		return nil
	}
	_, err := r.setStrategy(ctx, monitor, wanted)
	return err
}

// strategyAfterTheRollout brings the strategy of the Deployment that was
// just applied in line with the monitor, and returns the strategy the
// Deployment has then.
//
// With the field of the monitor empty, the operator takes back what it set,
// and only that: a Deployment whose strategy it never set is left as it is,
// whatever its strategy.
func (r *PgpilotMonitorReconciler) strategyAfterTheRollout(
	ctx context.Context, monitor *pgpilotv1.PgpilotMonitor, applied *appsv1.Deployment,
) (appsv1.DeploymentStrategy, error) {
	wanted := wantedStrategy(monitor)
	var (
		stored *appsv1.Deployment
		err    error
	)
	switch {
	case wanted == "" && setsStrategy(applied):
		stored, err = r.applyStrategy(ctx, monitor, nil)
	case wanted != "" && (!hasStrategy(applied, wanted) || !setsStrategy(applied)):
		stored, err = r.setStrategy(ctx, monitor, wanted)
	default:
		return applied.Spec.Strategy, nil
	}
	if err != nil {
		return applied.Spec.Strategy, err
	}
	return stored.Spec.Strategy, nil
}
