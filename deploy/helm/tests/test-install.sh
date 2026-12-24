#!/usr/bin/env bash
# test-install.sh: install the Dispatchyard chart on a throwaway kind cluster
# and check that the broker is ready and refuses what it should.
#
#   IMAGE=dispatchyard:ci BINARY=path/to/dispatchyard TAKEOVER=path/to/takeover \
#   SLACK_PLUGIN=path/to/dispatchyard-slack \
#   KUBERNETES_RUNNER=path/to/dispatchyard-kubernetes-runner \
#   KIND_NODE_IMAGE=kindest/node:...@sha256:... DEX_IMAGE=... POSTGRES_IMAGE=... \
#   deploy/helm/tests/test-install.sh
#
# It needs docker, kind, helm and openssl on the PATH, and makes everything
# else: a CA for the test, Postgres with TLS and Dex in the namespace
# dy-deps, the broker's keys with the binary, then installs the chart into
# the namespace dy, which enforces the restricted Pod Security Standard. It
# checks the health endpoint over TLS, that the board sends people to sign
# in, that an MCP call with no token gets 401, that the machines' port
# refuses a report with no machine certificate, that the broker runs as
# 65532 on a read-only root filesystem, and that the Slack plugin, signed
# here and shipped in an image volume, runs in a container of its own with
# its token, which the broker's container has not, and that the Kubernetes
# runner starts there with the only token of the pod's account; then upgrades, which runs migrate
# again; then upgrades to two brokers and runs the takeover drill
# (tests/takeover), which removes the leader while it grants leases and
# checks in the log that none was granted twice; and uninstalls. Every password and secret is random, made here.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
chart="$here/../dispatchyard"
: "${IMAGE:?}" "${BINARY:?}" "${TAKEOVER:?}" "${SLACK_PLUGIN:?}" "${KUBERNETES_RUNNER:?}" "${KIND_NODE_IMAGE:?}" "${DEX_IMAGE:?}" "${POSTGRES_IMAGE:?}"
cluster=dy-chart
node="$cluster-control-plane"
work="$(mktemp -d)"
issuer=https://dex.dy-deps.svc:5556/dex

k() { docker exec -i "$node" kubectl --kubeconfig /etc/kubernetes/admin.conf "$@"; }
step() { echo "── $* ──"; }

diagnose() {
	step "diagnostics"
	k get all,pvc,networkpolicy,secret,configmap -A -o wide || true
	k get events -A --sort-by=.lastTimestamp | tail -60 || true
	for ns in dy dy-deps; do
		k -n "$ns" describe pods || true
		for p in $(k -n "$ns" get pods -o name 2>/dev/null); do
			echo "── log of $ns/$p ──"
			k -n "$ns" logs --all-containers "$p" --tail 200 || true
		done
	done
}

finish() {
	local code=$?
	[ "$code" -eq 0 ] || diagnose
	kind delete cluster --name "$cluster" >/dev/null 2>&1 || true
	rm -rf "$work"
	exit "$code"
}
trap finish EXIT

step "a CA and certificates for Postgres, Dex and the broker"
openssl ecparam -name prime256v1 -genkey -noout -out "$work/ca.key"
openssl req -x509 -new -key "$work/ca.key" -sha256 -days 1 -subj "/CN=dispatchyard chart test CA" \
	-addext "basicConstraints=critical,CA:TRUE" -addext "keyUsage=critical,keyCertSign" -out "$work/ca.crt"
for pair in postgres:postgres.dy-deps.svc dex:dex.dy-deps.svc broker:dispatchyard.dy.svc agent-as:agent-as.dy-deps.svc; do
	name="${pair%%:*}" host="${pair#*:}"
	openssl ecparam -name prime256v1 -genkey -noout -out "$work/$name.key"
	openssl req -new -key "$work/$name.key" -subj "/CN=$host" -out "$work/$name.csr"
	printf 'subjectAltName=DNS:%s,DNS:%s.cluster.local\nextendedKeyUsage=serverAuth\nkeyUsage=critical,digitalSignature\nbasicConstraints=CA:FALSE\n' \
		"$host" "$host" >"$work/$name.ext"
	openssl x509 -req -in "$work/$name.csr" -CA "$work/ca.crt" -CAkey "$work/ca.key" -CAcreateserial \
		-days 1 -sha256 -extfile "$work/$name.ext" -out "$work/$name.crt" 2>/dev/null
done

