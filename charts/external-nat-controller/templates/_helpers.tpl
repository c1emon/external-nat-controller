{{- define "nat.user" -}}
{{- if not (and (kindIs "bool" .Values.claimAccess) (kindIs "bool" .Values.webhook.certManager.enabled)) -}}
{{- fail "claimAccess and webhook.certManager.enabled must be booleans" -}}
{{- end -}}
{{- if and .Values.webhook.url (not .Values.controllerUser) -}}
{{- fail "webhook.url requires controllerUser" -}}
{{- end -}}
{{- $user := default (printf "system:serviceaccount:%s:external-nat-controller" .Release.Namespace) .Values.controllerUser -}}
{{- if or (eq $user "system:anonymous") (ne $user (trim $user)) -}}
{{- fail "invalid controllerUser" -}}
{{- end -}}
{{- if and (or .Values.claimAccess (hasPrefix "system:serviceaccount:" $user)) (not (regexMatch "^system:serviceaccount:[a-z0-9][-a-z0-9]*:[a-z0-9][-a-z0-9.]*$" $user)) -}}
{{- fail "expected a ServiceAccount username" -}}
{{- end -}}
{{- $user -}}
{{- end -}}

{{- define "nat.subject" -}}
{{- $user := include "nat.user" . -}}
{{- if hasPrefix "system:serviceaccount:" $user -}}
{{- $parts := splitList ":" $user -}}
- kind: ServiceAccount
  namespace: {{ index $parts 2 | quote }}
  name: {{ index $parts 3 | quote }}
{{- else -}}
- kind: User
  apiGroup: rbac.authorization.k8s.io
  name: {{ $user | quote }}
{{- end -}}
{{- end -}}
