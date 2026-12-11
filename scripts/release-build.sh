#!/usr/bin/env bash
# Build the Linux release binaries of RepoLens for one version.
#
#   scripts/release-build.sh vX.Y.Z
#
# Writes dist/repolens_<version>_linux_{amd64,arm64} and dist/SHA256SUMS,
# then prints the tag and GitHub release commands. It never tags, pushes or
# publishes: running those commands is the maintainer's call.
# DIST_DIR overrides the output directory (default: dist/ in the repository).
set -euo pipefail

usage() {
	echo "usage: $0 vX.Y.Z" >&2
	exit 2
}

[[ $# -eq 1 ]] || usage
V=$1
if [[ ! $V =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
	echo "release-build: version must look like v1.2.3, got: $V" >&2
	exit 2
fi

root=$(git rev-parse --show-toplevel)
cd "$root"

if [[ -n $(git status --porcelain --untracked-files=normal) ]]; then
	echo "release-build: working tree is dirty; commit or stash first" >&2
	git status --short >&2
	exit 1
fi

dist=${DIST_DIR:-$root/dist}
mkdir -p "$dist"
rm -f "$dist"/repolens_"${V}"_linux_* "$dist/SHA256SUMS"

files=()
for arch in amd64 arm64; do
	out="repolens_${V}_linux_${arch}"
	echo "building $out"
	CGO_ENABLED=0 GOOS=linux GOARCH=$arch \
		go build -trimpath -ldflags "-s -w -X main.version=$V" -o "$dist/$out" ./cmd/repolens
	files+=("$out")
done

(cd "$dist" && sha256sum "${files[@]}" >SHA256SUMS)

commit=$(git rev-parse HEAD)
echo
echo "built from $commit into $dist:"
cat "$dist/SHA256SUMS"
echo
echo "Not run. To tag and publish, run these yourself:"
echo
echo "  git tag -a $V -m \"RepoLens $V\" $commit"
echo "  git push origin $V"
printf '  gh release create %s --title "RepoLens %s" --notes-file docs/release-notes-%s.md' "$V" "$V" "$V"
for f in "${files[@]}" SHA256SUMS; do
	printf ' \\\n    %s' "$dist/$f"
done
echo
