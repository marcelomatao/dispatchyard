#!/usr/bin/env bash
# install-tools.sh: download the chart tests' tools, check each against the
# SHA-256 pinned in the chart workflow, and put them on the job's PATH.
#
#   deploy/helm/tests/install-tools.sh helm [kind] [kueue]
#
# helm needs HELM_VERSION and HELM_SHA256; kind needs KIND_VERSION and
# KIND_SHA256; kueue, whose manifests are put beside them as kueue.yaml, needs
# KUEUE_VERSION and KUEUE_SHA256. A file whose checksum differs is removed and the job fails.
set -euo pipefail

dir="${RUNNER_TEMP:?RUNNER_TEMP is not set}/chart-tools"
mkdir -p "$dir"

# fetch downloads $1 to $2 and checks it against the SHA-256 $3.
fetch() {
	curl -fsSL --retry 3 -o "$2" "$1"
	if ! echo "$3  $2" | sha256sum -c -; then
		echo "install-tools: $1 does not have the pinned SHA-256; it has $(sha256sum "$2" | cut -d' ' -f1)" >&2
		rm -f "$2"
		exit 1
	fi
}

for tool in "$@"; do
	case "$tool" in
	helm)
		fetch "https://get.helm.sh/helm-${HELM_VERSION:?}-linux-amd64.tar.gz" \
			"$dir/helm.tar.gz" "${HELM_SHA256:?}"
		tar -xzf "$dir/helm.tar.gz" -C "$dir" --strip-components=1 linux-amd64/helm
		;;
	kind)
		fetch "https://github.com/kubernetes-sigs/kind/releases/download/${KIND_VERSION:?}/kind-linux-amd64" \
			"$dir/kind" "${KIND_SHA256:?}"
		chmod +x "$dir/kind"
		;;
	kueue)
		# No program: the manifests that install Kueue, for kubectl.
		fetch "https://github.com/kubernetes-sigs/kueue/releases/download/${KUEUE_VERSION:?}/manifests.yaml" \
			"$dir/kueue.yaml" "${KUEUE_SHA256:?}"
		;;
	*)
		echo "install-tools: unknown tool $tool" >&2
		exit 2
		;;
	esac
done
echo "$dir" >>"${GITHUB_PATH:?GITHUB_PATH is not set}"
