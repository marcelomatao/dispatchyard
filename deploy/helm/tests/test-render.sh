#!/usr/bin/env bash
# test-render.sh: lint and render the Dispatchyard chart with helm alone.
#
#   deploy/helm/tests/test-render.sh        (HELM names the helm binary; default: helm)
#
# Every good value set renders: values-good.yaml alone, and each
# values-good-*.yaml laid over it. Every bad value set, values-bad-*.yaml
# laid over values-good.yaml, fails to render, with the message its
# "# expect: " line gives. The chart's own defaults fail too, since they
# name no TLS Secret. It needs helm and jq, and no cluster.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
chart="$here/../dispatchyard"
helm="${HELM:-helm}"
good="$here/values-good.yaml"
failed=0

pass() { echo "ok   $*"; }
fail() { echo "FAIL $*"; failed=1; }

# render prints the manifests the chart renders with the given -f files.
render() {
	local args=()
	for f in "$@"; do args+=(-f "$f"); done
	"$helm" template t "$chart" --namespace dy "${args[@]}"
}

# settings prints the broker's settings file from the rendered ConfigMap.
settings() {
	render "$@" | awk '/^  dispatchyard.json: \|-$/ && !done { getline; sub(/^ +/, ""); print; done = 1 }'
}

# expect_json checks that the jq filter $2 holds on the settings of value set $1.
expect_json() {
	local name="$1" filter="$2"
	shift 2
	if settings "$@" | jq -e "$filter" >/dev/null; then
		pass "$name: settings have $filter"
	else
		fail "$name: settings do not have $filter:"
		settings "$@" || true
	fi
}

if out="$("$helm" lint --strict "$chart" -f "$good" 2>&1)"; then
	pass "helm lint --strict with values-good.yaml"
else
	fail "helm lint --strict with values-good.yaml: $out"
fi

if out="$("$helm" template t "$chart" 2>&1)"; then
	fail "the chart's defaults rendered, though they name no TLS Secret"
elif grep -qF "tls.secretName is not set" <<<"$out"; then
	pass "the chart's defaults are refused: no TLS Secret"
else
	fail "the chart's defaults are refused, but not for the missing TLS Secret: $out"
fi

for f in "$good" "$here"/values-good-*.yaml; do
	[ -e "$f" ] || continue
	name="$(basename "$f")"
	sets=("$good")
	[ "$f" = "$good" ] || sets+=("$f")
	if out="$(render "${sets[@]}" 2>&1)"; then
		pass "$name renders"
	else
		fail "$name does not render: $out"
		continue
	fi
	expect_json "$name" '.mode == "cluster"' "${sets[@]}"
	expect_json "$name" '.mcp_resource == .public_url + "/mcp"' "${sets[@]}"
	# The DSN names a user and no password: that comes from PGPASSWORD.
	expect_json "$name" '.postgres_dsn | test("^postgres://[a-z_]+@")' "${sets[@]}"
	expect_json "$name" 'has("oidc_client_secret") or has("oidc_client_secret_file") | not' "${sets[@]}"
done

expect_json values-good.yaml '.postgres_dsn | test("[?]sslmode=verify-full&sslrootcert=")' "$good"
expect_json values-good.yaml '.checkpoint_key_file == "/etc/dispatchyard/keys/cp1.key"' "$good"

# The lease policy file is set only with a policy, and holds it as given,
# its byte counts as whole numbers.
expect_json values-good.yaml 'has("lease_policy_file") | not' "$good"
policy="$here/values-good-lease-policy.yaml"
expect_json values-good-lease-policy.yaml \
	'.lease_policy_file == "/etc/dispatchyard/settings/lease-policy.json"' "$good" "$policy"
lease_policy="$(render "$good" "$policy" |
	awk '/^  lease-policy.json: \|-$/ && !done { getline; sub(/^ +/, ""); print; done = 1 }')"
if jq -e '.floors.build == {memory_bytes: 8589934592, disk_bytes: 21474836480} and
	.tight_at_percent == 85 and .leases_per_customer == 40 and
	.customers == {acme: {leases_per_customer: 80}}' <<<"$lease_policy" >/dev/null &&
	! grep -qE '[0-9]e[+]?[0-9]' <<<"$lease_policy"; then
	pass "values-good-lease-policy.yaml: lease-policy.json holds the policy, in whole numbers"
