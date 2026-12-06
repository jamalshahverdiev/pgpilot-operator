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

package v1

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// SSLMode describes the TLS policy pgwatch uses when connecting to the target
// database. Values mirror libpq's sslmode.
// +kubebuilder:validation:Enum=disable;allow;prefer;require;verify-ca;verify-full
type SSLMode string

const (
	SSLModeDisable    SSLMode = "disable"
	SSLModeAllow      SSLMode = "allow"
	SSLModePrefer     SSLMode = "prefer"
	SSLModeRequire    SSLMode = "require"
	SSLModeVerifyCA   SSLMode = "verify-ca"
	SSLModeVerifyFull SSLMode = "verify-full"
)

// DatabaseRef describes how pgwatch should reach the monitored PostgreSQL.
//
// Credentials can be supplied in two ways:
//
//  1. Inline (for dev/test): set `username` and `password` directly. Values
//     are stored in etcd in clear text — avoid in production.
//  2. Secret-based (recommended): set `credentialsSecret` pointing at a
//     Secret in the same namespace. The operator only references the
//     Secret; it does not copy its contents.
//
// Exactly one of the two methods must be provided.
// +kubebuilder:validation:XValidation:rule="(has(self.username) && has(self.password)) != has(self.credentialsSecret)",message="set either inline username+password or credentialsSecret, not both (and not neither)"
// +kubebuilder:validation:XValidation:rule="!has(self.username) || has(self.password)",message="password is required when username is set inline"
// +kubebuilder:validation:XValidation:rule="!has(self.password) || has(self.username)",message="username is required when password is set inline"
// +kubebuilder:validation:XValidation:rule="!has(self.tls) || !has(self.tls.caSecretRef) || (has(self.sslmode) && self.sslmode in ['require', 'verify-ca', 'verify-full'])",message="tls.caSecretRef needs sslmode require, verify-ca or verify-full: with any other the server's certificate is not checked against it"
// +kubebuilder:validation:XValidation:rule="!has(self.tls) || !has(self.tls.clientCertSecretRef) || (has(self.sslmode) && self.sslmode != 'disable')",message="tls.clientCertSecretRef needs an sslmode other than disable: a connection without TLS presents no certificate"
type DatabaseRef struct {
	// host of the PostgreSQL server: a DNS name, an IPv4 address or an IPv6
	// address (with or without square brackets). The port goes into `port`,
	// not here, and characters that have a meaning in a connection URL are
	// not accepted.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^([A-Za-z0-9._-]+|\[?[0-9A-Fa-f]*:[0-9A-Fa-f:.]*:[0-9A-Fa-f:.]*\]?)$`
	Host string `json:"host"`

	// port of the PostgreSQL server.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	// +kubebuilder:default=5432
	// +optional
	Port int32 `json:"port,omitempty"`

	// database is the logical database name pgwatch connects to.
	// PostgreSQL limits identifiers to 63 bytes.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Database string `json:"database"`

	// sslmode selects TLS behaviour (libpq sslmode semantics).
	// +kubebuilder:default=disable
	// +optional
	SSLMode SSLMode `json:"sslmode,omitempty"`

	// username is the database user. Prefer credentialsSecret for production
	// — values set here are part of this object, stored in etcd in clear
	// text and readable by everyone who may read it. The operator hands them
	// to the collector through a Secret it generates,
	// pgpilot-<name>-credentials.
	// +kubebuilder:validation:MinLength=1
	// +optional
	Username string `json:"username,omitempty"`

	// password is the database password. See the note on `username` — only
	// suitable for dev/test.
	// +kubebuilder:validation:MinLength=1
	// +optional
	Password string `json:"password,omitempty"`

	// credentialsSecret references a Secret in the same namespace that
	// holds the connection credentials. Preferred over inline username/
	// password.
	// +optional
	CredentialsSecret *CredentialsSecretRef `json:"credentialsSecret,omitempty"`

	// tls names the certificates for the connection: the certificate
	// authority the server's certificate is checked against, and a client
	// certificate for a server that asks for one. Whether TLS is used at
	// all, and how strictly the server is checked, is what sslmode says,
	// which is "disable" unless it is set: certificates are refused with
	// an sslmode that would leave them unused.
	// +optional
	TLS *DatabaseTLS `json:"tls,omitempty"`

	// customTags are added to every measurement as additional labels.
	// Useful for `env`, `team`, `tier`, etc. Passed through to pgwatch
	// source configuration verbatim.
	//
	// Keys become label names. On the Prometheus sink a character outside
	// `[a-zA-Z0-9_]` is exported as `_` (`team-name` becomes `team_name`),
	// so prefer plain label names. Three kinds of key cannot work and are
	// rejected: an empty key, a key starting with `__` (reserved by
	// Prometheus; pgwatch then fails to export every series of the
	// database) and `dbname`, which pgwatch sets to the monitor name.
	//
	// The operator adds the tag `namespace`, the namespace of the monitor,
	// to every source. A `namespace` key set here is replaced by it.
	// +kubebuilder:validation:MaxProperties=32
	// +kubebuilder:validation:XValidation:rule="self.all(k, size(k) > 0 && !k.startsWith('__') && k != 'dbname')",message="customTags keys must not be empty, must not start with __ and must not be dbname"
	// +optional
	CustomTags map[string]string `json:"customTags,omitempty"`
}

