{{- /*
SPDX-FileCopyrightText: Copyright (c) 2024 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: Apache-2.0

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/ -}}
{{/*
Expand the name of the chart.
*/}}
{{- define "topograph.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
We truncate at 63 chars because some Kubernetes name fields are limited to this (by the DNS naming spec).
If release name contains chart name it will be used as a full name.
*/}}
{{- define "topograph.fullname" -}}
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
Create chart name and version as used by the chart label.
*/}}
{{- define "topograph.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Container image reference. The tag defaults to the chart appVersion when unset.
*/}}
{{- define "topograph.image" -}}
{{- printf "%s:%s" .Values.image.repository (.Values.image.tag | default .Chart.AppVersion) -}}
{{- end }}

{{/*
Common labels
*/}}
{{- define "topograph.labels" -}}
helm.sh/chart: {{ include "topograph.chart" . }}
{{ include "topograph.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Selector labels
*/}}
{{- define "topograph.selectorLabels" -}}
app.kubernetes.io/name: {{ include "topograph.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
Create the name of the service account to use
*/}}
{{- define "topograph.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "topograph.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- required "serviceAccount.name must be set when serviceAccount.create=false" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{/*
Whether the API server calls the Kubernetes API: "true" when the selected
engine or provider builds an in-cluster client, otherwise "false". Compare
the result with eq ... "true": both strings are non-empty, so a bare `if` on
it is always true. rbac.yaml
grants the main ClusterRole on this, and deployment.yaml mounts the service
account token on it, so the two cannot drift apart. Keep it in step with the
engines and providers that call rest.InClusterConfig().
*/}}
{{- define "topograph.needsKubeAPI" -}}
{{- $engine := .Values.engine.name -}}
{{- $provider := .Values.provider.name -}}
{{- if or (has $engine (list "k8s" "slinky" "nfd")) (has $provider (list "dra" "k8s-node-labels" "infiniband-k8s" "crusoe")) -}}
true
{{- else -}}
false
{{- end -}}
{{- end }}

{{/*
Whether to mount the service account token into the API server pod: only when
serviceAccount.automount allows it and either the configured engine or
provider calls the Kubernetes API or serviceAccount.forceAutomount is set.
forceAutomount covers clients that select such an engine or provider in the
request rather than the server configuration. Renders "true" or "false".
*/}}
{{- define "topograph.automountServiceAccountToken" -}}
{{- $needsKubeAPI := eq (include "topograph.needsKubeAPI" .) "true" -}}
{{- if and .Values.serviceAccount.automount (or $needsKubeAPI .Values.serviceAccount.forceAutomount) -}}
true
{{- else -}}
false
{{- end -}}
{{- end }}

{{/*
Create the name of the RBAC resources.
*/}}
{{- define "topograph.rbacName" -}}
{{- include "topograph.fullname" . }}
{{- end }}

{{/*
Create topograph service URL
*/}}
{{- define "topograph.url" -}}
http://{{ include "topograph.fullname" . }}.{{ .Release.Namespace }}.svc.cluster.local:{{ .Values.service.port }}
{{- end }}
