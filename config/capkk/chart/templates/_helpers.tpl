{{- define "capkk.managers" -}}
{{- dict "capkk-controller-manager" .Values.capkkControllerManager "kk-controller-manager" .Values.kkControllerManager | toYaml -}}
{{- end -}}

{{- define "capkk.leaseName" -}}
controller-leader-election-{{ trimSuffix "-controller-manager" . }}
{{- end -}}

{{- define "capkk.labels" -}}
cluster.x-k8s.io/provider: infrastructure-kk
{{- end -}}

{{- define "capkk.webhookCAAnnotation" -}}
cert-manager.io/inject-ca-from: {{ printf "%s/capkk-serving-cert" .Release.Namespace | quote }}
{{- end -}}
