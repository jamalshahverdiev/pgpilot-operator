package builder

import (
	"regexp"
	"testing"
	"time"

	monitoringv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	pgpilotv1 "github.com/jamalshahverdiev/pgpilot-operator/api/v1"
)

func TestBuildServiceMonitor_BasicShape(t *testing.T) {
	monitor := newTestMonitor()
	sm := BuildServiceMonitor(monitor)

	if sm.Name != testDeploymentName {
		t.Errorf("name: got %q, want %q", sm.Name, testDeploymentName)
	}
	if sm.Namespace != testMonitorNS {
		t.Errorf("namespace: got %q, want %q", sm.Namespace, testMonitorNS)
	}
}

func TestBuildServiceMonitor_Selector(t *testing.T) {
	monitor := newTestMonitor()
	sm := BuildServiceMonitor(monitor)

	sel := sm.Spec.Selector.MatchLabels
	if sel[LabelAppInstance] != testMonitorName {
		t.Errorf("selector instance: got %q", sel[LabelAppInstance])
	}
	if sel[LabelAppName] != AppName {
		t.Errorf("selector name: got %q", sel[LabelAppName])
	}
}

func TestBuildServiceMonitor_Endpoint(t *testing.T) {
	monitor := newTestMonitor()
	sm := BuildServiceMonitor(monitor)

	if len(sm.Spec.Endpoints) != 1 {
		t.Fatalf("endpoints: got %d, want 1", len(sm.Spec.Endpoints))
	}
	ep := sm.Spec.Endpoints[0]
	if ep.Port != "metrics" {
		t.Errorf("port name: got %q, want %q", ep.Port, "metrics")
	}
	if ep.Interval != "30s" {
		t.Errorf("interval: got %q, want %q", string(ep.Interval), "30s")
	}
	if ep.ScrapeTimeout != "10s" {
		t.Errorf("scrapeTimeout: got %q, want %q", string(ep.ScrapeTimeout), "10s")
	}
	// pgwatch stamps a sample with the time its query ran, and rate() over
	// a counter is only exact with those timestamps. Turning them off was
	// tried and taken back: it makes every rate() of every monitor uneven
	// to close gaps in a few metrics on long intervals.
	if ep.HonorTimestamps != nil {
		t.Errorf("honorTimestamps: got %v, want it left at the default", *ep.HonorTimestamps)
	}
}

func TestBuildServiceMonitor_NamespaceSelector(t *testing.T) {
	monitor := newTestMonitor()
	sm := BuildServiceMonitor(monitor)

	ns := sm.Spec.NamespaceSelector.MatchNames
	if len(ns) != 1 || ns[0] != testMonitorNS {
		t.Errorf("namespace selector: got %v, want [team-test]", ns)
	}
}

func TestBuildServiceMonitor_Labels_MergeServiceMetadata(t *testing.T) {
	monitor := newTestMonitor()
	monitor.Spec.ServiceMetadata.Labels = map[string]pgpilotv1.LabelValue{"team": "ops"}
	sm := BuildServiceMonitor(monitor)

	if sm.Labels["team"] != "ops" {
		t.Error("user label not merged onto ServiceMonitor")
	}
	if sm.Labels[LabelAppName] != AppName {
		t.Error("system label missing from ServiceMonitor")
	}
}

// pgwatch labels every series with the namespace of its monitor. The target
// has that label already; the scraped one would be kept as
// exported_namespace on every series, and is removed where it only repeats
// the target's. A metric with a tag_namespace column carries that column's
// value there: it must stay, or the rows of the metric become one series.
func TestBuildServiceMonitor_RemovesTheNamespaceLabelOnlyWhereItRepeatsTheTargets(t *testing.T) {
	monitor := newTestMonitor()
	relabel := BuildServiceMonitor(monitor).Spec.Endpoints[0].MetricRelabelConfigs
	if len(relabel) != 1 {
		t.Fatalf("metricRelabelings: %+v", relabel)
	}
	rule := relabel[0]
	if rule.Action != "replace" || len(rule.SourceLabels) != 1 || rule.SourceLabels[0] != "exported_namespace" ||
		rule.TargetLabel != "exported_namespace" || rule.Replacement == nil || *rule.Replacement != "" {
		t.Errorf("the rule does not empty exported_namespace: %+v", rule)
	}
	// Prometheus anchors the expression; a namespace is a DNS label and
	// holds nothing an expression would read as more than itself.
	if rule.Regex != testMonitorNS || rule.Separator != nil || rule.Modulus != 0 {
		t.Errorf("the rule applies to %q, want the monitor's namespace %q alone", rule.Regex, testMonitorNS)
	}
	other := newTestMonitor()
	other.Namespace = "another"
	if got := BuildServiceMonitor(other).Spec.Endpoints[0].MetricRelabelConfigs[0].Regex; got != "another" {
		t.Errorf("a monitor in another namespace: regex %q", got)
	}
	if NamespaceTag != "namespace" {
		t.Errorf("the tag is %q; the rule above and the docs name the label namespace", NamespaceTag)
	}
}

