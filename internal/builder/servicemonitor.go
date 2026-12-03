package builder

import (
	"strconv"
	"time"

	monitoringv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	pgpilotv1 "github.com/jamalshahverdiev/pgpilot-operator/api/v1"
)

// exportedNamespaceLabel is what Prometheus calls a scraped namespace label
// on a target that has one of its own.
const exportedNamespaceLabel = "exported_" + NamespaceTag

// Scrape settings of a generated ServiceMonitor unless the monitor says
// otherwise.
const (
	defaultScrapeInterval = 30 * time.Second
	defaultScrapeTimeout  = 10 * time.Second
)

// ServiceMonitorWanted reports whether the monitor is to have a
// ServiceMonitor: it has unless spec.serviceMonitor.enabled says no. Whether
// there is anything to scrape, and whether the cluster knows the kind, is
// not asked here.
func ServiceMonitorWanted(monitor *pgpilotv1.PgpilotMonitor) bool {
	settings := monitor.Spec.ServiceMonitor
	return settings == nil || settings.Enabled == nil || *settings.Enabled
}

// scrapeSchedule returns how often and for how long at most the collector of
// the monitor is scraped. A timeout longer than the interval is one a
// Prometheus refuses the whole ServiceMonitor for: the default timeout gives
// way to an interval that is shorter.
func scrapeSchedule(monitor *pgpilotv1.PgpilotMonitor) (interval, timeout time.Duration) {
	interval, timeout = defaultScrapeInterval, defaultScrapeTimeout
	settings := monitor.Spec.ServiceMonitor
	if settings != nil && settings.Interval != nil && settings.Interval.Duration > 0 {
		interval = settings.Interval.Duration
	}
	if settings != nil && settings.ScrapeTimeout != nil && settings.ScrapeTimeout.Duration > 0 {
		timeout = settings.ScrapeTimeout.Duration
	}
	return interval, min(timeout, interval)
}

// prometheusDuration writes a duration the way Prometheus reads one: whole
// units, no fractions ("90s", "1500ms"; Go would write "1m30s" and "1.5s").
func prometheusDuration(d time.Duration) monitoringv1.Duration {
	if d%time.Second == 0 {
		return monitoringv1.Duration(strconv.FormatInt(int64(d/time.Second), 10) + "s")
	}
	return monitoringv1.Duration(strconv.FormatInt(d.Milliseconds(), 10) + "ms")
}

// BuildServiceMonitor creates a prometheus-operator ServiceMonitor that
// scrapes the pgwatch metrics Service. This should only be called when
// the monitoring.coreos.com/v1 CRD is present in the cluster.
func BuildServiceMonitor(monitor *pgpilotv1.PgpilotMonitor) *monitoringv1.ServiceMonitor {
	name := ResourceName(monitor.Name)
	sysLabels := SystemLabels(monitor.Name)
	// The labels of the Service, as before there were any of its own, and
	// then its own, which win where both name a key.
	labels := monitor.Spec.ServiceMetadata.LabelMap()
	if settings := monitor.Spec.ServiceMonitor; settings != nil && len(settings.Labels) > 0 {
		own := make(map[string]string, len(settings.Labels))
		for key, value := range settings.Labels {
			own[key] = string(value)
		}
		labels = MergeLabels(own, labels)
	}
	interval, timeout := scrapeSchedule(monitor)

	return &monitoringv1.ServiceMonitor{
		APIVersion: "monitoring.coreos.com/v1", Kind: "ServiceMonitor",
		Name:      name,
		Namespace: monitor.Namespace,
		Labels:    MergeLabels(sysLabels, labels),
		Spec: monitoringv1.ServiceMonitorSpec{
			Selector: metav1.LabelSelector{
				MatchLabels: map[string]string{
					LabelAppInstance: monitor.Name,
					LabelAppName:     AppName,
				},
			},
			NamespaceSelector: monitoringv1.NamespaceSelector{
				MatchNames: []string{monitor.Namespace},
			},
			Endpoints: []monitoringv1.Endpoint{
				{
					Port:          metricsPortName,
					Interval:      prometheusDuration(interval),
					ScrapeTimeout: prometheusDuration(timeout),
					// honorTimestamps is left at its default, true, on
					// purpose. pgwatch stamps every sample with the time
					// its query ran; with those timestamps rate() over a
					// counter is exact. Stamped with the time of the scrape
					// instead, a counter collected once a minute and
					// scraped twice becomes a staircase, and every rate()
					// swings by the share one collection has in its window.
					// What the default costs is that a metric collected
					// less often than every five minutes has gaps; see
					// docs/observability.md for how to query those.
					//
					// Every series carries the namespace of its monitor
					// as a label of pgwatch's own (NamespaceTag). The
					// target has a namespace label already, so Prometheus
					// keeps the scraped one as exported_namespace: the
					// same value a second time on every series. It is
					// emptied, which removes it, where it says what the
					// target says and only there. A metric with a
					// tag_namespace column has that column in the label
					// instead, the one thing that tells its rows apart.
					MetricRelabelConfigs: []monitoringv1.RelabelConfig{{
						SourceLabels: []monitoringv1.LabelName{exportedNamespaceLabel},
						Regex:        monitor.Namespace,
						TargetLabel:  exportedNamespaceLabel,
						Replacement:  new(""),
						Action:       "replace",
					}},
				},
			},
		},
	}
}