else
	fail "values-good-lease-policy.yaml: lease-policy.json is not the policy given: $lease_policy"
fi

# expect_line checks that template $2, rendered with values-good.yaml and
# the files after $3, has a line matching the extended regex $3.
expect_line() {
	local name="$1" template="$2" re="$3"
	shift 3
	if render "$good" "$@" | awk -v t="# Source: dispatchyard/templates/$template" \
		'/^# Source: / { on = ($0 == t) } on' | grep -E -- "$re" >/dev/null; then
		pass "$name: $template has /$re/"
	else
		fail "$name: $template has no line matching /$re/"
	fi
}

# The pod meets the restricted Pod Security Standard and runs one replica
# by default, replaced with Recreate, with no disruption budget.
for re in '^  replicas: 1$' '^    type: Recreate$' \
	'^      automountServiceAccountToken: false$' '^      enableServiceLinks: false$' \
	'^        runAsNonRoot: true$' '^            runAsUser: 65532$' \
	'^            allowPrivilegeEscalation: false$' '^            readOnlyRootFilesystem: true$' \
	'^              drop: \[ALL\]$' '^              type: RuntimeDefault$' '^          type: RuntimeDefault$' \
	'^              memory: 512Mi$' '^          args: \[server, --config, /etc/dispatchyard/settings/dispatchyard.json\]$' \
	'^            httpGet: \{path: /v1/health, port: https, scheme: HTTPS\}$' \
	'^                    - \{key: "cp1.key", path: "cp1.key"\}$' \
	'^        - name: copy-keys$' \
	'^          args: \[keys, install, --from, /etc/dispatchyard/keys-secret, --to, /etc/dispatchyard/keys\]$' \
	'^            - \{name: keys-secret, mountPath: /etc/dispatchyard/keys-secret, readOnly: true\}$' \
	'^            - \{name: keys, mountPath: /etc/dispatchyard/keys, readOnly: true\}$' \
	'^            sizeLimit: 1Mi$' \
	'^          image: "dispatchyard:ci"$' '^              value: /etc/dispatchyard/trusted-ca/ca.crt$'; do
	expect_line values-good.yaml deployment.yaml "$re" "$here/values-good-trusted-ca.yaml"
done
# No field that needs a newer Kubernetes, and no fsGroup, which would make
# the copied keys readable by the group.
if render "$good" | grep -E '^ *(defaultUser|fsGroup):' >/dev/null; then
	fail "values-good.yaml: the pod uses defaultUser or fsGroup"
else
	pass "values-good.yaml: no defaultUser and no fsGroup"
fi
# The machines' port: off by default; on, its setting, its CA among the
# copied keys, a port on the pod and the Service, and its own ingress rule.
expect_json values-good.yaml 'has("machine_listen") or has("machine_ca_key_file") | not' "$good"
machines="$here/values-good-machines.yaml"
expect_json values-good-machines.yaml '.machine_listen == ":8444" and
	.machine_ca_cert_file == "/etc/dispatchyard/keys/machine-ca.crt" and
	.machine_ca_key_file == "/etc/dispatchyard/keys/machine-ca.key"' "$good" "$machines"
for re in '^            - name: machines$' '^              containerPort: 8444$' \
	'^                  name: "dispatchyard-machine-ca"$' \
	'^                    - \{key: "machine-ca.crt", path: machine-ca.crt\}$' \
	'^                    - \{key: "machine-ca.key", path: machine-ca.key\}$'; do
	expect_line values-good-machines.yaml deployment.yaml "$re" "$machines"
