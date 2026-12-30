{{- define "nat.saName" -}}
{{- if and (hasKey .Values "serviceAccount") (not (kindIs "map" .Values.serviceAccount)) -}}
{{- fail "serviceAccount must be an object" -}}
{{- end -}}
{{- $sa := .Values.serviceAccount | default dict -}}
{{- if and (hasKey $sa "create") (not (kindIs "bool" $sa.create)) -}}
{{- fail "serviceAccount.create must be a boolean" -}}
{{- end -}}
{{- if and (hasKey $sa "name") (not (kindIs "string" $sa.name)) -}}
{{- fail "serviceAccount.name must be a string" -}}
{{- end -}}
{{- $external := and (hasKey $sa "create") (not $sa.create) -}}
{{- if and .Values.webhook.url (or $external $sa.name) -}}
{{- fail "VM mode uses controllerUser only; leave serviceAccount at its defaults" -}}
{{- end -}}
{{- if and $external (not $sa.name) -}}
{{- fail "serviceAccount.create=false requires serviceAccount.name" -}}
{{- end -}}
{{- default "external-nat-controller" $sa.name -}}
{{- end -}}

{{- define "nat.user" -}}
{{- if hasKey .Values "policy" -}}
{{- fail "remove policy from Chart values and manage the external-nat-policy ConfigMap separately" -}}
{{- end -}}
{{- if not (and (kindIs "string" .Values.webhook.url) (kindIs "string" .Values.controllerUser)) -}}
{{- fail "webhook.url and controllerUser must be strings" -}}
{{- end -}}
{{- if and (not .Values.webhook.url) .Values.controllerUser -}}
{{- fail "controllerUser is only configurable with webhook.url" -}}
{{- end -}}
{{- if not (and (kindIs "bool" .Values.claimAccess) (kindIs "bool" .Values.webhook.certManager.enabled)) -}}
{{- fail "claimAccess and webhook.certManager.enabled must be booleans" -}}
{{- end -}}
{{- if and .Values.webhook.url (not .Values.controllerUser) -}}
{{- fail "webhook.url requires controllerUser" -}}
{{- end -}}
{{- $user := default (printf "system:serviceaccount:%s:%s" .Release.Namespace (include "nat.saName" .)) .Values.controllerUser -}}
{{- if or (eq $user "system:anonymous") (ne $user (trim $user)) -}}
{{- fail "invalid controllerUser" -}}
{{- end -}}
{{- if or .Values.claimAccess (hasPrefix "system:serviceaccount:" $user) -}}
{{- $parts := splitList ":" $user -}}
{{- $label := "[a-z0-9]([-a-z0-9]*[a-z0-9])?" -}}
{{- $pattern := printf "^system:serviceaccount:%s:%s([.]%s)*$" $label $label $label -}}
{{- if or (not (regexMatch $pattern $user)) (gt (len (index $parts 2)) 63) (gt (len (index $parts 3)) 253) -}}
{{- fail "expected a ServiceAccount username" -}}
{{- end -}}
{{- if eq (index $parts 3) "default" -}}
{{- fail "use a dedicated ServiceAccount, not default" -}}
{{- end -}}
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
