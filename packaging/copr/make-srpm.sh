#!/bin/sh
# Builds the source RPM that Fedora Copr compiles (onurbaydas/virtomir).
#   packaging/copr/make-srpm.sh [outdir]   → <outdir>/virtomir-<version>-1.src.rpm
# The version follows scripts/build-rpm.sh: a tag gives 1.2.3, a later commit on main 1.2.3^5.gabc1234.
# Copr runs it through .copr/Makefile on every push to main and every v* tag.
set -eu

ROOT=$(cd "$(dirname "$0")/../.." && pwd)
OUT=${1:-$ROOT/out}
cd "$ROOT"
VERSION=$(git describe --tags --match 'v[0-9]*' --always 2>/dev/null | sed -E 's/^v//; s/-([0-9]+)-(g[0-9a-f]+)$/^\1.\2/; s/-/~/g')
TOP=$(mktemp -d)
trap 'rm -rf "$TOP"' EXIT
mkdir -p "$TOP/SOURCES" "$TOP/SPECS" "$OUT"

git archive --format=tar.gz --prefix="virtomir-$VERSION/" -o "$TOP/SOURCES/virtomir-$VERSION.tar.gz" HEAD
sed -e "s/@VERSION@/$VERSION/" -e '/^@SETUP@$/{r packaging/setup.sh' -e 'd}' packaging/copr/virtomir.spec.in >"$TOP/SPECS/virtomir.spec"
rpmbuild --quiet -bs --define "_topdir $TOP" --define "_srcrpmdir $OUT" "$TOP/SPECS/virtomir.spec"
ls "$OUT"/virtomir-*.src.rpm
