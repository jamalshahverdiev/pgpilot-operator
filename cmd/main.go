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

package main

import (
	"crypto/tls"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	// Import all Kubernetes client auth plugins (e.g. Azure, GCP, OIDC, etc.)
	// to ensure that exec-entrypoint and run can make use of them.
	_ "k8s.io/client-go/plugin/pkg/client/auth"

	monitoringv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/discovery"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/metrics/filters"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	pgpilotv1 "github.com/jamalshahverdiev/pgpilot-operator/api/v1"
	"github.com/jamalshahverdiev/pgpilot-operator/internal/builder"
	"github.com/jamalshahverdiev/pgpilot-operator/internal/controller"
	// +kubebuilder:scaffold:imports
)

var (
	scheme   = runtime.NewScheme()
	setupLog = ctrl.Log.WithName("setup")
)

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))

	utilruntime.Must(pgpilotv1.AddToScheme(scheme))
	utilruntime.Must(monitoringv1.AddToScheme(scheme))
	// +kubebuilder:scaffold:scheme
}

// commandLine is what the flags say that the controllers go by.
type commandLine struct {
	credentialsRecheck    time.Duration
	migrateStoredImageTag bool
	collectorRunAsUser    string
	inlineCredentials     bool
	// allowedImageRepositories is a list separated by commas.
	allowedImageRepositories string
}

// controllerOptionsFor turns the command line, and what the cluster says
// about itself, into the settings of the controllers. It is the one place
// they are put together, and what it returns is what main hands on: a flag
// that is read here and left out of the result is found by the tests of this
// function.
func controllerOptionsFor(
	flags commandLine, serviceMonitorEnabled bool, dc discovery.DiscoveryInterface,
) (controller.Options, error) {
	collectorUser, err := controller.ResolveCollectorUser(flags.collectorRunAsUser, dc)
	if err != nil {
		return controller.Options{}, fmt.Errorf("decide which user the collectors run as: %w", err)
	}
	imagePolicy, err := builder.ParseImagePolicy(strings.Split(flags.allowedImageRepositories, ","))
	if err != nil {
		return controller.Options{}, fmt.Errorf("--allowed-image-repositories: %w", err)
	}
	options := controller.Options{
		ServiceMonitorEnabled: serviceMonitorEnabled,
		CredentialsRecheck:    flags.credentialsRecheck,
		KeepStoredImageTag:    !flags.migrateStoredImageTag,
		CollectorRunAsUser:    collectorUser,
		ImagePolicy:           imagePolicy,

		InlineCredentialsDisabled: !flags.inlineCredentials,
	}
	return options, options.Validate()
}

// logOptions is how the operator logs when no --zap flag says otherwise: as
// a workload does, in JSON, at info level, with a stack trace for errors
// only. --zap-devel turns on what a developer wants at a terminal (`make
// run` passes it), and --zap-log-level and --zap-encoder set one alone.
func logOptions() zap.Options {
	return zap.Options{}
}

