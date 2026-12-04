{{/*
Expand the name of the chart.
*/}}
{{- define "pgpilot-operator.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
*/}}
{{- define "pgpilot-operator.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{/*
Common labels
*/}}
{{- define "pgpilot-operator.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{ include "pgpilot-operator.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Selector labels
*/}}
{{- define "pgpilot-operator.selectorLabels" -}}
app.kubernetes.io/name: {{ include "pgpilot-operator.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
Service account name
*/}}
{{- define "pgpilot-operator.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "pgpilot-operator.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- required "serviceAccount.name is required when serviceAccount.create=false: without a name the operator would run as the default ServiceAccount of the namespace, and its ClusterRole would be bound to an account that every other pod there uses" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{/*
A value that has to be a whole number: prints it, or fails. Takes a dict with
"value", "name", "min" and "max"; for numbers below a million, which a float
of a values file still prints in full.
*/}}
{{- define "pgpilot-operator.wholeNumber" -}}
{{- $text := toString .value -}}
{{- /* No leading zero: sprig would read "010" as the octal 8. */ -}}
{{- if not (regexMatch "^(0|[1-9][0-9]{0,5})$" $text) -}}
{{- fail (printf "%s must be a whole number from %d to %d, got %q" .name (int .min) (int .max) (toString .value)) -}}
{{- end -}}
{{- if or (lt (int $text) (int .min)) (gt (int $text) (int .max)) -}}
{{- fail (printf "%s must be a whole number from %d to %d, got %s" .name (int .min) (int .max) $text) -}}
{{- end -}}
{{- $text -}}
{{- end }}

{{/*
The port of the health probes: the flag of the operator and the probes of the
pod both take it from here.
*/}}
{{- define "pgpilot-operator.healthPort" -}}
{{- $healthProbe := .Values.healthProbe | default dict -}}
{{- $port := include "pgpilot-operator.wholeNumber" (dict "value" (dig "port" 8081 $healthProbe) "name" "healthProbe.port" "min" 1 "max" 65535) -}}
{{- /* healthProbe.bindAddress is what the chart had before. ":8081" was its
       default and comes with the stored values of every earlier release
       (helm upgrade --reuse-values): it says nothing. Another address was
       set by someone, and is refused rather than dropped. An empty value
       and null are no address: null is what is left of
       "--set healthProbe.bindAddress=null" where the chart has no default
       to fall back to. */ -}}
{{- $legacy := toString (dig "bindAddress" "" $healthProbe | default "") -}}
{{- if and $legacy (ne $legacy ":8081") (ne $legacy (printf ":%s" $port)) -}}
{{- fail (printf "healthProbe.bindAddress (%q) is no longer a value of this chart: set healthProbe.port to its port, which the probes of the pod follow as well. An address that is more than a port has to be emptied too (--set healthProbe.bindAddress=\"\"; with --reuse-values null does not remove a stored value)" $legacy) -}}
{{- end -}}
{{- $port -}}
{{- end }}

{{/*
A value that turns something on: prints "true" for true and nothing for
false, and fails for anything else. In a template any text is true, the text
"false" (--set-string, or a quoted value in a file) included.
Takes a dict with "value" and "name".
*/}}
{{- define "pgpilot-operator.switch" -}}
{{- $text := toString .value -}}
{{- if eq $text "true" -}}
true
{{- else if ne $text "false" -}}
{{- fail (printf "%s must be true or false, got %q" .name $text) -}}
{{- end -}}
{{- end }}

{{/*
"true" where monitors may carry inline credentials, which the operator hands
on through a Secret it writes; empty where credentials.inline is false. One
answer for the flag of the operator and for its role: an operator that
writes Secrets under a role that does not let it fails at every such monitor.
*/}}
{{- define "pgpilot-operator.inlineCredentials" -}}
{{- include "pgpilot-operator.switch" (dict "value" (dig "inline" true (.Values.credentials | default dict)) "name" "credentials.inline") -}}
{{- end }}

{{/*
"true" where the metrics endpoint is on and asks who is scraping it; empty
otherwise.
*/}}
{{- define "pgpilot-operator.metricsSecure" -}}
{{- if and .Values.metrics.enabled .Values.metrics.secure -}}true{{- end -}}
{{- end }}

{{/*
Name of the Service of the metrics endpoint
*/}}
{{- define "pgpilot-operator.metricsServiceName" -}}
{{- printf "%s-metrics" (include "pgpilot-operator.fullname" . | trunc 55 | trimSuffix "-") }}
{{- end }}

{{/*
Container image
*/}}
{{- define "pgpilot-operator.image" -}}
{{ .Values.image.repository }}:{{ .Values.image.tag | default .Chart.AppVersion }}
{{- end }}