// DatabaseTLS names the Secrets, in the namespace of the monitor, that hold
// the certificates for the connection to the database. The collector pod
// mounts them read-only; the operator checks that they exist and replaces
// the pod when one of them changes.
type DatabaseTLS struct {
	// caSecretRef names the Secret with the certificate authority (one or
	// more PEM certificates) that the server's certificate has to be signed
	// by. It is what sslmode verify-ca and verify-full check against;
	// without it they go by the certificate authorities of the pgwatch
	// image, which are the public ones and know nothing of a private CA.
	// With sslmode require it makes the collector check the certificate
	// as verify-ca does.
	// +optional
	CASecretRef *CASecretRef `json:"caSecretRef,omitempty"`

	// clientCertSecretRef names the Secret with a client certificate and
	// its private key, for a server that asks for one (pg_hba.conf method
	// "cert", or clientcert=verify-full). A Secret of type
	// kubernetes.io/tls has the keys this expects by default.
	// +optional
	ClientCertSecretRef *ClientCertSecretRef `json:"clientCertSecretRef,omitempty"`
}

// CASecretRef points at a certificate authority in a Secret.
type CASecretRef struct {
	// name of the Secret.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	Name string `json:"name"`

	// key inside the Secret that holds the PEM certificates. Defaults to
	// "ca.crt".
	// +kubebuilder:default=ca.crt
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[-._a-zA-Z0-9]*$`
	// +optional
	Key string `json:"key,omitempty"`
}

// ClientCertSecretRef points at a client certificate and its key in a Secret.
type ClientCertSecretRef struct {
	// name of the Secret.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	Name string `json:"name"`

	// certKey is the key inside the Secret that holds the PEM certificate.
	// Defaults to "tls.crt".
	// +kubebuilder:default=tls.crt
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[-._a-zA-Z0-9]*$`
	// +optional
	CertKey string `json:"certKey,omitempty"`

	// keyKey is the key inside the Secret that holds the PEM private key,
	// not encrypted. Defaults to "tls.key".
	// +kubebuilder:default=tls.key
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[-._a-zA-Z0-9]*$`
	// +optional
	KeyKey string `json:"keyKey,omitempty"`
}

// CredentialsSecretRef points at a Secret in the same namespace as the
// PgpilotMonitor. Only the keys are read — the operator does not copy the
// Secret anywhere else.
type CredentialsSecretRef struct {
	// name of the Secret. It has to be a valid Secret name: lower-case
	// letters, digits, '-' and '.', starting and ending with a letter or
	// digit.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	Name string `json:"name"`

	// usernameKey is the key inside the Secret containing the database
	// username. Defaults to "username".
	// +kubebuilder:default=username
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[-._a-zA-Z0-9]*$`
	// +optional
	UsernameKey string `json:"usernameKey,omitempty"`

	// passwordKey is the key inside the Secret containing the database
	// password. Defaults to "password".
	// +kubebuilder:default=password
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[-._a-zA-Z0-9]*$`
	// +optional
	PasswordKey string `json:"passwordKey,omitempty"`
}

// MetricsSpec selects which metrics pgwatch collects. The effective
// metrics.yaml is the union of:
//
//  1. the chosen pgwatch built-in preset (if any),
//  2. all metrics from every referenced PgpilotMetricLibrary,
//  3. every inline custom metric.
//
// Later entries override earlier ones by metric name. At least one of the
// three has to be set: a monitor without metrics collects nothing.
// +kubebuilder:validation:XValidation:rule="(has(self.preset) && size(self.preset) > 0) || (has(self.fromLibraries) && size(self.fromLibraries) > 0) || (has(self.custom) && size(self.custom) > 0)",message="at least one of preset, fromLibraries or custom must be set"
type MetricsSpec struct {
	// preset is the name of a pgwatch built-in preset (e.g. "basic",
	// "standard", "exhaustive", "recommendations", "rds", "aurora").
	// Leave empty to rely entirely on libraries and custom metrics.
	// A name pgwatch does not know, or one of its presets for sources
	// other than PostgreSQL ("patroni", "pgbouncer", "pgpool"), is
	// reported in the monitor's status and no collector configuration is
	// generated for it.
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^([a-z][a-z0-9_]*)?$`
	// +optional
	Preset string `json:"preset,omitempty"`

	// fromLibraries references PgpilotMetricLibrary CRs in the same
	// namespace whose metrics should be included. A library can be listed
	// only once.
	// +kubebuilder:validation:MaxItems=32
	// +kubebuilder:validation:XValidation:rule="self.all(x, self.exists_one(y, y.name == x.name))",message="a library can be listed only once"
	// +listType=atomic
	// +optional
	FromLibraries []LibraryRef `json:"fromLibraries,omitempty"`

	// custom is an inline list of metric definitions. Prefer libraries for
	// anything reused across monitors. Metric names must be unique within
	// the list.
	// +kubebuilder:validation:MaxItems=256
	// +kubebuilder:validation:XValidation:rule="self.all(x, self.exists_one(y, y.name == x.name))",message="metric names must be unique"
	// +listType=atomic
	// +optional
	Custom []MetricDefinition `json:"custom,omitempty"`
}