// nolint:gocyclo
func main() {
	var metricsAddr string
	var metricsCertPath, metricsCertName, metricsCertKey string
	var webhookCertPath, webhookCertName, webhookCertKey string
	var enableLeaderElection bool
	var probeAddr string
	var secureMetrics bool
	var enableHTTP2 bool
	var tlsOpts []func(*tls.Config)
	var credentialsRecheck time.Duration
	var migrateStoredImageTag bool
	var collectorRunAsUser string
	var allowedImageRepositories string
	var inlineCredentials bool
	flag.StringVar(&metricsAddr, "metrics-bind-address", "0", "The address the metrics endpoint binds to. "+
		"Use :8443 for HTTPS or :8080 for HTTP, or leave as 0 to disable the metrics service.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.BoolVar(&enableLeaderElection, "leader-elect", false,
		"Enable leader election for controller manager. "+
			"Enabling this will ensure there is only one active controller manager.")
	flag.BoolVar(&secureMetrics, "metrics-secure", true,
		"If set, the metrics endpoint is served securely via HTTPS. Use --metrics-secure=false to use HTTP instead.")
	flag.StringVar(&webhookCertPath, "webhook-cert-path", "", "The directory that contains the webhook certificate.")
	flag.StringVar(&webhookCertName, "webhook-cert-name", "tls.crt", "The name of the webhook certificate file.")
	flag.StringVar(&webhookCertKey, "webhook-cert-key", "tls.key", "The name of the webhook key file.")
	flag.StringVar(&metricsCertPath, "metrics-cert-path", "",
		"The directory that contains the metrics server certificate.")
	flag.StringVar(&metricsCertName, "metrics-cert-name", "tls.crt", "The name of the metrics server certificate file.")
	flag.StringVar(&metricsCertKey, "metrics-cert-key", "tls.key", "The name of the metrics server key file.")
	flag.DurationVar(&credentialsRecheck, "credentials-recheck-interval", 5*time.Minute,
		"How often a credentials Secret referenced by a PgpilotMonitor is read again. "+
			"A changed Secret rolls the collector pod, so this bounds how long a rotated password goes unnoticed. "+
			"At least 10s; 0 means the default of 5m.")
	flag.StringVar(&collectorRunAsUser, "collector-run-as-user", controller.CollectorUserAuto,
		"The user the pgwatch container of every collector runs as: a user ID, \"none\" to name no user and "+
			"leave it to the platform (OpenShift assigns one from the range of the namespace), or \"auto\" "+
			"for 65534, except on OpenShift, where no user is named but in the namespaces OpenShift assigns none in.")
	flag.StringVar(&allowedImageRepositories, "allowed-image-repositories", "",
		"The repositories a monitor may take the image of its collector from, separated by commas: a repository "+
			"(registry.example.com/mirror/pgwatch), or a beginning that ends in / for all below it "+
			"(registry.example.com/mirror/). Empty allows every image. Every tag of the operator's default "+
			"repository is always allowed. A collector that names an image that is not allowed is removed "+
			"where its monitor is not reconciled to the end.")
	flag.BoolVar(&inlineCredentials, "inline-credentials", true,
		"Hand the inline username and password of a monitor to its collector through a Secret the operator "+
			"generates, which takes a role that may create, patch and delete Secrets. Set to false for an "+
			"operator that writes no Secret, and whose role needs get on Secrets alone: a monitor with inline "+
			"credentials then reports InlineCredentialsDisabled and is not rolled out, and a Secret generated "+
			"earlier is left to be removed with its monitor.")
	flag.BoolVar(&migrateStoredImageTag, "migrate-stored-image-tag", true,
		"Remove, once at start, the pgwatch image tag that operator releases up to v1.0.2 wrote into the spec "+
			"of the monitors they reconciled, so that those monitors run the pgwatch release of this operator. "+
			"A tag written by anything else is left alone, and so is a monitor annotated "+
			"pgpilot.io/keep-image-tag=true. Set to false to leave every stored tag as it is.")
	flag.BoolVar(&enableHTTP2, "enable-http2", false,
		"If set, HTTP/2 will be enabled for the metrics and webhook servers")
	opts := logOptions()
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))

	// if the enable-http2 flag is false (the default), http/2 should be disabled
	// due to its vulnerabilities. More specifically, disabling http/2 will
	// prevent from being vulnerable to the HTTP/2 Stream Cancellation and
	// Rapid Reset CVEs. For more information see:
	// - https://github.com/advisories/GHSA-qppj-fm5r-hxr3
	// - https://github.com/advisories/GHSA-4374-p667-p6c8
	disableHTTP2 := func(c *tls.Config) {
		setupLog.Info("disabling http/2")
		c.NextProtos = []string{"http/1.1"}
	}

	if !enableHTTP2 {
		tlsOpts = append(tlsOpts, disableHTTP2)
	}

	// Initial webhook TLS options
	webhookTLSOpts := tlsOpts
	webhookServerOptions := webhook.Options{
		TLSOpts: webhookTLSOpts,
	}

	if len(webhookCertPath) > 0 {
		setupLog.Info("Initializing webhook certificate watcher using provided certificates",
			"webhook-cert-path", webhookCertPath, "webhook-cert-name", webhookCertName, "webhook-cert-key", webhookCertKey)

		webhookServerOptions.CertDir = webhookCertPath
		webhookServerOptions.CertName = webhookCertName
		webhookServerOptions.KeyName = webhookCertKey
	}

	webhookServer := webhook.NewServer(webhookServerOptions)

	// Metrics endpoint is enabled in 'config/default/kustomization.yaml'. The Metrics options configure the server.
	// More info:
	// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.23.1/pkg/metrics/server
	// - https://book.kubebuilder.io/reference/metrics.html
	metricsServerOptions := metricsserver.Options{
		BindAddress:   metricsAddr,
		SecureServing: secureMetrics,
		TLSOpts:       tlsOpts,
	}

	if secureMetrics {
		// FilterProvider is used to protect the metrics endpoint with authn/authz.
		// These configurations ensure that only authorized users and service accounts
		// can access the metrics endpoint. The RBAC are configured in 'config/rbac/kustomization.yaml'. More info:
		// https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.23.1/pkg/metrics/filters#WithAuthenticationAndAuthorization
		metricsServerOptions.FilterProvider = filters.WithAuthenticationAndAuthorization
	}

	// If the certificate is not specified, controller-runtime will automatically
	// generate self-signed certificates for the metrics server. While convenient for development and testing,
	// this setup is not recommended for production.
	//
	// For a certificate from cert-manager: with kustomize, uncomment the
	// [CERTMANAGER] and [METRICS-WITH-CERTS] sections of
	// config/default/kustomization.yaml (and [PROMETHEUS-WITH-CERTS] of
	// config/prometheus/kustomization.yaml for the scrape); with Helm, set
	// metrics.certSecretName.
	if len(metricsCertPath) > 0 {
		setupLog.Info("Initializing metrics certificate watcher using provided certificates",
			"metrics-cert-path", metricsCertPath, "metrics-cert-name", metricsCertName, "metrics-cert-key", metricsCertKey)

		metricsServerOptions.CertDir = metricsCertPath
		metricsServerOptions.CertName = metricsCertName
		metricsServerOptions.KeyName = metricsCertKey
	}

	restConfig := ctrl.GetConfigOrDie()

	// Whether ServiceMonitors can be created decides which kinds the manager
	// caches, so it has to be known before the manager exists.
	dc, err := discovery.NewDiscoveryClientForConfig(restConfig)
	if err != nil {
		setupLog.Error(err, "unable to create discovery client")
		os.Exit(1)
	}
	serviceMonitorEnabled, err := builder.HasServiceMonitorCRD(dc)
	switch {
	case err != nil:
		// Not knowing is not the same as "not installed": going on would
		// leave every monitor without its ServiceMonitor until the next
		// restart. The pod is restarted and asks again.
		setupLog.Error(err, "unable to find out whether the ServiceMonitor CRD is installed")
		os.Exit(1)
	case serviceMonitorEnabled:
		setupLog.Info("ServiceMonitor CRD detected, will create ServiceMonitor resources")
	default:
		setupLog.Info("ServiceMonitor CRD not installed, no ServiceMonitor resources will be created; " +
			"restart the operator after installing the prometheus-operator to change that")
	}

	controllerOptions, err := controllerOptionsFor(commandLine{
		credentialsRecheck:    credentialsRecheck,
		migrateStoredImageTag: migrateStoredImageTag,
		collectorRunAsUser:    collectorRunAsUser,
		inlineCredentials:     inlineCredentials,

		allowedImageRepositories: allowedImageRepositories,
	}, serviceMonitorEnabled, dc)
	if err != nil {
		setupLog.Error(err, "invalid command line")
		os.Exit(1)
	}
	setupLog.Info("user of the collector containers",
		"runAsUser", controllerOptions.CollectorRunAsUser.String(), "collector-run-as-user", collectorRunAsUser)
	setupLog.Info("images the collectors may run, besides the default",
		"repositories", controllerOptions.ImagePolicy.String())
	if controllerOptions.InlineCredentialsDisabled {
		setupLog.Info("the operator writes no Secrets: monitors with an inline username and password are " +
			"not rolled out and report InlineCredentialsDisabled")
	}

	mgr, err := ctrl.NewManager(restConfig, controller.ManagerOptions(ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsServerOptions,
		WebhookServer:          webhookServer,
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         enableLeaderElection,
		LeaderElectionID:       "21051230.io",
		// LeaderElectionReleaseOnCancel defines if the leader should step down voluntarily
		// when the Manager ends. This requires the binary to immediately end when the
		// Manager is stopped, otherwise, this setting is unsafe. Setting this significantly
		// speeds up voluntary leader transitions as the new leader don't have to wait
		// LeaseDuration time first.
		//
		// In the default scaffold provided, the program ends immediately after
		// the manager stops, so would be fine to enable this option. However,
		// if you are doing or is intended to do any operation such as perform cleanups
		// after the manager stops then its usage might be unsafe.
		// LeaderElectionReleaseOnCancel: true,
	}, controllerOptions))
	if err != nil {
		setupLog.Error(err, "unable to start manager")
		os.Exit(1)
	}

	if err := controller.SetupWithManager(mgr, controllerOptions); err != nil {
		setupLog.Error(err, "unable to create controllers")
		os.Exit(1)
	}
	// +kubebuilder:scaffold:builder

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("starting manager")
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "problem running manager")
		os.Exit(1)
	}
}