step "the operator's keys, made as the README says"
head -c 32 /dev/urandom >"$work/master.key"
head -c 32 /dev/urandom >"$work/answer.key"
"$BINARY" keys checkpoint --out "$work/cp1.key"
"$BINARY" keys machine-ca --trust-domain dy.test --out "$work"
# With no line break at the end: a Secret made from a file keeps it, and
# the client secret and passwords reach the pods as variables, as they are.
for f in client-secret app-password owner-password; do
	openssl rand -hex 24 | tr -d '\n' >"$work/$f"
done
# The binary and the takeover drill run inside the node, in the last stage.
cp "$BINARY" "$work/dispatchyard"
cp "$TAKEOVER" "$work/takeover"
chmod -R a+rX "$work"

step "the Slack plugin and the Kubernetes runner, signed, in an image of their own"
mkdir "$work/plugins"
cp "$SLACK_PLUGIN" "$work/plugins/dispatchyard-slack"
cp "$here/../../../internal/plugins/slack/manifest.json" "$work/plugins/dispatchyard-slack.manifest.json"
"$BINARY" plugins keygen --out "$work/ci.key"
"$BINARY" plugins sign --key "$work/ci.key" "$work/plugins/dispatchyard-slack"
cp "$KUBERNETES_RUNNER" "$work/plugins/dispatchyard-kubernetes-runner"
cp "$here/../../../internal/plugins/kuberunner/manifest.json" "$work/plugins/dispatchyard-kubernetes-runner.manifest.json"
"$BINARY" plugins sign --key "$work/ci.key" "$work/plugins/dispatchyard-kubernetes-runner"
chmod -R a+rX "$work/plugins"
printf 'FROM scratch\nCOPY . /\n' >"$work/plugins.Dockerfile"
docker build --platform linux/amd64 -t dispatchyard-plugins:ci -f "$work/plugins.Dockerfile" "$work/plugins"
cat >"$work/values-plugins.yaml" <<EOF
plugins:
  approvals:
    publishers: [{name: ci, key: "$(cat "$work/ci.pub")"}]
    plugins:
      - name: slack
        publisher: ci
        program: /opt/dispatchyard/plugins/dispatchyard-slack
        grants:
          channel: C0TEST
          token: /etc/dispatchyard/keys/plugin-slack-token
          api: https://slack.example.com/api
          server: slack.example.com:443
      - name: kubernetes
        publisher: ci
        program: /opt/dispatchyard/plugins/dispatchyard-kubernetes-runner
        grants:
          api: https://kubernetes.default.svc
          namespace: steps
          image: registry.example.com/builder:none
          nodes: acme/$node
          step_keys: none
          cluster: kubernetes.default.svc:443
        reads: [/var/run/secrets/kubernetes.io/serviceaccount]
  programs: {image: {reference: "dispatchyard-plugins:ci", pullPolicy: Never}}
  secrets: [{file: slack-token, secretName: dispatchyard-slack, key: token}]
  notifier: slack
  runners: {acme/$node: kubernetes}
  kubernetesRunner: {plugin: kubernetes, serviceAccountName: dispatchyard-runner}
EOF
values=(-f "$here/values-install.yaml" -f "$work/values-plugins.yaml")

step "a kind cluster"
kind create cluster --name "$cluster" --image "$KIND_NODE_IMAGE" --config "$here/kind-config.yaml" --wait 180s
kind load docker-image "$IMAGE" dispatchyard-plugins:ci --name "$cluster"
docker cp "$work/." "$node:/work"

step "Postgres with TLS, and Dex, in dy-deps"
k create namespace dy-deps
k -n dy-deps create secret tls postgres-tls --cert /work/postgres.crt --key /work/postgres.key
k -n dy-deps create secret tls dex-tls --cert /work/dex.crt --key /work/dex.key
# The roles migrate expects: an owner, which owns the schema, and the app role.
k -n dy-deps create secret generic postgres-init --from-literal=init.sql="$(
	printf "CREATE ROLE dispatchyard_owner LOGIN PASSWORD '%s';\n" "$(cat "$work/owner-password")"
	printf "CREATE ROLE dispatchyard_app LOGIN PASSWORD '%s';\n" "$(cat "$work/app-password")"
	printf 'CREATE DATABASE dispatchyard OWNER dispatchyard_owner;\n'
	printf '\\connect dispatchyard\nCREATE SCHEMA dispatchyard AUTHORIZATION dispatchyard_owner;\n'
)"
k -n dy-deps create secret generic dex-config --from-literal=config.yaml="$(
	cat <<EOF