// LibraryRef points to a PgpilotMetricLibrary in the same namespace.
// Cross-namespace references are intentionally not supported in v1.0.0.
type LibraryRef struct {
	// name of the PgpilotMetricLibrary.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`
}

// SinksSpec configures where pgwatch ships measurements. At least one sink
// has to be enabled: pgwatch refuses to start without one.
// +kubebuilder:validation:XValidation:rule="(has(self.prometheus) && self.prometheus.enabled) || (has(self.grpc) && self.grpc.enabled)",message="at least one sink must be enabled"
type SinksSpec struct {
	// prometheus configures the pull-based Prometheus sink (pgwatch
	// exposes /metrics on the pod). It is enabled when the field is left
	// out; set `enabled: false` to run with the gRPC sink only.
	// +kubebuilder:default={enabled:true}
	// +optional
	Prometheus *PrometheusSink `json:"prometheus,omitempty"`

	// grpc configures the push-based gRPC sink. pgpilot-operator does
	// not ship a receiver — this is a pass-through for users that run
	// their own, or for future pgpilot action-operators.
	// +optional
	GRPC *GRPCSink `json:"grpc,omitempty"`
}

// PrometheusSink exposes pgwatch measurements as a /metrics endpoint on the
// pod. Scrape it with Prometheus, vmagent, or any compatible agent.
type PrometheusSink struct {
	// enabled toggles the sink.
	// +kubebuilder:default=true
	Enabled bool `json:"enabled"`

	// port the pgwatch process listens on for /metrics.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	// +kubebuilder:default=9187
	// +optional
	Port int32 `json:"port,omitempty"`
}

// GRPCSink streams every measurement to a remote Receiver implementing the
// pgwatch gRPC protocol.
// +kubebuilder:validation:XValidation:rule="!self.enabled || (has(self.endpoint) && size(self.endpoint) > 0)",message="endpoint is required when the gRPC sink is enabled"
type GRPCSink struct {
	// enabled toggles the sink.
	// +kubebuilder:default=false
	Enabled bool `json:"enabled"`

	// endpoint is the host:port of the gRPC Receiver. Required when the
	// sink is enabled.
	// +kubebuilder:validation:MaxLength=512
	// +kubebuilder:validation:Pattern=`^\S*$`
	// +optional
	Endpoint string `json:"endpoint,omitempty"`

	// tls makes the collector connect to the Receiver with TLS. Without
	// it, or without a caSecretRef in it, the connection is plaintext.
	// +optional
	TLS *GRPCTLS `json:"tls,omitempty"`
}

// GRPCTLS holds TLS material for the gRPC sink.
type GRPCTLS struct {
	// caSecretRef is the name of a Secret in the same namespace that
	// contains, under the key "ca.crt", the certificate authority the
	// Receiver's certificate has to be signed by. Naming it is what turns
	// TLS on: the collector then refuses a Receiver whose certificate that
	// authority did not sign, or that is not for the host in endpoint. The
	// pod mounts the Secret read-only and is replaced when it changes.
	//
	// The field has no validation of its own: it was stored, and did
	// nothing, before it had a meaning, and a rule added now would refuse
	// writes to such monitors. The operator reports a value that is not
	// the name of a Secret.
	// +optional
	CASecretRef string `json:"caSecretRef,omitempty"`
}

// ImageSpec overrides the pgwatch container image. Most users can leave this
// unset entirely: the operator then runs the pgwatch release it was built
// and tested for, and moves to a newer one when the operator is upgraded.
type ImageSpec struct {
	// repository of the pgwatch image. Leave empty for the operator's
	// default, cybertecpostgresql/pgwatch.
	// +optional
	Repository string `json:"repository,omitempty"`

	// tag of the pgwatch image. Leave empty to run the pgwatch release this
	// operator version is built for; that is the recommended setting, since
	// the names of the presets are checked against that release, and the
	// metric definitions the operator hands to a collector with metrics of
	// its own come from it. A tag set here is kept across operator upgrades.
	// +optional
	Tag string `json:"tag,omitempty"`

	// pullPolicy of the pgwatch container. The default also holds for the
	// tag "latest", which Kubernetes would otherwise pull at every start.
	// +kubebuilder:validation:Enum=Always;IfNotPresent;Never
	// +kubebuilder:default=IfNotPresent
	// +optional
	PullPolicy corev1.PullPolicy `json:"pullPolicy,omitempty"`

	// pullSecrets names Secrets in the namespace of the monitor that hold
	// credentials for the registry of the image (type
	// kubernetes.io/dockerconfigjson). The kubelet reads them; the operator
	// does not, and does not check that they exist.
	// +kubebuilder:validation:MaxItems=8
	// +listType=map
	// +listMapKey=name
	// +optional
	PullSecrets []SecretName `json:"pullSecrets,omitempty"`
}

