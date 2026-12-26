{{- define "dispatchyard-node.fullname" -}}
{{- printf "%s-%s" .Release.Name .Chart.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "dispatchyard-node.selectorLabels" -}}
app.kubernetes.io/name: {{ .Chart.Name }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "dispatchyard-node.labels" -}}
{{ include "dispatchyard-node.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version }}
{{- end -}}

{{- define "dispatchyard-node.image" -}}
{{- $i := .Values.image -}}
{{- if $i.digest -}}
{{- printf "%s@%s" $i.repository $i.digest -}}
{{- else -}}
{{- printf "%s:%s" $i.repository (default .Chart.AppVersion $i.tag) -}}
{{- end -}}
{{- end -}}

{{- define "dispatchyard-node.check" -}}
{{- $b := .Values.broker.address -}}
{{- if not (regexMatch "^https://[^/@?#]+:[0-9]+$" $b) -}}
{{- fail "broker.address must be the brokers' machines' address, https://HOST:PORT" -}}
{{- end -}}
{{- if and .Values.joinCodes.secretName .Values.nodeTokens.audience -}}
{{- fail "set nodeTokens.audience or joinCodes.secretName, not both: a node joins one way" -}}
{{- end -}}
{{- if not (or .Values.joinCodes.secretName .Values.nodeTokens.audience) -}}
{{- fail "set nodeTokens.audience, for nodes to join with their tokens, or joinCodes.secretName, the Secret of their join codes" -}}
{{- end -}}
{{- if not (regexMatch "^[a-z0-9]([a-z0-9-]*[a-z0-9])?$" .Values.stepsNamespace) -}}
{{- fail "stepsNamespace must be the namespace the Kubernetes runner runs steps in" -}}
{{- end -}}
{{- if not (regexMatch "^/[^ ]+$" .Values.podsCgroup) -}}
{{- fail "podsCgroup must be an absolute path on the node" -}}
{{- end -}}
{{- if not (regexMatch "^/[^ ]+$" .Values.identityDir) -}}
{{- fail "identityDir must be an absolute path on the node" -}}
{{- end -}}
{{- end -}}

{{- define "dispatchyard-node.containerSecurityContext" -}}
allowPrivilegeEscalation: false
readOnlyRootFilesystem: true
capabilities:
  drop: [ALL]
{{- end -}}

{{- define "dispatchyard-node.mounts" -}}
- name: identity
  mountPath: /var/lib/dispatchyard/node
{{- if .Values.broker.caConfigMap.name }}
- name: broker-ca
  mountPath: /etc/dispatchyard/broker-ca
  readOnly: true
{{- end }}
{{- end -}}
