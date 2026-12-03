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
	"os"
	"path/filepath"
	"regexp"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	pgpilotv1 "github.com/jamalshahverdiev/pgpilot-operator/api/v1"
)

var yamlDocSeparator = regexp.MustCompile(`(?m)^---\s*$`)

// pgpilotObjects returns every pgpilot.io object found in a YAML text.
func pgpilotObjects(text, source string) []*unstructured.Unstructured {
	GinkgoHelper()
	var out []*unstructured.Unstructured
	for _, doc := range yamlDocSeparator.Split(text, -1) {
		if strings.TrimSpace(doc) == "" {
			continue
		}
		obj := map[string]any{}
		Expect(yaml.Unmarshal([]byte(doc), &obj)).To(Succeed(), "parse a document of %s", source)
		u := &unstructured.Unstructured{Object: obj}
		if u.GroupVersionKind().Group != pgpilotv1.GroupVersion.Group {
			continue
		}
		out = append(out, u)
	}
	return out
}

// yamlBlocks returns the fenced yaml code blocks of a Markdown text.
func yamlBlocks(markdown string) []string {
	matches := regexp.MustCompile("(?s)```ya?ml\n(.*?)```").FindAllStringSubmatch(markdown, -1)
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		out = append(out, m[1])
	}
	return out
}

// The manifests we hand to users have to pass the validation we ship: a
// sample that the API server rejects is the first thing a new user meets.
var _ = Describe("Shipped manifests", func() {
	root := filepath.Join("..", "..")
	var ns string

	BeforeEach(func() {
		created := &corev1.Namespace{}
		created.GenerateName = "test-samples-"
		Expect(k8sClient.Create(context.TODO(), created)).To(Succeed())
		ns = created.Name
	})

	apply := func(objs []*unstructured.Unstructured, source string) {
		GinkgoHelper()
		for _, obj := range objs {
			obj.SetNamespace(ns)
			Expect(k8sClient.Create(context.TODO(), obj)).To(Succeed(),
				"%s %q from %s must be accepted by the API server", obj.GetKind(), obj.GetName(), source)
			DeferCleanup(func() { _ = k8sClient.Delete(context.TODO(), obj) })
		}
	}

	It("accepts every sample under config/samples", func() {
		files, err := filepath.Glob(filepath.Join(root, "config", "samples", "pgpilot_v1_*.yaml"))
		Expect(err).NotTo(HaveOccurred())
		Expect(files).NotTo(BeEmpty(), "no samples found")

		total := 0
		for _, f := range files {
			data, err := os.ReadFile(f)
			Expect(err).NotTo(HaveOccurred())
			objs := pgpilotObjects(string(data), f)
			Expect(objs).NotTo(BeEmpty(), "%s contains no pgpilot.io object", f)
			apply(objs, f)
			total += len(objs)
		}
		Expect(total).To(BeNumerically(">=", 3), "expected the monitor, inline-credentials and library samples")
	})

	// The e2e suite and hack/integration-test.sh apply these to a cluster.
	// Here every object of them is sent to an API server that refuses what
	// kubectl would refuse, an unknown field included, and the library is
	// changed the way the suite changes it: a manifest that is wrong fails in
	// seconds, without a cluster.
	It("accepts the manifests of the e2e suite", func() {
		strict := client.WithFieldValidation(k8sClient, metav1.FieldValidationStrict)
		objectsOf := func(name string) []*unstructured.Unstructured {
			GinkgoHelper()
			file := filepath.Join(root, "test", "e2e", "testdata", name)
			data, err := os.ReadFile(file)
			Expect(err).NotTo(HaveOccurred())
			var out []*unstructured.Unstructured
			for _, doc := range yamlDocSeparator.Split(string(data), -1) {
				obj := map[string]any{}
				Expect(yaml.Unmarshal([]byte(doc), &obj)).To(Succeed(), "parse a document of %s", file)
				if len(obj) == 0 {
					continue // comments only
				}
				u := &unstructured.Unstructured{Object: obj}
				// The suite's namespaces are the manifests' own; here each
				// spec has one.
				Expect(u.GetNamespace()).To(BeElementOf("e2e-database", "e2e-monitors"), "%s of %s", u.GetKind(), file)
				u.SetNamespace(ns)
				out = append(out, u)
			}
			return out
		}

		kinds := map[string]int{}
		for _, name := range []string{"database.yaml", "library.yaml", "monitor.yaml"} {
			for _, obj := range objectsOf(name) {
				Expect(strict.Create(context.TODO(), obj)).To(Succeed(),
					"%s %q of %s must be accepted by the API server", obj.GetKind(), obj.GetName(), name)
				DeferCleanup(func() { _ = k8sClient.Delete(context.TODO(), obj) })
				kinds[obj.GetKind()]++
			}
		}
		Expect(kinds).To(Equal(map[string]int{
			"Deployment": 1, "Service": 1, "Secret": 1, "PgpilotMonitor": 1, "PgpilotMetricLibrary": 1,
		}))

		// The second library file is applied over the first.
		changed := objectsOf("library-with-users.yaml")
		Expect(changed).To(HaveLen(1))
		stored := &unstructured.Unstructured{}
		stored.SetGroupVersionKind(changed[0].GroupVersionKind())
		Expect(k8sClient.Get(context.TODO(), client.ObjectKeyFromObject(changed[0]), stored)).To(Succeed(),
			"library-with-users.yaml changes the library of library.yaml: same name, same namespace")
		changed[0].SetResourceVersion(stored.GetResourceVersion())
		Expect(strict.Update(context.TODO(), changed[0])).To(Succeed(), "the changed library must be accepted")

		// Every file was looked at.
		files, err := filepath.Glob(filepath.Join(root, "test", "e2e", "testdata", "*.yaml"))
		Expect(err).NotTo(HaveOccurred())
		Expect(files).To(HaveLen(4), "a manifest of the e2e suite that this spec does not create")
	})

	// Complete manifests in the documentation are copied by users as they
	// are. Fragments (a block without apiVersion/kind) are not objects and
	// are skipped by pgpilotObjects.
	DescribeTable("accepts the complete manifests shown in the documentation",
		func(doc string) {
			data, err := os.ReadFile(filepath.Join(root, doc))
			Expect(err).NotTo(HaveOccurred())

			total := 0
			for i, block := range yamlBlocks(string(data)) {
				objs := pgpilotObjects(block, doc)
				// Different blocks of one page reuse names to show an
				// object evolving; only the first of each is created.
				var fresh []*unstructured.Unstructured
				for _, obj := range objs {
					existing := obj.DeepCopy()
					existing.SetNamespace(ns)
					if err := k8sClient.Get(context.TODO(),
						client.ObjectKeyFromObject(existing), existing); err == nil {
						// Already created from an earlier block: validate
						// this version as an update instead.
						obj.SetNamespace(ns)
						obj.SetResourceVersion(existing.GetResourceVersion())
						Expect(k8sClient.Update(context.TODO(), obj)).To(Succeed(),
							"block %d of %s: %s %q must be accepted as an update", i, doc, obj.GetKind(), obj.GetName())
						total++
						continue
					}
					fresh = append(fresh, obj)
				}
				apply(fresh, doc)
				total += len(fresh)
			}
			Expect(total).To(BeNumerically(">", 0), "%s shows no complete pgpilot.io manifest", doc)
		},
		Entry("README", "README.md"),
		Entry("quickstart", filepath.Join("docs", "quickstart.md")),
	)
})