issuer: $issuer
storage: {type: memory}
web:
  https: 0.0.0.0:5556
  tlsCert: /etc/dex/tls/tls.crt
  tlsKey: /etc/dex/tls/tls.key
oauth2: {skipApprovalScreen: true, responseTypes: [code]}
staticClients:
  - id: dispatchyard
    name: Dispatchyard chart test
    secret: $(cat "$work/client-secret")
    redirectURIs: [https://dispatchyard.dy.svc/auth/callback]
connectors:
  - {type: mockCallback, id: mock, name: Test person}
EOF
)"
k apply -f - <<EOF
apiVersion: v1
kind: Pod
metadata: {name: postgres, namespace: dy-deps, labels: {app: postgres}}
spec:
  securityContext: {fsGroup: 70}
  containers:
    - name: postgres
      image: $POSTGRES_IMAGE
      args: [-c, ssl=on, -c, ssl_cert_file=/tls/tls.crt, -c, ssl_key_file=/tls/tls.key]
      env: [{name: POSTGRES_PASSWORD, value: "$(openssl rand -hex 24)"}]
      ports: [{containerPort: 5432}]
      readinessProbe: {exec: {command: [pg_isready, -h, 127.0.0.1, -U, postgres, -d, dispatchyard]}, periodSeconds: 2}
      volumeMounts:
        - {name: tls, mountPath: /tls, readOnly: true}
        - {name: init, mountPath: /docker-entrypoint-initdb.d, readOnly: true}
  volumes:
    - {name: tls, secret: {secretName: postgres-tls, defaultMode: 0440}}
    - {name: init, secret: {secretName: postgres-init}}
---
apiVersion: v1
kind: Service
metadata: {name: postgres, namespace: dy-deps}
spec: {selector: {app: postgres}, ports: [{port: 5432}]}
---
apiVersion: v1
kind: Pod
metadata: {name: dex, namespace: dy-deps, labels: {app: dex}}
spec:
  containers:
    - name: dex
      image: $DEX_IMAGE
      command: [/usr/local/bin/dex, serve, /etc/dex/config/config.yaml]
      ports: [{containerPort: 5556}]
      readinessProbe:
        httpGet: {path: /dex/.well-known/openid-configuration, port: 5556, scheme: HTTPS}
        periodSeconds: 2
      volumeMounts:
        - {name: tls, mountPath: /etc/dex/tls, readOnly: true}
        - {name: config, mountPath: /etc/dex/config, readOnly: true}
  volumes:
    - {name: tls, secret: {secretName: dex-tls}}
    - {name: config, secret: {secretName: dex-config}}
---
apiVersion: v1
kind: Service
metadata: {name: dex, namespace: dy-deps}
spec: {selector: {app: dex}, ports: [{port: 5556}]}
EOF
k -n dy-deps wait --for=condition=Ready pod/postgres pod/dex --timeout=300s

step "the broker's namespace, restricted, and its Secrets"
k create namespace dy
k label namespace dy pod-security.kubernetes.io/enforce=restricted pod-security.kubernetes.io/enforce-version=latest
k -n dy create secret tls dispatchyard-tls --cert /work/broker.crt --key /work/broker.key
k -n dy create secret generic dispatchyard-oidc --from-file=client-secret=/work/client-secret
k -n dy create secret generic dispatchyard-postgres-app --from-file=password=/work/app-password
k -n dy create secret generic dispatchyard-postgres-owner --from-file=password=/work/owner-password
k -n dy create secret generic dispatchyard-test-ca --from-file=ca.crt=/work/ca.crt
k -n dy create configmap dispatchyard-test-ca --from-file=ca.crt=/work/ca.crt
k -n dy create secret generic dispatchyard-keys --from-file=master.key=/work/master.key \
	--from-file=answer.key=/work/answer.key --from-file=cp1.key=/work/cp1.key
k -n dy create secret generic dispatchyard-machine-ca --from-file=machine-ca.crt=/work/machine-ca.crt \
	--from-file=machine-ca.key=/work/machine-ca.key
k -n dy create secret generic dispatchyard-slack --from-literal=token=xoxb-chart-test