done
expect_line values-good-machines.yaml service.yaml '^      port: 8444$' "$machines"
expect_line values-good-machines.yaml service.yaml '^      targetPort: machines$' "$machines"
expect_line values-good-machines.yaml networkpolicy.yaml '^        - \{port: machines, protocol: TCP\}$' "$machines"
expect_line values-good-machines.yaml networkpolicy.yaml '^            cidr: 203\.0\.113\.0/24$' "$machines"
# The metrics page: off by default; on, a port on the pod alone, and its own
# ingress rule.
expect_json values-good.yaml 'has("metrics_listen") | not' "$good"
metrics="$here/values-good-metrics.yaml"
expect_json values-good-metrics.yaml '.metrics_listen == ":9090"' "$good" "$metrics"
expect_line values-good-metrics.yaml deployment.yaml '^              containerPort: 9090$' "$metrics"
expect_line values-good-metrics.yaml networkpolicy.yaml '^        - \{port: metrics, protocol: TCP\}$' "$metrics"
expect_line values-good-metrics.yaml networkpolicy.yaml '^              kubernetes.io/metadata.name: monitoring$' "$metrics"
# The clusters whose nodes join with their tokens: a file of them, with each
# one's public keys beside it.
clusters="$here/values-good-machine-clusters.yaml"
expect_json values-good.yaml 'has("machine_clusters_file") | not' "$good"
expect_json values-good-machine-clusters.yaml '.machine_clusters_file == "/etc/dispatchyard/settings/machine-clusters.json"' "$good" "$clusters"
expect_line values-good-machine-clusters.yaml configmap.yaml \
	'^    \{"clusters":\[\{.*"keys_file":"/etc/dispatchyard/settings/machine-cluster-0.keys.json".*"service_account":"dispatchyard-nodes/nodes-dispatchyard-node"\}\]\}$' "$clusters"
expect_line values-good-machine-clusters.yaml configmap.yaml '^  machine-cluster-0.keys.json: \|-$' "$clusters"
for t in deployment.yaml service.yaml networkpolicy.yaml; do
	if render "$good" | awk -v t="# Source: dispatchyard/templates/$t" '/^# Source: / { on = ($0 == t) } on' |
		grep -E 'name: machines|port: machines|machine-ca' >/dev/null; then
		fail "values-good.yaml: $t mentions machines, which are off"
	else
		pass "values-good.yaml: $t has no machines' port"
	fi
done
# The checkpoint copy: off by default; on, its own file, its secret key
# among the copied keys and only the object store let out.
expect_json values-good.yaml 'has("checkpoint_copy_file") | not' "$good"
copy="$here/values-good-checkpoint-copy.yaml"
expect_json values-good-checkpoint-copy.yaml \
	'.checkpoint_copy_file == "/etc/dispatchyard/settings/checkpoint-copy.json"' "$good" "$copy"
copy_file="$(render "$good" "$copy" |
	awk '/^  checkpoint-copy.json: \|-$/ && !done { getline; sub(/^ +/, ""); print; done = 1 }')"
if jq -e '. == {endpoint: "https://objects.example.com", region: "us-east-1", bucket: "dy-checkpoints",
	access_key_id: "AKIAEXAMPLEONLY", secret_access_key_file: "/etc/dispatchyard/keys/object-store.secret",
	lock_days: 400}' <<<"$copy_file" >/dev/null; then
	pass "values-good-checkpoint-copy.yaml: checkpoint-copy.json names the bucket and the key's file"
else
	fail "values-good-checkpoint-copy.yaml: checkpoint-copy.json is not as given: $copy_file"
fi
expect_line values-good-checkpoint-copy.yaml deployment.yaml '^                  name: "dispatchyard-object-store"$' "$copy"
expect_line values-good-checkpoint-copy.yaml deployment.yaml \
	'^                    - \{key: "secret-access-key", path: object-store.secret\}$' "$copy"
expect_line values-good-checkpoint-copy.yaml networkpolicy.yaml '^            cidr: 192\.0\.2\.40/32$' "$copy"
if render "$good" "$copy" | awk '/^# Source: / { on = ($0 == "# Source: dispatchyard/templates/configmap.yaml") } on' |
	grep -F 'secret-access-key' >/dev/null; then
	fail "values-good-checkpoint-copy.yaml: the ConfigMap names the secret key's Secret entry"
else
	pass "values-good-checkpoint-copy.yaml: the ConfigMap holds the key's file name only"
