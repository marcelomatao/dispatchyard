#!/usr/bin/env bash
# test-render.sh: lint and render the dispatchyard-node chart with helm
# alone. Good values render, with the node agent's flags; each bad value
# set fails with its message. It needs helm and no cluster.
#
#   deploy/helm/node-tests/test-render.sh   (HELM names the helm binary; default: helm)
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
chart="$here/../dispatchyard-node"
helm="${HELM:-helm}"
failed=0
good=(--set broker.address=https://dy.example.com:8444 --set joinCodes.secretName=codes --set stepsNamespace=steps)

pass() { echo "ok   $*"; }
fail() { echo "FAIL $*"; failed=1; }

"$helm" lint "$chart" "${good[@]}" >/dev/null && pass "lint" || fail "lint"

out="$("$helm" template t "$chart" --namespace dy-nodes "${good[@]}" --set broker.caConfigMap.name=brokers-ca)"
for want in "kind: DaemonSet" "--kubernetes-pods" "/etc/dispatchyard/join-codes/\$(NODE_NAME)" "--once" \
	"automountServiceAccountToken: false" "allowPrivilegeEscalation: false" "readOnlyRootFilesystem: true" \
	"path: \"/sys/fs/cgroup/kubepods.slice\"" "--broker-ca" "operator: Exists" \
	"priorityClassName: \"system-node-critical\"" "- --steps-namespace" "kind: RoleBinding" "namespace: \"steps\"" \
	"{apiGroups: [\"\"], resources: [pods], verbs: [list]}" "/var/run/secrets/kubernetes.io/serviceaccount"; do
	if grep -qF -- "$want" <<<"$out"; then pass "renders $want"; else fail "does not render $want"; fi
done
if grep -qE "audience:|--token-file" <<<"$out"; then
	fail "join codes render a token to join with"
else
	pass "join codes render no token to join with"
fi

tokens="$("$helm" template t "$chart" --namespace dy-nodes --set broker.address=https://dy.example.com:8444 \
	--set nodeTokens.audience=dispatchyard --set stepsNamespace=steps)"
for want in "kind: ServiceAccount" "serviceAccountName: t-dispatchyard-node" "--token-file" \
	"- /var/run/secrets/dispatchyard/token" "audience: \"dispatchyard\"" "expirationSeconds: 600" \
	"automountServiceAccountToken: false"; do
	if grep -qF -- "$want" <<<"$tokens"; then pass "tokens render $want"; else fail "tokens do not render $want"; fi
done
if grep -qE "join-codes|--code-file|NODE_NAME" <<<"$tokens"; then
	fail "tokens render join codes"
else
	pass "tokens render no join codes"
fi
if grep -q "privileged: true" <<<"$out"; then fail "a container is privileged"; else pass "no container is privileged"; fi
if grep -qE 'path: "?/"?$' <<<"$out"; then fail "the node's root is mounted"; else pass "the node's root is not mounted"; fi

bad() {
	local name="$1" want="$2"
	shift 2
	local msg
	if msg="$("$helm" template t "$chart" "$@" 2>&1)"; then
		fail "$name rendered"
	elif grep -qF -- "$want" <<<"$msg"; then
		pass "$name refused"
	else
		fail "$name refused without \"$want\": $msg"
	fi
}
bad "the defaults" "broker.address must be"
bad "an http broker" "broker.address must be" --set broker.address=http://dy.example.com:8444 --set joinCodes.secretName=c
bad "a broker with no port" "broker.address must be" --set broker.address=https://dy.example.com --set joinCodes.secretName=c
bad "no way to join" "set nodeTokens.audience," --set broker.address=https://dy.example.com:8444
bad "two ways to join" "not both" "${good[@]}" --set nodeTokens.audience=dispatchyard
bad "a relative pods cgroup" "podsCgroup must" "${good[@]}" --set podsCgroup=kubepods
bad "no steps' namespace" "stepsNamespace must" "${good[@]}" --set stepsNamespace=
bad "a path for the steps' namespace" "stepsNamespace must" "${good[@]}" --set stepsNamespace=../steps
bad "an unknown value" "additional properties" "${good[@]}" --set nonsense=1

exit "$failed"
