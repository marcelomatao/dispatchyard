{{/* The chart's name, cut to fit a label. */}}
{{- define "dispatchyard.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/* The release's full name, the base of every object's name. */}}
{{- define "dispatchyard.fullname" -}}
{{- if .Values.fullnameOverride -}}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- $name := default .Chart.Name .Values.nameOverride -}}
{{- if contains $name .Release.Name -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/* The labels that select the broker's pods. */}}
{{- define "dispatchyard.selectorLabels" -}}
app.kubernetes.io/name: {{ include "dispatchyard.name" . | quote }}
app.kubernetes.io/instance: {{ .Release.Name | quote }}
{{- end -}}

{{/* The labels every object carries. */}}
{{- define "dispatchyard.labels" -}}
{{ include "dispatchyard.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service | quote }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | quote }}
{{- end -}}

{{/*
The checks that make the chart refuse to render. Cluster mode never runs
without TLS, sign-in for people, agents' tokens or a Postgres connection
that checks the server, so neither does the chart. Each message names the
value to set and why.
*/}}
{{- define "dispatchyard.check" -}}
{{- $v := .Values -}}
{{- if not $v.tls.secretName -}}
{{- fail "tls.secretName is not set: cluster mode serves only over TLS; name a kubernetes.io/tls Secret for publicURL's host" -}}
{{- end -}}
{{- if not $v.publicURL -}}
{{- fail "publicURL is not set: sign-in sends people back to it; set it to the https address people reach the broker at" -}}
{{- end -}}
{{- if or (not (hasPrefix "https://" $v.publicURL)) (contains "/" (trimPrefix "https://" $v.publicURL)) (ne (lower $v.publicURL) $v.publicURL) -}}
{{- fail "publicURL must be a lower-case https URL with no path, such as https://dispatchyard.example.com" -}}
{{- end -}}
{{- if not $v.oidc.issuer -}}
{{- fail "oidc.issuer is not set: cluster mode needs sign-in for people; set the https issuer URL of the OpenID Connect provider" -}}
{{- end -}}
{{- if not (hasPrefix "https://" $v.oidc.issuer) -}}
{{- fail "oidc.issuer must be an https URL: sign-in over http lets tokens be read and changed on the way" -}}
{{- end -}}
{{- if not $v.oidc.clientID -}}
{{- fail "oidc.clientID is not set: cluster mode needs sign-in for people; set the broker's client id at the provider" -}}
{{- end -}}
{{- if not $v.oidc.clientSecret.secretName -}}
{{- fail "oidc.clientSecret.secretName is not set: cluster mode needs sign-in for people; name the Secret that holds the broker's client secret" -}}
{{- end -}}
{{- if not $v.roles.groups -}}
{{- fail "roles.groups is empty: map at least one of the provider's groups to a role, or no one signed in can do anything" -}}
{{- end -}}
{{- if not $v.agents.authServers -}}
{{- fail "agents.authServers is empty: cluster mode serves the MCP endpoint only behind agents' access tokens; list the issuers of those tokens" -}}
{{- end -}}
{{- if not $v.agents.registered -}}
{{- fail "agents.registered is empty: cluster mode needs an agents file; register at least one agent" -}}
{{- end -}}
{{- if not $v.postgres.host -}}
{{- fail "postgres.host is not set: cluster mode keeps its log in Postgres" -}}
{{- end -}}
{{- if and (ne $v.postgres.sslmode "verify-full") (not $v.postgres.allowInsecureSSLModeForTests) -}}
{{- fail (printf "postgres.sslmode is %q: the chart requires verify-full, which checks the server's certificate and name, so the log and the password never cross the network unprotected" $v.postgres.sslmode) -}}
{{- end -}}
{{- if not $v.postgres.app.passwordSecret.name -}}
{{- fail "postgres.app.passwordSecret.name is not set: name the Secret that holds the app role's password" -}}
{{- end -}}
{{- if not $v.postgres.owner.passwordSecret.name -}}
{{- fail "postgres.owner.passwordSecret.name is not set: name the Secret that holds the owner role's password, which migrate runs as" -}}
{{- end -}}
{{- if not $v.keys.secretName -}}
{{- fail "keys.secretName is not set: name the Secret that holds master.key, answer.key and the checkpoint key" -}}
{{- end -}}
{{- if not $v.networkPolicy.postgres.to -}}
{{- fail "networkPolicy.postgres.to is empty: list the Postgres server as NetworkPolicy peers; the broker may reach nothing it does not list" -}}
{{- end -}}
{{- if not $v.networkPolicy.issuers.to -}}
{{- fail "networkPolicy.issuers.to is empty: list the sign-in provider and the agents' token issuers as NetworkPolicy peers" -}}
{{- end -}}
{{- if and $v.machines.enabled (not $v.machines.caSecret.name) -}}
{{- fail "machines.caSecret.name is not set: the machines' port needs the CA that issues machines' certificates; name the Secret that holds it" -}}
{{- end -}}
{{- if and $v.machines.enabled (eq (int $v.machines.port) (int $v.server.port)) -}}
{{- fail "machines.port is server.port: machines are served on a port of their own" -}}
{{- end -}}
{{- if and $v.machines.clusters (not $v.machines.enabled) -}}
{{- fail "machines.clusters is set but machines.enabled is false: the clusters' nodes join on the machines' port" -}}
{{- end -}}
{{- with $v.checkpointCopy -}}
{{- if .enabled -}}
{{- range $name, $value := dict "bucket" .bucket "region" .region "accessKeyID" .accessKeyID "secretAccessKey.secretName" .secretAccessKey.secretName "egress.to" .egress.to -}}
{{- if not $value -}}
{{- fail (printf "checkpointCopy.%s is not set: copying the checkpoints to an object store needs it" $name) -}}
{{- end -}}
{{- end -}}
{{- if lt (int .lockDays) 1 -}}
{{- fail "checkpointCopy.lockDays is not set: give how many days each copy stays locked, 1 to 36500" -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- with $v.plugins -}}
{{- $names := list -}}
{{- range (default (list) .approvals.plugins) -}}
{{- $names = append $names .name -}}
{{- end -}}
{{- range $secret := .secrets -}}
{{- $path := printf "/etc/dispatchyard/keys/plugin-%s" $secret.file -}}
{{- $granted := false -}}
{{- range (default (list) $v.plugins.approvals.plugins) -}}
{{- if has $path (values (default (dict) .grants)) -}}
{{- $granted = true -}}
{{- end -}}
{{- end -}}
{{- if not $granted -}}
{{- fail (printf "plugins.secrets has %q, but no plugin is granted %s" $secret.file $path) -}}
{{- end -}}
{{- end -}}
{{- if and $names (not .programs) -}}
{{- fail "plugins.programs is not set: the approved plugins' programs come from that volume; give it as a volume source" -}}
{{- end -}}
{{- range $role, $name := dict "vault.name" .vault.name "notifier" .notifier "modelAccounts" .modelAccounts -}}
{{- if and $name (not (has $name $names)) -}}
{{- fail (printf "plugins.%s is %q, which is not a plugin in plugins.approvals.plugins" $role $name) -}}
{{- end -}}
{{- end -}}
{{- range $language, $name := .policies -}}
{{- if not (has $name $names) -}}
{{- fail (printf "plugins.policies gives %s to %q, which is not a plugin in plugins.approvals.plugins" $language $name) -}}
{{- end -}}
{{- end -}}
{{- range $agent, $name := .agentProtocols -}}
{{- if not (has $name $names) -}}
{{- fail (printf "plugins.agentProtocols gives %s to %q, which is not a plugin in plugins.approvals.plugins" $agent $name) -}}
{{- end -}}
{{- end -}}
{{- range $machine, $name := .runners -}}
{{- if not (has $name $names) -}}
{{- fail (printf "plugins.runners gives %s to %q, which is not a plugin in plugins.approvals.plugins" $machine $name) -}}
{{- end -}}
{{- end -}}
{{- with .kubernetesRunner -}}
{{- if and .plugin (not (has .plugin $names)) -}}
{{- fail (printf "plugins.kubernetesRunner.plugin is %q, which is not a plugin in plugins.approvals.plugins" .plugin) -}}
{{- end -}}
{{- if ne (empty .plugin) (empty .serviceAccountName) -}}
{{- fail "plugins.kubernetesRunner needs both plugin and serviceAccountName: the runner plugin, and the service account it makes steps' jobs as" -}}
{{- end -}}
{{- end -}}
{{- if and .vault.address (not .vault.name) -}}
{{- fail "plugins.vault.address is set with no plugins.vault.name: name the vault plugin the broker asks for steps' keys" -}}
{{- end -}}
{{- if and .egress.to (not .egress.ports) -}}
{{- fail "plugins.egress.ports is empty: name the ports the plugins may reach their peers on" -}}
{{- end -}}
{{- end -}}
{{- if and (gt (int $v.server.replicas) 1) (not $v.persistence.existingClaim) (not (has "ReadWriteMany" $v.persistence.accessModes)) (not $v.persistence.allowReadWriteOnceForTests) -}}
{{- fail (printf "server.replicas is %d but persistence.accessModes has no ReadWriteMany: every broker reads and writes the data volume, so they must all be able to mount it" (int $v.server.replicas)) -}}
{{- end -}}
{{- if not $v.keys.checkpointKeyID -}}
{{- fail "keys.checkpointKeyID is not set: give the checkpoint key's id, its file name before .key" -}}
{{- end -}}
{{- end -}}

{{/*
A Postgres URL for the role user, with no password: the password comes from
PGPASSWORD, set from a Secret, so it is never in a value or a ConfigMap.
*/}}
{{- define "dispatchyard.postgresDSN" -}}
{{- $p := .root.Values.postgres -}}
{{- $q := printf "sslmode=%s" $p.sslmode -}}
{{- if $p.caSecret.name -}}
{{- $q = printf "%s&sslrootcert=/etc/dispatchyard/postgres-ca/ca.crt" $q -}}
{{- end -}}
{{- printf "postgres://%s@%s:%d/%s?%s" .user $p.host (int $p.port) $p.database $q -}}
{{- end -}}

{{/* The broker's settings file, encoded as JSON. */}}
{{- define "dispatchyard.settings" -}}
{{- $v := .Values -}}
{{- $s := dict
  "mode" "cluster"
  "listen" (printf ":%d" (int $v.server.port))
  "public_url" $v.publicURL
  "tls_cert_file" "/etc/dispatchyard/tls/tls.crt"
  "tls_key_file" "/etc/dispatchyard/tls/tls.key"
  "oidc_issuer" $v.oidc.issuer
  "oidc_client_id" $v.oidc.clientID
  "roles_file" "/etc/dispatchyard/settings/roles.json"
  "mcp_resource" (printf "%s%s" $v.publicURL $v.agents.mcpPath)
  "agent_auth_servers" (join " " $v.agents.authServers)
  "agents_file" "/etc/dispatchyard/settings/agents.json"
  "postgres_dsn" (include "dispatchyard.postgresDSN" (dict "root" . "user" $v.postgres.app.user))
  "postgres_schema" $v.postgres.schema
  "master_key_file" "/etc/dispatchyard/keys/master.key"
  "answer_key_file" "/etc/dispatchyard/keys/answer.key"
  "checkpoint_key_file" (printf "/etc/dispatchyard/keys/%s.key" $v.keys.checkpointKeyID)
  "keys_dir" "/var/lib/dispatchyard/keys"
  "checkpoint_dir" "/var/lib/dispatchyard/checkpoints"
-}}
{{- if $v.leasePolicy -}}
{{- $_ := set $s "lease_policy_file" "/etc/dispatchyard/settings/lease-policy.json" -}}
{{- end -}}
{{- if $v.metrics.enabled -}}
{{- $_ := set $s "metrics_listen" (printf ":%d" (int $v.metrics.port)) -}}
{{- end -}}
{{- if $v.machines.enabled -}}
{{- $_ := set $s "machine_listen" (printf ":%d" (int $v.machines.port)) -}}
{{- $_ := set $s "machine_ca_cert_file" "/etc/dispatchyard/keys/machine-ca.crt" -}}
{{- $_ := set $s "machine_ca_key_file" "/etc/dispatchyard/keys/machine-ca.key" -}}
{{- if $v.machines.clusters -}}
{{- $_ := set $s "machine_clusters_file" "/etc/dispatchyard/settings/machine-clusters.json" -}}
{{- end -}}
{{- end -}}
{{- if $v.checkpointCopy.enabled -}}
{{- $_ := set $s "checkpoint_copy_file" "/etc/dispatchyard/settings/checkpoint-copy.json" -}}
{{- end -}}
{{- if $v.plugins.approvals.plugins -}}
{{- $_ := set $s "plugins_file" "/etc/dispatchyard/settings/plugins.json" -}}
{{- end -}}
{{- with $v.plugins.vault.name -}}
{{- $_ := set $s "vault_plugin" . -}}
{{- end -}}
{{- with $v.plugins.vault.address -}}
{{- $_ := set $s "vault_address" . -}}
{{- end -}}
{{- with $v.plugins.notifier -}}
{{- $_ := set $s "notifier_plugin" . -}}
{{- end -}}
{{- with $v.plugins.modelAccounts -}}
{{- $_ := set $s "model_accounts_plugin" . -}}
{{- end -}}
{{- with $v.plugins.judgment.model -}}
{{- $_ := set $s "judgment_model" . -}}
{{- end -}}
{{- with $v.plugins.judgment.topModel -}}
{{- $_ := set $s "judgment_top_model" . -}}
{{- end -}}
{{- with $v.plugins.judgment.callsAnHour -}}
{{- $_ := set $s "judgment_calls_an_hour" (int . | toString) -}}
{{- end -}}
{{- if $v.plugins.policies -}}
{{- $pairs := list -}}
{{- range $language, $name := $v.plugins.policies -}}
{{- $pairs = append $pairs (printf "%s=%s" $language $name) -}}
{{- end -}}
{{- $_ := set $s "policy_plugins" (join "," $pairs) -}}
{{- end -}}
{{- if $v.plugins.agentProtocols -}}
{{- $pairs := list -}}
{{- range $agent, $name := $v.plugins.agentProtocols -}}
{{- $pairs = append $pairs (printf "%s=%s" $agent $name) -}}
{{- end -}}
{{- $_ := set $s "agent_protocols" (join "," $pairs) -}}
{{- end -}}
{{- if $v.plugins.runners -}}
{{- $pairs := list -}}
{{- range $machine, $name := $v.plugins.runners -}}
{{- $pairs = append $pairs (printf "%s=%s" $machine $name) -}}
{{- end -}}
{{- $_ := set $s "runners" (join "," $pairs) -}}
{{- end -}}
{{- if $v.oidc.groupsScope -}}
{{- $_ := set $s "oidc_groups_scope" $v.oidc.groupsScope -}}
{{- end -}}
{{- toJson $s -}}
{{- end -}}

{{/* The broker's image, by digest when one is given. */}}
{{- define "dispatchyard.image" -}}
{{- $i := .Values.image -}}
{{- if $i.digest -}}
{{- printf "%s@%s" $i.repository $i.digest -}}
{{- else -}}
{{- printf "%s:%s" $i.repository (default .Chart.AppVersion $i.tag) -}}
{{- end -}}
{{- end -}}

{{/* A plugin's: the restricted level, as a user other than the broker's. */}}
{{- define "dispatchyard.pluginSecurityContext" -}}
{{- include "dispatchyard.containerSecurityContext" . | replace "runAsUser: 65532" "runAsUser: 65533" -}}
{{- end -}}

{{/*
The Secret sources of the secrets granted to one plugin, by the paths its
grants name, or nothing.
*/}}
{{- define "dispatchyard.pluginSecrets" -}}
{{- $grants := values (default (dict) .plugin.grants) -}}
{{- range .root.Values.plugins.secrets -}}
{{- if has (printf "/etc/dispatchyard/keys/plugin-%s" .file) $grants }}
- secret:
    name: {{ .secretName | quote }}
    items:
      - {key: {{ .key | quote }}, path: {{ printf "plugin-%s" .file | quote }}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/*
What a container of the broker's pod does before it is told to stop: serve
for as long as the cluster's nodes may still send it new connections, which
they do for a moment after the pod starts to end. Kubernetes has this wait
of its own from 1.30.
*/}}
{{- define "dispatchyard.preStop" -}}
{{- if semverCompare ">=1.30-0" .Capabilities.KubeVersion.Version -}}
lifecycle:
  preStop:
    sleep: {seconds: 5}
{{- end -}}
{{- end -}}

{{/* The security context of every container: the restricted level. */}}
{{- define "dispatchyard.containerSecurityContext" -}}
runAsNonRoot: true
runAsUser: 65532
runAsGroup: 65532
privileged: false
allowPrivilegeEscalation: false
readOnlyRootFilesystem: true
capabilities:
  drop: [ALL]
seccompProfile:
  type: RuntimeDefault
{{- end -}}

{{/* The egress rules every release pod needs: DNS and Postgres. */}}
{{- define "dispatchyard.egressDNSAndPostgres" -}}
{{- $n := .Values.networkPolicy -}}
- to:
    {{- toYaml $n.dns.to | nindent 4 }}
  ports:
    - {port: 53, protocol: UDP}
    - {port: 53, protocol: TCP}
- to:
    {{- toYaml $n.postgres.to | nindent 4 }}
  ports:
    {{- range (default (list .Values.postgres.port) $n.postgres.ports) }}
    - {port: {{ . }}, protocol: TCP}
    {{- end }}
{{- end -}}