fi
# Plugins: none by default; with some, each in a container of its own with
# its programs, its own plugins file and its own secrets, the broker with
# their sockets alone, the vault and notifier settings, and their peers.
expect_json values-good.yaml 'has("plugins_file") or has("vault_plugin") or has("notifier_plugin") or has("model_accounts_plugin") or has("judgment_model") or has("agent_protocols") | not' "$good"
plugins="$here/values-good-plugins.yaml"
expect_json values-good-plugins.yaml '.plugins_file == "/etc/dispatchyard/settings/plugins.json" and
	(has("plugins_dir") | not) and .vault_plugin == "openbao" and
	.vault_address == "https://bao.example.com:8200" and .notifier_plugin == "slack" and
	.model_accounts_plugin == "model-accounts" and .judgment_model == "claude/claude-haiku-5-5" and
	.judgment_top_model == "claude/claude-opus-5-6" and .judgment_calls_an_hour == "120" and
	.agent_protocols == "acme/planner=a2a,acme/writer=a2a"' "$good" "$plugins"
plugins_file="$(render "$good" "$plugins" |
	awk '/^  plugins.json: \|-$/ && !done { getline; sub(/^ +/, ""); print; done = 1 }')"
if jq -e '.plugins == [{name: "openbao", socket: "/var/run/dispatchyard/plugins/openbao/plugin.sock"},
	{name: "slack", socket: "/var/run/dispatchyard/plugins/slack/plugin.sock"},
	{name: "model-accounts", socket: "/var/run/dispatchyard/plugins/model-accounts/plugin.sock"},
	{name: "a2a", socket: "/var/run/dispatchyard/plugins/a2a/plugin.sock"}]' <<<"$plugins_file" >/dev/null; then
	pass "values-good-plugins.yaml: the broker's plugins.json holds the sockets alone"
else
	fail "values-good-plugins.yaml: the broker's plugins.json is not the sockets alone: $plugins_file"
fi
slack_file="$(render "$good" "$plugins" |
	awk '/^  slack.json: \|-$/ && !done { getline; sub(/^ +/, ""); print; done = 1 }')"
if jq -e '[.plugins[].name] == ["slack"] and .publishers[0].name == "acme" and
	.plugins[0].grants.token == "/etc/dispatchyard/keys/plugin-slack-token"' <<<"$slack_file" >/dev/null; then
	pass "values-good-plugins.yaml: slack.json approves that plugin alone"
else
	fail "values-good-plugins.yaml: slack.json is not that plugin's approval: $slack_file"
fi
# container prints one container of the rendered broker's pod.
container() {
	render "$good" "$plugins" | awk -v want="        - name: $1" \
		'/^      [a-z]/ { on = 0 } /^        - name: / { on = ($0 == want) } on'
}
broker="$(container broker)"
if [ -n "$broker" ] && ! grep -E 'plugin-programs|-keys, |-secret, |-run, |-file, ' <<<"$broker" >/dev/null &&
	grep -qF 'name: plugin-slack-socket, mountPath: /var/run/dispatchyard/plugins/slack' <<<"$broker"; then
	pass "values-good-plugins.yaml: the broker's container has the plugins' sockets alone"
else
	fail "values-good-plugins.yaml: the broker's container has more of the plugins than their sockets: $broker"
fi
slack="$(container plugin-slack)"
if grep -qF 'runAsUser: 65533' <<<"$slack" && grep -qF 'name: plugin-slack-keys, mountPath' <<<"$slack" &&
	! grep -E 'name: (keys|tls|data|settings|plugin-openbao)|models-token|PGPASSWORD|secretKeyRef' <<<"$slack" >/dev/null; then
	pass "values-good-plugins.yaml: a plugin's container has a user of its own and nothing of the broker's"
else
	fail "values-good-plugins.yaml: the Slack plugin's container: $slack"
fi
# A broker that still serves as its pod ends still needs its plugins.
if grep -qF 'sleep: {seconds: 5}' <<<"$slack"; then
	pass "values-good-plugins.yaml: a plugin's container waits as the broker's does"
else
	fail "values-good-plugins.yaml: a plugin's container stops before the broker's: $slack"
fi
if container plugin-openbao | grep -F 'keys' >/dev/null; then
	fail "values-good-plugins.yaml: a plugin with no secret has some"
else
	pass "values-good-plugins.yaml: a plugin with no secret has none"
