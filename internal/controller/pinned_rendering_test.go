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
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/yaml"

	pgpilotv1 "github.com/jamalshahverdiev/pgpilot-operator/api/v1"
	"github.com/jamalshahverdiev/pgpilot-operator/internal/builder"
)

const (
	// pinnedRelease is the release whose monitors are kept under testdata:
	// its CRDs, the manifests of monitors written for it, and what its
	// operator rendered for each of them.
	pinnedRelease   = "v1.1.0"
	pinnedCRDs      = "crds-" + pinnedRelease
	pinnedMonitors  = "monitors-" + pinnedRelease
	pinnedNamespace = "team-pinned"
	// The version of the credentials is that of Secret objects, which no
	// file can hold; the rendering is pinned with this in its place. How
	// the version is made of them is pinned on its own
	// (TestCredentialsVersion_IsWhatItWas).
	pinnedCredentialsVersion = "credentials-version-of-the-test"
	// updatePinned, set to 1, rewrites the renderings with what is rendered
	// now. Only for a change of the rendering that is meant: the diff of the
	// files is then what every stored monitor gets at the upgrade.
	updatePinned = "UPDATE_PINNED_RENDERING"
)

// pinnedCase is one manifest of testdata/monitors-<release>: a monitor and
// the metric libraries it names.
type pinnedCase struct {
	name    string
	objects []*unstructured.Unstructured
}

// readPinnedCases reads the manifests, sorted by name. Every object is put
// into the one namespace the files were rendered for: the namespace is part
// of what is rendered.
func readPinnedCases() []pinnedCase {
	GinkgoHelper()
	files, err := filepath.Glob(filepath.Join("testdata", pinnedMonitors, "*.yaml"))
	Expect(err).NotTo(HaveOccurred())
	var cases []pinnedCase
	for _, file := range files {
		if strings.HasSuffix(file, ".rendered.yaml") {
			continue
		}
		data, err := os.ReadFile(file)
		Expect(err).NotTo(HaveOccurred())
		one := pinnedCase{name: strings.TrimSuffix(filepath.Base(file), ".yaml")}
		for document := range bytes.SplitSeq(data, []byte("\n---\n")) {
			object := &unstructured.Unstructured{}
			Expect(yaml.Unmarshal(document, &object.Object)).To(Succeed(), "%s", file)
			object.SetNamespace(pinnedNamespace)
			one.objects = append(one.objects, object)
		}
		Expect(one.objects).NotTo(BeEmpty(), "%s", file)
		Expect(one.objects[0].GetKind()).To(Equal("PgpilotMonitor"), "%s begins with its monitor", file)
		Expect(one.objects[0].GetName()).To(Equal(one.name), "%s holds the monitor of that name", file)
		cases = append(cases, one)
	}
	Expect(len(cases)).To(BeNumerically(">=", 20), "manifests under testdata/%s", pinnedMonitors)
	return cases
}

// renderPinned renders everything the operator generates for a monitor, the
// way the reconciler asks the builder for it, as one YAML document for each
// object. The metric definitions of a ConfigMap are replaced by their hash:
// with a preset next to definitions of the monitor's own they are the whole
// registry of the pgwatch release.
//
// What the reconciler refuses before it renders anything is asked first: a
// stored monitor that a release began to refuse would keep the collector it
// has, with nothing new reaching it, and be rendered here as if all was well.
func renderPinned(c client.Client, key types.NamespacedName) string {
	GinkgoHelper()
	var monitor pgpilotv1.PgpilotMonitor
	Expect(c.Get(context.TODO(), key, &monitor)).To(Succeed())
	libraries := make([]pgpilotv1.PgpilotMetricLibrary, 0, len(monitor.Spec.Metrics.FromLibraries))
	for _, ref := range monitor.Spec.Metrics.FromLibraries {
		var library pgpilotv1.PgpilotMetricLibrary
		Expect(c.Get(context.TODO(), types.NamespacedName{Namespace: key.Namespace, Name: ref.Name}, &library)).
			To(Succeed())
		libraries = append(libraries, library)
	}
	Expect(builder.ValidateMonitorName(monitor.Name)).To(Succeed(), "%s would report InvalidName", key.Name)
	Expect(builder.HasSink(&monitor)).To(BeTrue(), "%s would report NoSinkEnabled", key.Name)
	Expect(unusableMetrics(&monitor, libraries)).To(BeEmpty(), "%s would report InvalidMetric", key.Name)

	merged := builder.MergeMetrics(monitor.Spec.Metrics, libraries)
	config, hash, err := builder.BuildConfigMap(&monitor, merged)
	Expect(err).NotTo(HaveOccurred())
	if definitions, has := config.Data[builder.MetricsKey]; has {
		config.Data[builder.MetricsKey] = fmt.Sprintf("sha256:%x (%d bytes)",
			sha256.Sum256([]byte(definitions)), len(definitions))
	}
	image, err := builder.ImagePolicy{}.Check(&monitor)
	Expect(err).NotTo(HaveOccurred(), "%s would report ImageNotAllowed", key.Name)

	objects := []any{config}
	if builder.HasInlineCredentials(&monitor) {
		objects = append(objects, builder.BuildCredentialsSecret(&monitor))
	}
	objects = append(objects, builder.BuildDeployment(&monitor, merged,
		builder.PodTemplateVersions{Config: hash, Credentials: pinnedCredentialsVersion},
		builder.RunAsUser(CollectorUser{}.RunAsUserIn(monitor.Namespace)), builder.Image(image)))
	if builder.PrometheusSinkEnabled(&monitor) {
		objects = append(objects, builder.BuildService(&monitor))
		if builder.ServiceMonitorWanted(&monitor) {
			objects = append(objects, builder.BuildServiceMonitor(&monitor))
		}
	}

	var out strings.Builder
	for i, object := range objects {
		if i > 0 {
			out.WriteString("---\n")
		}
		document, err := yaml.Marshal(object)
		Expect(err).NotTo(HaveOccurred())
		out.Write(document)
	}
	return out.String()
}