// A monitor that says nothing about its ServiceMonitor gets the one it
// always got.
func TestBuildServiceMonitor_Settings(t *testing.T) {
	seconds := func(n int) *metav1.Duration { return &metav1.Duration{Duration: time.Duration(n) * time.Second} }
	for name, tc := range map[string]struct {
		settings              *pgpilotv1.ServiceMonitorSpec
		wantInterval, wantOut string
	}{
		"nothing said":                  {nil, "30s", "10s"},
		"an empty block":                {&pgpilotv1.ServiceMonitorSpec{}, "30s", "10s"},
		"a longer interval":             {&pgpilotv1.ServiceMonitorSpec{Interval: seconds(90)}, "90s", "10s"},
		"an interval below the timeout": {&pgpilotv1.ServiceMonitorSpec{Interval: seconds(5)}, "5s", "5s"},
		"a timeout of its own":          {&pgpilotv1.ServiceMonitorSpec{ScrapeTimeout: seconds(25)}, "30s", "25s"},
		"both": {
			&pgpilotv1.ServiceMonitorSpec{Interval: seconds(120), ScrapeTimeout: seconds(60)}, "120s", "60s",
		},
		// The API server refuses it; a timeout beyond the interval would
		// make Prometheus refuse the whole ServiceMonitor.
		"a timeout beyond the interval": {
			&pgpilotv1.ServiceMonitorSpec{Interval: seconds(15), ScrapeTimeout: seconds(20)}, "15s", "15s",
		},
		"fractions of a second": {
			&pgpilotv1.ServiceMonitorSpec{
				Interval:      &metav1.Duration{Duration: 2500 * time.Millisecond},
				ScrapeTimeout: &metav1.Duration{Duration: 1500 * time.Millisecond},
			}, "2500ms", "1500ms",
		},
		"zero is not set": {&pgpilotv1.ServiceMonitorSpec{Interval: seconds(0), ScrapeTimeout: seconds(0)}, "30s", "10s"},
	} {
		t.Run(name, func(t *testing.T) {
			monitor := newTestMonitor()
			monitor.Spec.ServiceMonitor = tc.settings
			endpoint := BuildServiceMonitor(monitor).Spec.Endpoints[0]
			if string(endpoint.Interval) != tc.wantInterval || string(endpoint.ScrapeTimeout) != tc.wantOut {
				t.Errorf("interval %q, scrapeTimeout %q; want %q and %q",
					endpoint.Interval, endpoint.ScrapeTimeout, tc.wantInterval, tc.wantOut)
			}
			// What Prometheus reads as a duration: digits and one unit.
			for _, d := range []monitoringv1.Duration{endpoint.Interval, endpoint.ScrapeTimeout} {
				if !regexp.MustCompile(`^[1-9][0-9]*(ms|s)$`).MatchString(string(d)) {
					t.Errorf("%q is not a duration Prometheus reads", d)
				}
			}
		})
	}
}

// The labels a Prometheus selects ServiceMonitors by go on the
// ServiceMonitor alone. Those of the Service are on it as before, and give
// way where both name a key; the operator's own give way to nothing.
func TestBuildServiceMonitor_OwnLabels(t *testing.T) {
	monitor := newTestMonitor()
	monitor.Spec.ServiceMetadata.Labels = map[string]pgpilotv1.LabelValue{"team": "users", "release": "of-the-service"}
	monitor.Spec.ServiceMonitor = &pgpilotv1.ServiceMonitorSpec{Labels: map[string]pgpilotv1.LabelValue{
		"release": "kube-prometheus-stack", LabelAppName: "mine", "empty": "",
	}}
	labels := BuildServiceMonitor(monitor).Labels
	for key, want := range map[string]string{
		"release": "kube-prometheus-stack", "team": "users", "empty": "", LabelAppName: AppName, LabelMonitorName: monitor.Name,
	} {
		if got, has := labels[key]; !has || got != want {
			t.Errorf("label %s = %q (set: %v), want %q", key, got, has, want)
		}
	}
	// They are the ServiceMonitor's: the Service does not get them.
	if got := BuildService(monitor).Labels["release"]; got != "of-the-service" {
		t.Errorf("the Service carries release=%q", got)
	}
	// And the monitor's own maps are left as they were.
	if monitor.Spec.ServiceMetadata.Labels["release"] != "of-the-service" || len(monitor.Spec.ServiceMonitor.Labels) != 3 {
		t.Errorf("the monitor was changed: %+v", monitor.Spec)
	}
}

func TestServiceMonitorWanted(t *testing.T) {
	for name, tc := range map[string]struct {
		settings *pgpilotv1.ServiceMonitorSpec
		want     bool
	}{
		"nothing said":   {nil, true},
		"an empty block": {&pgpilotv1.ServiceMonitorSpec{}, true},
		"turned on":      {&pgpilotv1.ServiceMonitorSpec{Enabled: new(true)}, true},
		"turned off":     {&pgpilotv1.ServiceMonitorSpec{Enabled: new(false)}, false},
	} {
		monitor := newTestMonitor()
		monitor.Spec.ServiceMonitor = tc.settings
		if got := ServiceMonitorWanted(monitor); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
