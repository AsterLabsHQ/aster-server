{{- define "aster.selector" -}}
app.kubernetes.io/name: {{ .name }}
app.kubernetes.io/part-of: aster
{{- end -}}

{{- define "aster.labels" -}}
{{ include "aster.selector" . }}
app.kubernetes.io/component: {{ .component }}
app.kubernetes.io/managed-by: {{ .root.Release.Service }}
app.kubernetes.io/version: {{ .root.Values.image.tag | default .root.Chart.AppVersion | quote }}
helm.sh/chart: {{ .root.Chart.Name }}-{{ .root.Chart.Version }}
{{- end -}}

{{- define "aster.image" -}}
{{- $image := .root.Values.image -}}
{{ $image.registry }}/{{ .repository }}{{ if .digest }}@{{ .digest }}{{ else }}:{{ $image.tag | default .root.Chart.AppVersion }}{{ end }}
{{- end -}}

{{/* Ports of the services, as in internal/conf/services.go. */}}
{{- define "aster.ports" -}}
{"identity": 8101, "project": 8102, "workitem": 8103, "planning": 8104, "insights": 8105}
{{- end -}}

{{/* The grace period of docs/services.md for the discovery mode k8s. */}}
{{- define "aster.grace" -}}
{{ add .Values.drainWaitSeconds (max 15 (add .Values.httpTimeoutSeconds 5)) 15 }}
{{- end -}}

{{- define "aster.podSecurity" -}}
enableServiceLinks: false
securityContext:
  runAsNonRoot: true
  runAsUser: 10001
  runAsGroup: 10001
  fsGroup: 10001
  seccompProfile: {type: RuntimeDefault}
{{- with .Values.image.pullSecrets }}
imagePullSecrets:
  {{- range . }}
  - name: {{ . }}
  {{- end }}
{{- end }}
{{- end -}}

{{- define "aster.containerSecurity" -}}
securityContext:
  allowPrivilegeEscalation: false
  readOnlyRootFilesystem: true
  capabilities: {drop: [ALL]}
{{- end -}}

{{- define "aster.spread" -}}
topologySpreadConstraints:
  - maxSkew: 1
    topologyKey: kubernetes.io/hostname
    whenUnsatisfiable: ScheduleAnyway
    labelSelector:
      matchLabels: {{- include "aster.selector" . | nindent 8 }}
{{- end -}}

{{- define "aster.secretEnv" -}}
- name: {{ .env }}
  valueFrom:
    secretKeyRef: {name: {{ .secret }}, key: {{ .key }}{{ if .optional }}, optional: true{{ end }}}
{{- end -}}

{{/* Settings of every service and worker. */}}
{{- define "aster.commonEnv" -}}
{{- $name := .name -}}
{{- with .root -}}
- name: ONES_PRIMARY_DOMAIN
  value: {{ required "primaryDomain is required" .Values.primaryDomain | quote }}
- name: ONES_TENANT_ADDRESS_MODE
  value: {{ .Values.tenantAddressMode }}
{{- if .Values.telemetry.enabled }}
- name: ONES_OTEL_ENABLED
  value: "true"
- name: ONES_OTEL_SERVICE_NAME
  value: ones-{{ $name }}
- name: ONES_OTEL_EXPORTER_OTLP_ENDPOINT
  value: {{ required "telemetry.endpoint is required" .Values.telemetry.endpoint | quote }}
- name: ONES_OTEL_INSECURE
  value: {{ .Values.telemetry.insecure | quote }}
{{- end }}
{{- end -}}
{{- end -}}

{{/* Do not repeat a name that the chart sets itself. */}}
{{- define "aster.extraEnv" -}}
{{- range $name, $value := . }}
- name: {{ $name }}
  value: {{ $value | quote }}
{{- end }}
{{- end -}}

{{- define "aster.fileStoreEnv" -}}
{{- $store := .Values.fileStore -}}
{{- if $store.enabled }}
- name: ONES_FILESTORE_DRIVER
  value: s3
- name: ONES_FILESTORE_S3_BUCKET
  value: {{ required "fileStore.bucket is required" $store.bucket | quote }}
- name: ONES_FILESTORE_S3_REGION
  value: {{ required "fileStore.region is required" $store.region | quote }}
{{- with $store.endpoint }}
- name: ONES_FILESTORE_S3_ENDPOINT
  value: {{ . | quote }}
{{- end }}
{{- with $store.publicEndpoint }}
- name: ONES_FILESTORE_S3_PUBLIC_ENDPOINT
  value: {{ . | quote }}
{{- end }}
- name: ONES_FILESTORE_S3_PATH_STYLE
  value: {{ $store.pathStyle | quote }}
{{ include "aster.secretEnv" (dict "env" "ONES_FILESTORE_S3_ACCESS_KEY_ID" "secret" $store.secret "key" "access-key-id") }}
{{ include "aster.secretEnv" (dict "env" "ONES_FILESTORE_S3_SECRET_ACCESS_KEY" "secret" $store.secret "key" "secret-access-key") }}
{{- end }}
{{- end -}}