// linesThatDiffer shows where two renderings part: the lines of each that
// the other does not have at that place, a dozen at most.
func linesThatDiffer(pinned, rendered string) string {
	was, is := strings.Split(pinned, "\n"), strings.Split(rendered, "\n")
	var out strings.Builder
	shown := 0
	for i := 0; i < max(len(was), len(is)) && shown < 12; i++ {
		var a, b string
		if i < len(was) {
			a = was[i]
		}
		if i < len(is) {
			b = is[i]
		}
		if a == b {
			continue
		}
		shown++
		fmt.Fprintf(&out, "    line %d\n      pinned:   %s\n      rendered: %s\n", i+1, a, b)
	}
	return out.String()
}

// A release must not change what the monitors of the release before it get,
// unless it means to. A stored monitor is rendered again by the new operator
// at its first reconcile: a ConfigMap of another content is another hash and
// a new pod, a pod template that differs is a new pod, a label that differs
// is a Service that selects nothing or a series under another name. None of
// that shows in a test that builds a monitor and looks for what it expects.
//
// This spec keeps, under testdata, monitors as a user of the pinned release
// wrote them, and what its operator rendered for each. It stores them in an
// API server that has the CRDs of that release, installs the current CRDs
// over them, as an upgrade does, and renders them with the current builder.
// The files were written from the tree of the release tag, whose builder,
// API and CRDs this spec was added to unchanged.
//
// It runs in an API server of its own, without a manager: nothing reconciles
// the objects, and the namespace can have the name the files were made for.
var _ = Describe("Monitors stored by the release before", Ordered, ContinueOnFailure, func() {
	var (
		c     client.Client
		cases []pinnedCase
		// What the API server held for each object before the CRDs were
		// upgraded, by kind and name: the spec with the defaults of the
		// pinned release.
		storedSpec map[string]any
	)

	stored := func(g Gomega, object *unstructured.Unstructured) *unstructured.Unstructured {
		read := &unstructured.Unstructured{}
		read.SetAPIVersion(object.GetAPIVersion())
		read.SetKind(object.GetKind())
		g.Expect(c.Get(context.TODO(), client.ObjectKeyFromObject(object), read)).To(Succeed())
		return read
	}
	id := func(object *unstructured.Unstructured) string { return object.GetKind() + " " + object.GetName() }
	// each calls do for every object of every manifest. A library that two
	// manifests name would be one object; they do not share any.
	each := func(do func(one pinnedCase, object *unstructured.Unstructured)) {
		for _, one := range cases {
			for _, object := range one.objects {
				do(one, object)
			}
		}
	}

	BeforeAll(func() {
		env := &envtest.Environment{
			CRDDirectoryPaths:     []string{filepath.Join("testdata", pinnedCRDs)},
			ErrorIfCRDPathMissing: true,
		}
		if dir := envtestBinaryDir(envtestAssetsFromEnv(), filepath.Join("..", "..", "bin", "k8s")); dir != "" {
			env.BinaryAssetsDirectory = dir
		}
		restConfig, err := env.Start()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(env.Stop()).To(Succeed()) })
		c, err = client.New(restConfig, client.Options{Scheme: scheme.Scheme})
		Expect(err).NotTo(HaveOccurred())

		namespace := &corev1.Namespace{}
		namespace.Name = pinnedNamespace
		Expect(c.Create(context.TODO(), namespace)).To(Succeed())

		By("storing the monitors under the CRDs of " + pinnedRelease)
		cases = readPinnedCases()
		storedSpec = map[string]any{}
		for _, one := range cases {
			// Libraries first: the order of the file is that of a reader.
			// As kubectl sends them: a field the release did not have is
			// refused, not dropped, so that a manifest pins what it says.
			for _, object := range slices.Backward(one.objects) {
				Expect(storedSpec).NotTo(HaveKey(id(object)), "%s is in two manifests", id(object))
				Expect(c.Create(context.TODO(), object.DeepCopy(), client.FieldValidation("Strict"))).To(Succeed(),
					"%s of %s.yaml has to be valid under the CRDs of %s, or it proves nothing",
					id(object), one.name, pinnedRelease)
				storedSpec[id(object)] = stored(Default, object).Object["spec"]
			}
		}

		By("installing the CRDs of this tree over them")
		installed, err := envtest.InstallCRDs(restConfig, envtest.CRDInstallOptions{
			Paths: []string{filepath.Join("..", "..", "config", "crd", "bases")}, ErrorIfPathMissing: true,
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(installed).To(HaveLen(2))
	})

	// A default that a new CRD gives an existing field, or a new field,
	// changes every stored object the moment it is read, without anyone
	// having written to it. The image tag of the release before v1.1.0 was
	// such a default, and took a migration to get rid of. There is no file
	// to write again for this one: such a default is not to be added.
	//
	// The API server serves a changed definition a moment after it took it.
	// Read once, an object could still come from the definition before.
	It("are read as they were stored", func() {
		Consistently(func(g Gomega) {
			each(func(_ pinnedCase, object *unstructured.Unstructured) {
				g.Expect(stored(g, object).Object["spec"]).To(Equal(storedSpec[id(object)]),
					"the CRDs of this tree change the stored spec of %s", id(object))
			})
		}, "2s", "200ms").Should(Succeed())
	})

	// What a user of the pinned release applied, they apply again: from a
	// repository, at every deploy. A rule that this tree added, or made
	// stricter, would refuse it. An API server from Kubernetes 1.30 lets a
	// stored object that breaks a new rule be written to as long as the
	// value is not touched, so the spec after this one does not show it.
	It("are still accepted as they were written", func() {
		each(func(one pinnedCase, object *unstructured.Unstructured) {
			again := object.DeepCopy()
			again.SetName(object.GetName() + "-again")
			Expect(c.Create(context.TODO(), again, client.DryRunAll, client.FieldValidation("Strict"))).To(Succeed(),
				"%s of %s.yaml is refused by the CRDs of this tree", id(object), one.name)
		})
	})

	It("can still be written to, and the status of the monitors", func() {
		each(func(_ pinnedCase, object *unstructured.Unstructured) {
			touched := stored(Default, object)
			touched.SetLabels(map[string]string{"touched-after": "the-upgrade"})
			Expect(c.Update(context.TODO(), touched)).To(Succeed(), "an update of %s", id(object))
			if object.GetKind() == "PgpilotMonitor" {
				Expect(c.Status().Patch(context.TODO(), stored(Default, object), client.RawPatch(types.MergePatchType,
					[]byte(`{"status":{"ready":false,"configHash":"written-after-the-upgrade"}}`)))).
					To(Succeed(), "a status write for %s", id(object))
			}
			Expect(stored(Default, object).Object["spec"]).To(Equal(storedSpec[id(object)]),
				"writing to %s changed its spec", id(object))
		})
	})

	It("are rendered as that release rendered them", func() {
		update := os.Getenv(updatePinned) == "1"
		expected := map[string]bool{}
		var differing []string
		for _, one := range cases {
			file := filepath.Join("testdata", pinnedMonitors, one.name+".rendered.yaml")
			expected[filepath.Base(file)] = true
			rendered := renderPinned(c, types.NamespacedName{Namespace: pinnedNamespace, Name: one.name})
			if update {
				Expect(os.WriteFile(file, []byte(rendered), 0o644)).To(Succeed())
				continue
			}
			pinned, err := os.ReadFile(file)
			Expect(err).NotTo(HaveOccurred(),
				"no rendering is pinned for %s; write it with %s=1 from the tree of %s",
				one.name, updatePinned, pinnedRelease)
			if rendered != string(pinned) {
				differing = append(differing, one.name+":\n"+linesThatDiffer(string(pinned), rendered))
			}
		}
		Expect(differing).To(BeEmpty(),
			"%d monitors are rendered differently from %s, and every stored monitor like them would get that "+
				"at the upgrade. If it is meant, say so in the changelog and write the files again with %s=1.\n%s",
			len(differing), pinnedRelease, updatePinned, strings.Join(differing, ""))
		// And no file of a monitor that is gone.
		files, err := filepath.Glob(filepath.Join("testdata", pinnedMonitors, "*.rendered.yaml"))
		Expect(err).NotTo(HaveOccurred())
		for _, file := range files {
			Expect(expected).To(HaveKey(filepath.Base(file)), "%s belongs to no manifest", file)
		}
		Expect(update).To(BeFalse(), "the files were written, not compared: run again without %s", updatePinned)
	})
})
