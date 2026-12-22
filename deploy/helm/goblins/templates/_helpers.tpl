{{- define "goblins.name" -}}{{ .Release.Name | trunc 50 | trimSuffix "-" }}{{- end -}}

{{- define "goblins.workloadNamespace" -}}
{{- default (printf "%s-workloads" .Release.Namespace) .Values.workloads.namespace -}}
{{- end -}}

{{- define "goblins.labels" -}}
app.kubernetes.io/name: goblins
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version }}
{{- end -}}

{{- define "goblins.selector" -}}
app.kubernetes.io/name: goblins
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/component: control-plane
{{- end -}}

{{- define "goblins.restricted" -}}
allowPrivilegeEscalation: false
privileged: false
readOnlyRootFilesystem: true
capabilities: {drop: [ALL]}
{{- end -}}

{{/* One environment variable per entry of an envKeys map. Takes the map and its path in values. */}}
{{- define "goblins.envKeys" -}}
{{- $path := .path -}}
{{- range $name, $ref := .keys }}
- name: {{ $name }}
  valueFrom: {secretKeyRef: {name: {{ required (printf "%s.%s.name is required" $path $name) $ref.name }}, key: {{ required (printf "%s.%s.key is required" $path $name) $ref.key }}}}
{{- end }}
{{- end -}}

{{/* One volume per entry of a files map. Takes the map and its path in values. */}}
{{- define "goblins.secretVolumes" -}}
{{- $path := .path -}}
{{- range $name, $file := .files }}
- name: "secret-{{ $name }}"
  secret:
    secretName: {{ required (printf "%s.%s.name is required" $path $name) $file.name }}
    defaultMode: 0400
    {{- with $file.items }}
    items:
      {{- range $key, $path := . }}
      - {key: {{ $key | quote }}, path: {{ $path | quote }}}
      {{- end }}
    {{- end }}
{{- end }}
{{- end -}}

{{/* Labels the network policies know the model gateway's pod by. */}}
{{- define "goblins.modelGateway.selector" -}}
app.kubernetes.io/name: goblins
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/component: model-gateway
{{- end -}}