step "the steps' namespace, and the account the Kubernetes runner makes jobs there as"
k create namespace steps
k label namespace steps pod-security.kubernetes.io/enforce=restricted
k -n dy create serviceaccount dispatchyard-runner
k apply -f - <<EOF
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: {name: dispatchyard-runner, namespace: steps}
rules:
  - {apiGroups: [batch], resources: [jobs], verbs: [create, delete]}
  - {apiGroups: [""], resources: [pods], verbs: [get, list, delete]}
  - {apiGroups: [""], resources: [pods/log], verbs: [get]}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata: {name: dispatchyard-runner-steps-namespace}
rules:
  - {apiGroups: [""], resources: [namespaces], resourceNames: [steps], verbs: [get]}
EOF
k -n steps create rolebinding dispatchyard-runner --role=dispatchyard-runner --serviceaccount=dy:dispatchyard-runner
k create clusterrolebinding dispatchyard-runner --clusterrole=dispatchyard-runner-steps-namespace \
	--serviceaccount=dy:dispatchyard-runner
# The API server's own address, which the network policy sees once the
# Service's is translated.
api="$(k get endpointslices -n default -l kubernetes.io/service-name=kubernetes -o jsonpath='{.items[0].endpoints[0].addresses[0]}')"
[ -n "$api" ]
cat >"$work/values-egress.yaml" <<EOF
plugins:
  egress:
    to: [{ipBlock: {cidr: $api/32}}]
    ports: [443, 6443]
EOF
values+=(-f "$work/values-egress.yaml")

step "the namespace refuses a pod below the restricted level"
if out="$(k -n dy run pss-probe --image="$IMAGE" --restart=Never --dry-run=server 2>&1)"; then
	echo "a pod with no security context was admitted to dy: $out"
	exit 1
fi
grep -F 'violates PodSecurity "restricted' <<<"$out"

step "the chart refuses to install without TLS or sign-in"
for unset in tls.secretName oidc.issuer oidc.clientSecret.secretName; do
	if out="$(helm install refused "$chart" -n dy "${values[@]}" --set "$unset=" 2>&1)"; then
		echo "the chart installed with $unset unset"
		exit 1
	fi
	grep -F "$unset is not set" <<<"$out"
done

step "helm install"
helm install dispatchyard "$chart" -n dy "${values[@]}" --wait --timeout 5m

stop_forward() { docker exec "$node" pkill -f 'kubectl.* port-forward' || true; }

# check_broker checks the running broker over TLS through a port-forward
# inside the node, whose Host header is the broker's public host.
check_broker() {
	docker exec -d "$node" kubectl --kubeconfig /etc/kubernetes/admin.conf -n dy \
		port-forward svc/dispatchyard 443:443 8444:8444
	local curl=(docker exec "$node" curl -sS --max-time 10 --cacert /work/ca.crt
		--resolve dispatchyard.dy.svc:443:127.0.0.1 --resolve dispatchyard.dy.svc:8444:127.0.0.1)
	local health=""
	for _ in $(seq 1 30); do
		health="$("${curl[@]}" -f https://dispatchyard.dy.svc/v1/health 2>/dev/null)" && break
		sleep 1
	done
	echo "health: $health"
	[ "$health" = '{"status":"STATUS_SERVING"}' ] || { echo "no healthy answer over TLS"; stop_forward; return 1; }

	local board
	board="$("${curl[@]}" -o /dev/null -w '%{http_code} %{redirect_url}' https://dispatchyard.dy.svc/board)"
	echo "board: $board"
	case "$board" in
	"303 https://dispatchyard.dy.svc/auth/login?"*) ;;
	*) echo "the board did not send an unsigned-in person to sign in"; stop_forward; return 1 ;;
	esac

	local mcp
	mcp="$("${curl[@]}" -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' \
		-H 'Accept: application/json, text/event-stream' \
		--data '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}' https://dispatchyard.dy.svc/mcp)"
	echo "mcp without a token: $mcp"
	[ "$mcp" = 401 ] || { echo "an MCP call with no token was not refused with 401"; stop_forward; return 1; }

	# The machines' port answers over TLS with the broker's certificate,
	# and refuses a report from a machine with no certificate of its own.
	local report
	report="$("${curl[@]}" -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' \
		--data '{}' https://dispatchyard.dy.svc:8444/machines/v1/report)"
	echo "machine report without a certificate: $report"
	stop_forward
	case "$report" in
	401 | 403) ;;
	*) echo "the machines' port did not refuse a report with no machine certificate"; return 1 ;;
	esac
}