// SecretName names a Secret in the namespace of the monitor.
type SecretName struct {
	// name of the Secret.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?([.][a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	Name string `json:"name"`
}

// SchedulingSpec says where the collector pod may run. The fields are those
// of a pod, passed on as they are: what the API server would refuse in a pod
// is reported when the collector is rolled out, as ApplyRejected or
// PodCreateFailed.
type SchedulingSpec struct {
	// nodeSelector limits the pod to nodes that carry all of these labels.
	// +kubebuilder:validation:MaxProperties=32
	// +optional
	NodeSelector map[string]LabelValue `json:"nodeSelector,omitempty"`

	// tolerations let the pod run on nodes with matching taints.
	// +kubebuilder:validation:MaxItems=32
	// +listType=atomic
	// +optional
	Tolerations []corev1.Toleration `json:"tolerations,omitempty"`

	// affinity are the node and pod affinity rules of the pod.
	// +optional
	Affinity *corev1.Affinity `json:"affinity,omitempty"`

	// topologySpreadConstraints spread pods over zones or nodes. A
	// collector is one pod, so a constraint is of use with a labelSelector
	// that takes in the collectors of the other monitors of the namespace
	// as well, for example app.kubernetes.io/managed-by: pgpilot-operator;
	// pods of other namespaces are not counted. As in a pod, there can be
	// one constraint for each pair of topologyKey and whenUnsatisfiable.
	// +kubebuilder:validation:MaxItems=8
	// +listType=map
	// +listMapKey=topologyKey
	// +listMapKey=whenUnsatisfiable
	// +optional
	TopologySpreadConstraints []corev1.TopologySpreadConstraint `json:"topologySpreadConstraints,omitempty"`

	// priorityClassName is the PriorityClass of the pod.
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^([a-z0-9]([-a-z0-9]*[a-z0-9])?([.][a-z0-9]([-a-z0-9]*[a-z0-9])?)*)?$`
	// +optional
	PriorityClassName string `json:"priorityClassName,omitempty"`
}

// EnvVar is an environment variable of the pgwatch container.
// +kubebuilder:validation:XValidation:rule="!has(self.valueFrom) || !has(self.value) || size(self.value) == 0",message="set value or valueFrom, not both"
type EnvVar struct {
	// name of the variable.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	// +kubebuilder:validation:Pattern=`^[A-Za-z_][A-Za-z0-9_]*$`
	Name string `json:"name"`

	// value of the variable. References of the form $(NAME) to variables
	// that come before it in the list are expanded, as in any pod.
	// +kubebuilder:validation:MaxLength=4096
	// +optional
	Value string `json:"value,omitempty"`

	// valueFrom takes the value from a Secret, a ConfigMap or a field of
	// the pod. The pod reads it once, when it starts: a Secret or ConfigMap
	// that changes later does not replace the pod.
	// +optional
	ValueFrom *corev1.EnvVarSource `json:"valueFrom,omitempty"`
}

// LabelValue is the value of a Kubernetes label: empty, or at most 63
// alphanumeric characters, '-', '_' or '.', starting and ending with an
// alphanumeric character.
// +kubebuilder:validation:MaxLength=63
// +kubebuilder:validation:Pattern=`^([A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?)?$`
type LabelValue string

// LabelMap returns the labels as the plain string map Kubernetes objects use.
// It returns nil when no labels are set.
func (o ObjectMetadataOverrides) LabelMap() map[string]string {
	if o.Labels == nil {
		return nil
	}
	out := make(map[string]string, len(o.Labels))
	for k, v := range o.Labels {
		out[k] = string(v)
	}
	return out
}

// ObjectMetadataOverrides holds labels and annotations the operator merges
// onto a generated resource.
//
// The labels and annotations the operator sets itself always win over a
// user-supplied entry with the same key. Keys under `pgpilot.io/` are
// reserved for the operator and are rejected.
type ObjectMetadataOverrides struct {
	// labels to add on top of system-managed labels. Keys and values must
	// be valid Kubernetes label keys and values.
	// +kubebuilder:validation:MaxProperties=32
	// +kubebuilder:validation:XValidation:rule="self.all(k, k.matches('^([a-z0-9]([-a-z0-9]*[a-z0-9])?([.][a-z0-9]([-a-z0-9]*[a-z0-9])?)*/)?[A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?$') && k.indexOf('/') <= 253)",message="label keys must be valid Kubernetes label keys: an optional lower-case DNS subdomain prefix and '/', then at most 63 alphanumeric characters, '-', '_' or '.', starting and ending with an alphanumeric character"
	// +kubebuilder:validation:XValidation:rule="!self.exists(k, k.startsWith('pgpilot.io/'))",message="label keys under pgpilot.io/ are reserved for the operator"
	// +optional
	Labels map[string]LabelValue `json:"labels,omitempty"`

	// annotations to add on top of system-managed annotations. Keys must be
	// valid Kubernetes annotation keys.
	// +kubebuilder:validation:MaxProperties=64
	// +kubebuilder:validation:XValidation:rule="self.all(k, k.matches('^([A-Za-z0-9]([-A-Za-z0-9]*[A-Za-z0-9])?([.][A-Za-z0-9]([-A-Za-z0-9]*[A-Za-z0-9])?)*/)?[A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?$') && k.indexOf('/') <= 253)",message="annotation keys must be valid Kubernetes annotation keys: an optional DNS subdomain prefix and '/', then at most 63 alphanumeric characters, '-', '_' or '.', starting and ending with an alphanumeric character"
	// +kubebuilder:validation:XValidation:rule="!self.exists(k, k.startsWith('pgpilot.io/'))",message="annotation keys under pgpilot.io/ are reserved for the operator"
	// +optional
	Annotations map[string]string `json:"annotations,omitempty"`
}

// ServiceMonitorSpec sets how the ServiceMonitor of a monitor is generated.
// It is of use only where the cluster has the ServiceMonitor API of the
// prometheus-operator and the monitor has its Prometheus sink on.
// +kubebuilder:validation:XValidation:rule="!has(self.scrapeTimeout) || duration(self.scrapeTimeout) <= (has(self.interval) ? duration(self.interval) : duration('30s'))",message="scrapeTimeout must not be longer than interval, which is 30s unless it is set"
type ServiceMonitorSpec struct {
	// enabled says whether a ServiceMonitor is generated at all. Turn it
	// off where the collector is scraped another way, by pod or Service
	// annotations for example: a Prometheus that also selects the
	// ServiceMonitor would scrape every series twice.
	// +kubebuilder:default=true
	// +optional
	Enabled *bool `json:"enabled,omitempty"`

	// interval is how often Prometheus scrapes the collector, as a Go
	// duration ("15s", "1m"). 30s unless set, and at most 5m: Prometheus
	// returns a series for five minutes after its last sample, so a longer
	// interval would leave gaps in every one. Shorter than the intervals
	// the metrics are collected at it brings nothing new: pgwatch serves
	// what it last collected.
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1s') && duration(self) <= duration('5m')",message="interval must be a duration from 1s to 5m, e.g. 15s or 1m"
	// +optional
	Interval *metav1.Duration `json:"interval,omitempty"`

	// scrapeTimeout is how long Prometheus waits for an answer, at most
	// the interval. 10s unless set, or the interval where that is shorter.
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1s') && duration(self) <= duration('5m')",message="scrapeTimeout must be a duration from 1s to 5m, e.g. 10s"
	// +optional
	ScrapeTimeout *metav1.Duration `json:"scrapeTimeout,omitempty"`

	// labels are added to the ServiceMonitor, on top of the labels of
	// serviceMetadata, which it also carries. A Prometheus selects the
	// ServiceMonitors it reads by label; that of the kube-prometheus-stack
	// chart wants "release: <name of the Helm release>".
	// +kubebuilder:validation:MaxProperties=32
	// +kubebuilder:validation:XValidation:rule="self.all(k, k.matches('^([a-z0-9]([-a-z0-9]*[a-z0-9])?([.][a-z0-9]([-a-z0-9]*[a-z0-9])?)*/)?[A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?$') && k.indexOf('/') <= 253)",message="label keys must be valid Kubernetes label keys: an optional lower-case DNS subdomain prefix and '/', then at most 63 alphanumeric characters, '-', '_' or '.', starting and ending with an alphanumeric character"
	// +kubebuilder:validation:XValidation:rule="!self.exists(k, k.startsWith('pgpilot.io/'))",message="label keys under pgpilot.io/ are reserved for the operator"
	// +optional
	Labels map[string]LabelValue `json:"labels,omitempty"`
}

// AdditionalDatabase is one more database of the server of spec.database
// that the collector of the monitor reads.
type AdditionalDatabase struct {
	// name tells the databases of the monitor apart. The measurements of
	// this one carry the label `dbname` with the value
	// `<name of the monitor>_<name>`, which no monitor and no other
	// database of a monitor in the namespace can have: the name of a
	// monitor has no underscore. Changing the name starts new series and
	// ends the ones there were.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([a-z0-9_-]*[a-z0-9])?$`
	Name string `json:"name"`

	// database is the name of the database, on the server of
	// spec.database: at most 63 bytes, the longest name PostgreSQL has.
	// The role of the monitor has to be allowed to connect to it.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:XValidation:rule="size(bytes(self)) <= 63",message="database must be at most 63 bytes, the longest name PostgreSQL has"
	Database string `json:"database"`

	// metrics selects what is collected from this database.
	Metrics AdditionalDatabaseMetrics `json:"metrics"`

	// customTags are added to the measurements of this database, on top of
	// spec.database.customTags; where both have a key, the value given
	// here is used. The same keys are refused as there, and `namespace` is
	// the operator's here too.
	// +kubebuilder:validation:MaxProperties=32
	// +kubebuilder:validation:XValidation:rule="self.all(k, size(k) > 0 && !k.startsWith('__') && k != 'dbname')",message="customTags keys must not be empty, must not start with __ and must not be dbname"
	// +optional
	CustomTags map[string]string `json:"customTags,omitempty"`
}

// AdditionalDatabaseMetrics selects what is collected from an additional
// database.
// +kubebuilder:validation:XValidation:rule="(has(self.builtin) && size(self.builtin) > 0) || (has(self.fromLibraries) && size(self.fromLibraries) > 0)",message="at least one of builtin or fromLibraries must be set"
type AdditionalDatabaseMetrics struct {
	// builtin lists metrics of pgwatch by name, each with the interval it
	// is collected at. There is no preset here: every preset of pgwatch
	// holds metrics of the whole server, which spec.database collects
	// already and which would be exported once more for each database.
	//
	// The names are those of the pgwatch release the operator is built
	// for; one it does not have is reported as InvalidMetric. pgwatch
	// collects a metric only from a PostgreSQL version it has a statement
	// for, and says nothing where it has none.
	//
	// The operator adds `instance_up`, every minute, unless it is listed:
	// the series that says a database can be reached.
	// +kubebuilder:validation:MaxItems=64
	// +listType=map
	// +listMapKey=name
	// +optional
	Builtin []BuiltinMetric `json:"builtin,omitempty"`

	// fromLibraries names PgpilotMetricLibrary objects of the namespace of
	// the monitor. Every metric of a library that is listed is collected
	// from this database, at the interval its definition gives.
	//
	// A metric of a library that carries the name of one under builtin
	// takes its place, at the interval given there unless the definition
	// names one of its own. Of two listed libraries that define a name, the
	// later one is used.
	//
	// The collector has one definition for a name, for all its databases.
	// A name that would mean one statement for this database and another
	// for spec.database or for another additional database is reported as
	// InvalidMetric.
	// +kubebuilder:validation:MaxItems=32
	// +listType=map
	// +listMapKey=name
	// +optional
	FromLibraries []LibraryRef `json:"fromLibraries,omitempty"`
}

// BuiltinMetric names a metric of pgwatch's registry.
type BuiltinMetric struct {
	// name of the metric in pgwatch's registry, such as `table_stats`.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z_][a-z0-9_]*$`
	Name string `json:"name"`

	// interval is how often the metric is collected, such as 5m. It is
	// required: there is no preset to take one from.
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1s')",message="interval must be a duration of at least 1s, e.g. 30s, 5m or 1h"
	Interval metav1.Duration `json:"interval"`
}

// ConnectionsSpec bounds the sessions of a collector.
type ConnectionsSpec struct {
	// maxPerDatabase is the most sessions the collector holds in one
	// database at a time: 4 where it is not set, which is pgwatch's own
	// number. It is one number for every database of the monitor: pgwatch
	// has no limit for one of them.
	//
	// A collector of N databases can hold up to N times this many sessions
	// of its role on the server, and two collectors exist while the pod is
	// being replaced unless spec.rollout.strategy is Recreate. Usually a
	// database has one session while it is collected and none in between.
	//
	// The least is 2. With one session pgwatch cannot look whether a
	// database is there while a statement runs in it, and reports a
	// database as down that is only busy.
	//
	// It is passed to pgwatch on the command line, where it wins over
	// PW_MAX_PARALLEL_CONNECTIONS_PER_DB in spec.env. Changing it replaces
	// the collector pod.
	// +kubebuilder:validation:Minimum=2
	// +kubebuilder:validation:Maximum=16
	// +optional
	MaxPerDatabase *int32 `json:"maxPerDatabase,omitempty"`
}

// PgpilotMonitorSpec defines the desired state of a PgpilotMonitor.
// One PgpilotMonitor produces exactly one pgwatch Deployment (1 replica)
// plus its ConfigMap and Service.
// +kubebuilder:validation:XValidation:rule="!has(self.additionalDatabases) || self.additionalDatabases.all(a, a.database != self.database.database)",message="additionalDatabases must not name the database of spec.database, which is collected already"
type PgpilotMonitorSpec struct {
	// database is the PostgreSQL target pgwatch will monitor.
	Database DatabaseRef `json:"database"`

	// metrics selects what pgwatch collects.
	Metrics MetricsSpec `json:"metrics"`

	// additionalDatabases are more databases of the same server, read by
	// the same collector pod over connections of their own: one monitor,
	// one pod, several databases. Host, port, sslmode, certificates and
	// credentials are those of spec.database and cannot differ; a database
	// on another server, or read as another role, is another monitor.
	//
	// spec.database stays the database that spec.metrics belongs to, and
	// the place for what describes the whole server (WAL, replication,
	// checkpoints, ...). An additional database lists the metrics that
	// differ between databases, such as table and index statistics.
	//
	// Every database is a connection pool of its own in the collector, of
	// up to as many sessions as pgwatch opens for one database at a time
	// (four unless PW_MAX_PARALLEL_CONNECTIONS_PER_DB says otherwise in
	// spec.env). While the pod is being replaced there are two collectors
	// unless spec.rollout.strategy is Recreate.
	//
	// Adding, changing or removing a database replaces the collector pod.
	// +kubebuilder:validation:MaxItems=8
	// +kubebuilder:validation:XValidation:rule="self.all(a, self.exists_one(b, b.database == a.database))",message="a database can be listed only once"
	// +listType=map
	// +listMapKey=name
	// +optional
	AdditionalDatabases []AdditionalDatabase `json:"additionalDatabases,omitempty"`

	// sinks configures where measurements go. At least one sink must be
	// enabled.
	Sinks SinksSpec `json:"sinks"`

	// resources are the requests and limits of the pgwatch container. The
	// operator sets none of its own when this is left empty.
	// +optional
	Resources corev1.ResourceRequirements `json:"resources,omitempty"`

	// image overrides the pgwatch image coordinates.
	// +optional
	Image ImageSpec `json:"image,omitempty"`

	// podMetadata extends labels and annotations on the generated Pod
	// template. Used for vmagent / Prometheus annotation-based discovery
	// (e.g. prometheus.io/scrape), team ownership, etc.
	// +optional
	PodMetadata ObjectMetadataOverrides `json:"podMetadata,omitempty"`

	// serviceMetadata extends labels and annotations on the generated
	// Service. Used for label-selector-based scrape configs and for
	// ServiceMonitor selection.
	// +optional
	ServiceMetadata ObjectMetadataOverrides `json:"serviceMetadata,omitempty"`

	// serviceMonitor sets how the ServiceMonitor of the monitor is
	// generated: whether at all, how often it is scraped, and the labels a
	// Prometheus selects it by.
	// +optional
	ServiceMonitor *ServiceMonitorSpec `json:"serviceMonitor,omitempty"`

	// scheduling says where the collector pod may run: node selector,
	// tolerations, affinity, topology spread constraints, priority class.
	// +optional
	Scheduling *SchedulingSpec `json:"scheduling,omitempty"`

	// serviceAccountName is the ServiceAccount the collector pod runs as,
	// in the namespace of the monitor; the "default" one when empty. The
	// collector never talks to the Kubernetes API, and the kubelet mounts
	// no token of the account into its pod. The account matters to what
	// is bound to it: image pull secrets, a security context constraint on
	// OpenShift, and an identity of a cloud provider, which reaches the pod
	// without that token. Whoever may write a monitor can run a container
	// as any ServiceAccount of its namespace.
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^([a-z0-9]([-a-z0-9]*[a-z0-9])?([.][a-z0-9]([-a-z0-9]*[a-z0-9])?)*)?$`
	// +optional
	ServiceAccountName string `json:"serviceAccountName,omitempty"`

	// env adds environment variables to the pgwatch container: settings of
	// the PostgreSQL driver (PGOPTIONS, PGCONNECT_TIMEOUT, ...), of pgwatch
	// (PW_MIN_DB_SIZE_MB, ...), a proxy. What the operator passes on the
	// command line or sets itself cannot be given here: the credentials
	// (PGUSER, PGPASSWORD) and where pgwatch finds its configuration and
	// sends its measurements (PW_SOURCES, PW_METRICS, PW_SINK,
	// PW_WEBDISABLE). Whatever is in the connection string (host, port,
	// database, sslmode) wins over a variable of the same meaning, and
	// pgwatch names its sessions itself, whatever PGAPPNAME says.
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:XValidation:rule="self.all(e, !(e.name in ['PGUSER', 'PGPASSWORD', 'PW_SOURCES', 'PW_METRICS', 'PW_SINK', 'PW_WEBDISABLE']))",message="PGUSER, PGPASSWORD, PW_SOURCES, PW_METRICS, PW_SINK and PW_WEBDISABLE are set by the operator and cannot be given in env"
	// +listType=map
	// +listMapKey=name
	// +optional
	Env []EnvVar `json:"env,omitempty"`

	// rollout says how the collector pod is replaced when the monitor, a
	// metric library it lists or a Secret it reads changes.
	// +optional
	Rollout *RolloutSpec `json:"rollout,omitempty"`

	// connections bounds the sessions the collector opens.
	// +optional
	Connections *ConnectionsSpec `json:"connections,omitempty"`
}

// RolloutStrategy names a way to replace the collector pod.
// +kubebuilder:validation:Enum=RollingUpdate;Recreate
type RolloutStrategy string

const (
	// RolloutStrategyRollingUpdate starts the new pod and stops the old one
	// once the new one is available.
	RolloutStrategyRollingUpdate RolloutStrategy = "RollingUpdate"
	// RolloutStrategyRecreate stops the old pod and then starts the new one.
	RolloutStrategyRecreate RolloutStrategy = "Recreate"
)

// RolloutSpec says how the collector pod is replaced.
type RolloutSpec struct {
	// strategy is the order in which the old pod is stopped and the new one
	// started.
	//
	// "RollingUpdate" starts the new pod first and stops the old one once
	// the new one is available. For that moment two collectors are
	// connected to the database, and a gRPC receiver gets every measurement
	// twice. A change whose pod cannot start (an image that cannot be
	// pulled, a quota that is used up, no node that takes it) leaves the
	// collector that runs in place.
	//
	// "Recreate" stops the old pod first. The two are never connected at
	// the same time because of a replacement, at the price of a gap in the
	// measurements at every one, and of no collector at all while a change
	// cannot start. It is the choice where the monitoring role has a
	// CONNECTION LIMIT that two collectors do not fit into. It is no limit
	// on connections: a pod on a node that cannot be reached, or one that
	// is slow to stop, can still hold its sessions.
	//
	// Left empty, the operator does not set the strategy of the Deployment,
	// which is RollingUpdate unless something else changed it, and leaves
	// alone what it finds there.
	//
	// Changing it replaces no pod.
	// +optional
	Strategy RolloutStrategy `json:"strategy,omitempty"`
}

// PgpilotMonitorStatus is the observed state of a PgpilotMonitor.
type PgpilotMonitorStatus struct {
	// ready is true when the pgwatch Pod of the current spec is running
	// and available, i.e. the rollout of the generated Deployment has
	// completed. While a changed spec is rolled out, or cannot be, it is
	// false even though the Pod of the previous spec keeps collecting. It
	// always says what the Ready condition says, and is always written, so
	// `false` shows up in `kubectl get` instead of an empty column.
	// +optional
	Ready bool `json:"ready"`

	// podName is the name of a pgwatch Pod that runs now: a ready one if
	// there is one, otherwise the newest. Empty when none runs.
	// +optional
	PodName string `json:"podName,omitempty"`

	// observedGeneration is the .metadata.generation the status describes.
	// It is written on every reconcile, also on one that could not apply
	// the spec; the Ready condition tells which.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// configHash is the SHA-256 digest of the rendered sources.yaml +
	// metrics.yaml payload. A change here means the underlying pgwatch
	// Deployment has been (or will be) rolled.
	// +optional
	ConfigHash string `json:"configHash,omitempty"`

	// databases is the number of databases the collector of the rendered
	// configuration reads: that of spec.database, and the additional ones.
	// It says what is collected, not whether a database can be reached:
	// that is in the series of each database.
	// +optional
	Databases int32 `json:"databases,omitempty"`

	// lastReconciled is when the operator last changed this status. It is
	// not a heartbeat: a reconcile that finds everything as it was writes
	// nothing.
	// +optional
	LastReconciled *metav1.Time `json:"lastReconciled,omitempty"`

	// conditions reflects the current state of the PgpilotMonitor.
	//   - "Ready" — the pgwatch Pod of the current spec is running and
	//     available. When False, the reason says what is in the way
	//     (RolloutInProgress, ImagePullBackOff, CrashLoopBackOff,
	//     PodCreateFailed, SecretNotFound, InvalidPreset, ...). It says
	//     nothing about the database: see CredentialsAvailable.
	//   - "ConfigGenerated" — the ConfigMap matches the spec. Unknown when
	//     the reconcile did not get as far as rendering it.
	//   - "CredentialsAvailable" — inline credentials are set, or the
	//     referenced Secret exists and has a value under both keys. Whether
	//     the database accepts them is not checked: pgwatch keeps retrying,
	//     and the pgwatch_instance_up metric tells.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:shortName=pm
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Ready",type="boolean",JSONPath=".status.ready"
// +kubebuilder:printcolumn:name="Pod",type="string",JSONPath=".status.podName",priority=1
// +kubebuilder:printcolumn:name="Host",type="string",JSONPath=".spec.database.host",priority=1
// +kubebuilder:printcolumn:name="DB",type="string",JSONPath=".spec.database.database",priority=1
// +kubebuilder:printcolumn:name="Databases",type="integer",JSONPath=".status.databases",priority=1
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"

// PgpilotMonitor declares that pgpilot-operator should run a pgwatch
// collector against the described PostgreSQL database and expose its
// metrics via the configured sinks. It is namespace-scoped and users may
// create any number of them in any namespace.
//
// The name is used to derive the names of the generated Service and
// Deployment ("pgpilot-<name>") and ConfigMap ("pgpilot-<name>-config-<hash>")
// and as a label value. Keep it to at most
// 55 characters without dots; with a longer or dotted name the Service cannot
// be created.
//
// This is deliberately not a validation rule on the object: a rule on
// metadata.name is evaluated on every update, the name can never be changed,
// and so a monitor that already exists with such a name could no longer be
// updated at all - not even to remove its finalizer when it is deleted.
type PgpilotMonitor struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of PgpilotMonitor
	// +required
	Spec PgpilotMonitorSpec `json:"spec"`

	// status defines the observed state of PgpilotMonitor
	// +optional
	Status PgpilotMonitorStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// PgpilotMonitorList contains a list of PgpilotMonitor.
type PgpilotMonitorList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []PgpilotMonitor `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &PgpilotMonitor{}, &PgpilotMonitorList{})
		return nil
	})
}
