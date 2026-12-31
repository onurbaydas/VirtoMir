#!/bin/sh
# Builds the Helm charts of the Kubernetes parts from the manifests people apply by hand, so
# the two cannot drift apart:
#   scripts/build-charts.sh <version> <output dir> [helm]
# Needs helm; the third argument is another way to call it.
set -eu
VERSION=${1:?version}
VERSION=${VERSION#v}
OUT=${2:?output dir}
HELM=${3:-helm}
ROOT=$(cd "$(dirname "$0")/.." && pwd)
mkdir -p "$OUT"
OUT=$(cd "$OUT" && pwd)
TMP="$OUT/.charts"
rm -rf "$TMP"
mkdir -p "$TMP"
cp -r "$ROOT/integrations/charts/virtomir-csi" "$ROOT/integrations/charts/virtomir-operator" "$TMP/"

# manifest <file> <namespace> <image>: the release's namespace and image; no Namespace object.
manifest() {
	awk -v ns="$2" -v image="$3" '
		function flush() { if (doc !~ /\nkind: Namespace\n/) printf "%s", doc; doc = "" }
		/^---$/ { flush(); doc = "---\n"; next }
		{
			sub("namespace: " ns "$", "namespace: {{ .Release.Namespace }}")
			sub("image: ghcr.io/onurbaydas/" image ":latest$", "image: \"{{ .Values.image }}:{{ .Values.tag | default .Chart.AppVersion }}\"")
			doc = doc $0 "\n"
		}
		END { flush() }' "$1"
}
I="$ROOT/integrations"
manifest "$I/virtomir-csi/deploy/virtomir-csi.yaml" virtomir-csi virtomir-csi >"$TMP/virtomir-csi/templates/driver.yaml"
{
	echo '{{- if .Values.cloud.enabled }}'
	manifest "$I/virtomir-csi/deploy/virtomir-cloud.yaml" virtomir-csi virtomir-csi |
		sed 's/^\( *\)# - {name: VIRTOMIR_LB_RANGE.*/\1{{- with .Values.cloud.loadBalancerRange }}\n\1- {name: VIRTOMIR_LB_RANGE, value: {{ . | quote }}}\n\1{{- end }}/'
	echo '{{- end }}'
} >"$TMP/virtomir-csi/templates/cloud.yaml"
manifest "$I/virtomir-operator/config/deploy/operator.yaml" virtomir-system virtomir-operator >"$TMP/virtomir-operator/templates/operator.yaml"
mkdir -p "$TMP/virtomir-operator/crds"
cp "$I/virtomir-operator/config/crd/virtomir.io_crds.yaml" "$TMP/virtomir-operator/crds/"
for c in virtomir-csi virtomir-operator; do
	cp "$I/$c/README.md" "$I/$c/LICENSE" "$TMP/$c/"
	sed -i -E "s/^(version|appVersion): .*/\1: $VERSION/" "$TMP/$c/Chart.yaml"
	if grep -rnE "namespace: virtomir-|:latest" "$TMP/$c/templates"; then
		echo "$c: a namespace or an image was not replaced" >&2
		exit 1
	fi
	(cd "$OUT" && $HELM lint --quiet ".charts/$c" --set virtomir.url=https://hv1:8420,virtomir.token=x &&
		$HELM template x ".charts/$c" --set virtomir.url=https://hv1:8420,virtomir.token=x >/dev/null &&
		$HELM package ".charts/$c")
done
rm -rf "$TMP"