# check_runtime checks, in the container runtime, that the broker runs as
# 65532 on a read-only root filesystem.
check_runtime() {
	local id spec
	id="$(docker exec "$node" crictl ps --name broker --state Running -q | head -1)"
	spec="$(docker exec "$node" crictl inspect "$id")"
	jq -e '.info.runtimeSpec.process.user.uid == 65532 and .info.runtimeSpec.process.user.gid == 65532' \
		<<<"$spec" >/dev/null || { echo "the broker does not run as 65532:65532"; return 1; }
	jq -e '.info.runtimeSpec.root.readonly == true' <<<"$spec" >/dev/null ||
		{ echo "the broker's root filesystem is writable"; return 1; }
	echo "the broker runs as 65532:65532 on a read-only root filesystem"

	# copy-keys ran as the broker's user and left each key owner-only,
	# with no feature gate on the cluster.
	local pod uid code modes
	pod="$(k -n dy get pods -l app.kubernetes.io/component=server -o jsonpath='{.items[0].metadata.name}')"
	code="$(k -n dy get pod "$pod" -o jsonpath='{.status.initContainerStatuses[?(@.name=="copy-keys")].state.terminated.exitCode}')"
	[ "$code" = 0 ] || { echo "copy-keys did not finish with exit 0 (got '$code')"; return 1; }
	uid="$(k -n dy get pod "$pod" -o jsonpath='{.metadata.uid}')"
	modes="$(docker exec "$node" sh -c "stat -c '%n %a %u' /var/lib/kubelet/pods/$uid/volumes/kubernetes.io~empty-dir/keys/*" |
		awk '{ n = $1; sub(/.*\//, "", n); print n, $2, $3 }' | sort)"
	echo "copied keys: $modes"
	[ "$modes" = "$(printf 'answer.key 400 65532\ncp1.key 400 65532\nmachine-ca.crt 400 65532\nmachine-ca.key 400 65532\nmaster.key 400 65532')" ] ||
		{ echo "the copied keys are not answer.key, cp1.key, machine-ca.crt, machine-ca.key and master.key, mode 400, owned by 65532"; return 1; }

	# The Slack plugin has a container and a user of its own, with its token.
	# The broker, which would not have started without reaching the plugin,
	# has its socket's folder and nothing else of it.
	local plugin mounts
	plugin="$(docker exec "$node" crictl ps --name '^plugin-slack$' --state Running -q | head -1)"
	docker exec "$node" crictl inspect "$plugin" |
		jq -e '.info.runtimeSpec.process.user.uid == 65533 and .info.runtimeSpec.root.readonly == true' >/dev/null ||
		{ echo "the Slack plugin's container does not run as 65533 on a read-only root filesystem"; return 1; }
	modes="$(docker exec "$node" sh -c "stat -c '%n %a %u' /var/lib/kubelet/pods/$uid/volumes/kubernetes.io~empty-dir/plugin-slack-keys/*" |
		awk '{ n = $1; sub(/.*\//, "", n); print n, $2, $3 }')"
	[ "$modes" = "plugin-slack-token 400 65533" ] ||
		{ echo "the Slack plugin's secrets are not its token alone, mode 400, owned by 65533: $modes"; return 1; }
	mounts="$(jq -r '.info.runtimeSpec.mounts[].destination' <<<"$spec" | grep -i plugin | sort | xargs)"
	[ "$mounts" = "/var/run/dispatchyard/plugins/kubernetes /var/run/dispatchyard/plugins/slack" ] ||
		{ echo "the broker's container has more of the plugins than their sockets: $mounts"; return 1; }
	echo "the Slack plugin runs as 65533, with its token, which the broker's container has not"

	# The broker is ready only once the Kubernetes runner has read the steps'
	# namespace as the service account. Its container alone has the token.
	local c at=/var/run/secrets/kubernetes.io/serviceaccount with=
	for c in broker plugin-slack plugin-kubernetes; do
		if docker exec "$node" crictl inspect "$(docker exec "$node" crictl ps --name "^$c\$" --state Running -q | head -1)" |
			jq -e --arg at "$at" 'any(.info.runtimeSpec.mounts[]; .destination == $at)' >/dev/null; then
			with="$with$c "
		fi
	done
	[ "$with" = "plugin-kubernetes " ] ||
		{ echo "the service account's token is in: ${with:-no container}; want the Kubernetes runner's alone"; return 1; }
	echo "the Kubernetes runner started, and its container alone has the service account's token"
}

step "the broker answers over TLS and refuses what it should"
check_broker
check_runtime
if k -n dy get jobs -o name | grep -F migrate; then
	echo "the migrate Job was not deleted after it succeeded"
	exit 1
fi

step "helm upgrade runs migrate again"
helm upgrade dispatchyard "$chart" -n dy "${values[@]}" --set podAnnotations.upgraded=yes \
	--wait --timeout 5m
k -n dy rollout status deploy/dispatchyard --timeout=120s
check_broker
# Each run of the migrate Job made one pod, and its events outlive the Job.
runs="$(k -n dy get events --field-selector involvedObject.kind=Job,involvedObject.name=dispatchyard-migrate,reason=SuccessfulCreate -o name | wc -l)"
echo "migrate Job runs: $runs"
[ "$runs" -ge 2 ] || { echo "the migrate Job did not run on both install and upgrade"; exit 1; }

step "two brokers: the leader removed while it grants, and the standby takes over"
# Inside the node, the Services' names resolve to their cluster addresses,
# and the drill's authorization server listens on the node itself, behind a
# Service of its own with no selector, so the brokers reach it by name.
node_ip="$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$node")"
for svc in dy/dispatchyard dy-deps/dex dy-deps/postgres; do
	ip="$(k -n "${svc%/*}" get svc "${svc#*/}" -o jsonpath='{.spec.clusterIP}')"
	docker exec "$node" sh -c "echo '$ip ${svc#*/}.${svc%/*}.svc' >>/etc/hosts"