fi
for re in '^            - \{name: plugin-programs, mountPath: /opt/dispatchyard/plugins, readOnly: true\}$' \
	'^        - name: copy-keys-slack$' '^            - /var/run/dispatchyard/plugins/openbao/plugin\.sock$' \
	'^            reference: registry\.example\.com/dispatchyard-plugins@sha256:0{64}$' \
	'^                    - \{key: "token", path: "plugin-slack-token"\}$'; do
	expect_line values-good-plugins.yaml deployment.yaml "$re" "$plugins"
done
expect_line values-good-plugins.yaml networkpolicy.yaml '^        - \{port: 8200, protocol: TCP\}$' "$plugins"
# The Kubernetes runner's container alone has the service account's token.
runners="$here/values-good-runners.yaml"
expect_json values-good-runners.yaml '.runners == "acme/builder-1=kubernetes,acme/builder-2=kubernetes"' "$good" "$runners"
expect_json values-good.yaml 'has("runners") | not' "$good"
for re in '^      serviceAccountName: "dispatchyard-runner"$' '^      automountServiceAccountToken: false$'; do
	expect_line values-good-runners.yaml deployment.yaml "$re" "$runners"
done
tokens="$(render "$good" "$runners" | awk '/^        - name: / { c = $3 } /name: runner-token, mountPath/ { print c }')"
if [ "$tokens" = plugin-kubernetes ]; then
	pass "values-good-runners.yaml: the runner's container alone has the service account's token"
else
	fail "values-good-runners.yaml: the service account's token is mounted in: $tokens"
fi
if render "$good" "$plugins" | grep -E 'runner-token|serviceAccountName|serviceAccountToken:' >/dev/null; then
	fail "values-good-plugins.yaml: a service account with no Kubernetes runner"
else
	pass "values-good-plugins.yaml: no service account with no Kubernetes runner"
fi
if render "$good" | grep -E 'plugin-|plugins.json' >/dev/null; then
	fail "values-good.yaml: something of plugins rendered with none approved"
else
	pass "values-good.yaml: nothing of plugins with none approved"
fi
# Two or more brokers: rolled one at a time, spread over nodes, a
# disruption budget of one, MCP clients kept with one broker, and the
# volume all can mount.
two="$here/values-good-two-servers.yaml"
for re in '^  replicas: 2$' '^    type: RollingUpdate$' '^    rollingUpdate: \{maxSurge: 1, maxUnavailable: 0\}$' \
	'^      topologySpreadConstraints:$' '^          topologyKey: kubernetes\.io/hostname$'; do
	expect_line values-good-two-servers.yaml deployment.yaml "$re" "$two"
done
expect_line values-good-two-servers.yaml service.yaml '^  sessionAffinity: ClientIP$' "$two"
expect_line values-good-two-servers.yaml pdb.yaml '^  maxUnavailable: 1$' "$two"
expect_line values-good-two-servers.yaml pvc.yaml '^    - ReadWriteMany$' "$two"
expect_line values-good-two-servers-claim.yaml deployment.yaml '^  replicas: 3$' "$here/values-good-two-servers-claim.yaml"
expect_line values-good.yaml pvc.yaml '^    - ReadWriteOnce$'
# A broker that ends serves until nothing is sent to it any more, where the
# cluster can wait.
expect_line values-good.yaml deployment.yaml '^              sleep: \{seconds: 5\}$'
if "$helm" template t "$chart" --namespace dy -f "$good" --kube-version 1.29.0 | grep -E 'preStop' >/dev/null; then
	fail "values-good.yaml: a preStop sleep on Kubernetes 1.29, which has none"
else
	pass "values-good.yaml: no preStop sleep on Kubernetes 1.29"
fi
for t in pdb.yaml service.yaml deployment.yaml; do
	if render "$good" | awk -v t="# Source: dispatchyard/templates/$t" '/^# Source: / { on = ($0 == t) } on' |
		grep -E 'PodDisruptionBudget|sessionAffinity|topologySpreadConstraints|RollingUpdate' >/dev/null; then
		fail "values-good.yaml: $t has what only two or more brokers need"
	else
		pass "values-good.yaml: $t has nothing only two or more brokers need"
	fi
done
expect_line values-good.yaml service.yaml '^    - name: https$'
expect_line values-good.yaml service.yaml '^      targetPort: https$'
expect_line values-good.yaml pvc.yaml '^    helm.sh/resource-policy: keep$'
# The migrate Job: a hook before install and upgrade, as the owner role,
# whose password only it gets; its own network policy is a hook too.
for re in '^    helm.sh/hook: pre-install,pre-upgrade$' '^    helm.sh/hook-weight: "-10"$' \
	'^            - migrate$' '^            - "dispatchyard_app"$' \
	'^              value: "postgres://dispatchyard_owner@postgres\.example\.com:5432/dispatchyard[?]sslmode=verify-full&sslrootcert=/etc/dispatchyard/postgres-ca/ca\.crt"$' \
	'^                  name: "dispatchyard-postgres-owner"$' '^            readOnlyRootFilesystem: true$' \
	'^      restartPolicy: Never$'; do
	expect_line values-good.yaml migrate-job.yaml "$re"
done
if render "$good" | awk '/^# Source: / { on = ($0 == "# Source: dispatchyard/templates/deployment.yaml") } on' |
	grep -F dispatchyard-postgres-owner >/dev/null; then
	fail "values-good.yaml: the broker's pod gets the owner role's password"
else
	pass "values-good.yaml: the broker's pod does not get the owner role's password"
fi
if render "$good" "$here/values-good-no-migrate.yaml" | grep -F 'helm.sh/hook' >/dev/null; then
	fail "values-good-no-migrate.yaml: a hook rendered with migrate.enabled false"
else
	pass "values-good-no-migrate.yaml: no migrate Job"
fi

# The network policies: deny by default; in, only HTTPS from the listed
# sources; out, only DNS, Postgres and the issuers, each with its peers.
for re in '^  policyTypes: \[Ingress, Egress\]$' '^        - \{port: https, protocol: TCP\}$' \
	'^        - \{port: 53, protocol: UDP\}$' '^        - \{port: 53, protocol: TCP\}$' \
	'^        - \{port: 5432, protocol: TCP\}$' '^        - \{port: 443, protocol: TCP\}$' \
	'^            cidr: 192\.0\.2\.10/32$' '^            cidr: 198\.51\.100\.0/24$' \
	'^  name: t-dispatchyard-default-deny$'; do
	expect_line values-good.yaml networkpolicy.yaml "$re"
done
expect_line values-good-no-ingress.yaml networkpolicy.yaml '^  ingress: \[\]$' "$here/values-good-no-ingress.yaml"
# A rule with no "to" or "from" would allow every peer.
if render "$good" | grep -E '^ *- ports:$' >/dev/null; then
	fail "values-good.yaml: a network policy rule has ports but no peers, which allows every peer"
else
	pass "values-good.yaml: every network policy rule names its peers"
fi
if render "$good" | grep -E '^ *(hostNetwork|hostPID|hostIPC|privileged): true$' >/dev/null; then
	fail "values-good.yaml: something uses the host's namespaces or runs privileged"
else
	pass "values-good.yaml: nothing uses the host's namespaces or runs privileged"
fi
if render "$good" | grep -E '^ *fsGroup:' >/dev/null; then
	fail "values-good.yaml: fsGroup is set, which makes the key files group-readable"
else
	pass "values-good.yaml: no fsGroup, so the key files stay readable by their owner only"
fi
expect_line values-good-digest.yaml deployment.yaml \
	'^          image: "dispatchyard@sha256:0{64}"$' "$here/values-good-digest.yaml"

for f in "$here"/values-bad-*.yaml; do
	name="$(basename "$f")"
	want="$(sed -n 's/^# expect: //p' "$f")"
	if [ -z "$want" ]; then
		fail "$name has no '# expect: ' line"
		continue
	fi
	if out="$(render "$good" "$f" 2>&1)"; then
		fail "$name rendered; want a refusal: $want"
	elif grep -qF -- "$want" <<<"$out"; then
		pass "$name is refused: $want"
	else
		fail "$name is refused, but not with \"$want\": $out"
	fi
done

if [ "$failed" -ne 0 ]; then
	echo "test-render: FAILED"
	exit 1
fi
echo "test-render: all passed"