done
k apply -f - <<EOF
apiVersion: v1
kind: Service
metadata: {name: agent-as, namespace: dy-deps}
spec: {ports: [{port: 9445, targetPort: 9445}]}
---
apiVersion: discovery.k8s.io/v1
kind: EndpointSlice
metadata:
  name: agent-as
  namespace: dy-deps
  labels: {kubernetes.io/service-name: agent-as}
addressType: IPv4
ports: [{port: 9445, protocol: TCP}]
endpoints: [{addresses: ["$node_ip"]}]
EOF
peers="$(jq -cn --arg cidr "$node_ip/32" '[{ipBlock: {cidr: $cidr}}]')"
issuers="$(jq -cn --arg cidr "$node_ip/32" '[{namespaceSelector: {matchLabels: {"kubernetes.io/metadata.name": "dy-deps"}},
	podSelector: {matchLabels: {app: "dex"}}}, {ipBlock: {cidr: $cidr}}]')"
helm upgrade dispatchyard "$chart" -n dy "${values[@]}" -f "$here/values-install-two.yaml" \
	--set-json "networkPolicy.ingressFrom=$peers" --set-json "machines.ingressFrom=$peers" \
	--set-json "networkPolicy.issuers.to=$issuers" --set-json 'networkPolicy.issuers.ports=[5556,9445]' \
	--wait --timeout 5m
k -n dy rollout status deploy/dispatchyard --timeout=180s
ready="$(k -n dy get deploy dispatchyard -o jsonpath='{.status.readyReplicas}')"
echo "ready brokers: $ready"
[ "$ready" = 2 ] || { echo "two brokers are not ready"; exit 1; }
# The old brokers serve for a moment after the new ones are ready, with the
# old settings, which do not trust the agent the drill signs in as.
for _ in $(seq 1 60); do
	brokers="$(k -n dy get pods -l app.kubernetes.io/component=server -o name | wc -l)"
	[ "$brokers" -gt 2 ] || break
	sleep 1
done
[ "$brokers" = 2 ] || { echo "$brokers brokers are left a minute after the upgrade, want 2"; exit 1; }
docker exec -e PGPASSWORD="$(cat "$work/app-password")" "$node" /work/takeover \
	--postgres 'postgres://dispatchyard_app@postgres.dy-deps.svc:5432/dispatchyard?sslmode=verify-full&sslrootcert=/work/ca.crt'
k -n dy rollout status deploy/dispatchyard --timeout=180s

step "helm uninstall keeps the data volume"
helm uninstall dispatchyard -n dy --wait --timeout 2m
k -n dy get pvc dispatchyard
# The broker stops on SIGTERM, letting running requests finish.
k -n dy wait --for=delete pod -l app.kubernetes.io/instance=dispatchyard --timeout=90s
if k -n dy get pods -o name | grep .; then
	echo "pods are left after uninstall"
	exit 1
fi
echo "test-install: all passed"
