#!/bin/sh
# Run from a clean checkout of the release tag. Keep output outside the checkout.
set -eu

out=${1:?usage: scripts/build-release.sh OUTPUT_DIRECTORY}
version=${2:?usage: scripts/build-release.sh OUTPUT_DIRECTORY TAG}
revision=$(git rev-parse HEAD)
test "$(git rev-parse "$version^{commit}")" = "$revision"
# Files git ignores would still be built into cairn.
go test -count=1 -run '^TestPluginAssetsMatchGitTracked$' .

mkdir -p "$out"
out=$(cd "$out" && pwd -P)
stage=$(mktemp -d)
trap 'rm -rf "$stage"' 0
trap 'exit 1' HUP INT TERM

for arch in amd64 arm64; do
    for binary in cairn cairn-lifecycle cairn-stage-lifecycle cairn-codex-launch cairn-campaign-launch cairn-term-launch; do
        file=$stage/$binary
        CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -buildvcs=true -trimpath -o "$file" "./cmd/$binary"
        go version -m "$file" | awk -v tag="$version" -v revision="$revision" '
            $1 == "mod" && $3 == tag { tagged = 1 }
            $1 == "build" && $2 == "vcs.revision=" revision { matching = 1 }
            $1 == "build" && $2 == "vcs.modified=false" { clean = 1 }
            END { exit !(tagged && matching && clean) }
        ' || { echo "Unexpected build identity for $binary (linux/$arch)" >&2; exit 1; }
    done
    semantic_member=
    if [ "$arch" = amd64 ]; then
        python3 -I -B scripts/build-curl-semantic.py "$stage/semantic"
        semantic_member=semantic
    fi
    tar -czf "$out/cairn-linux-$arch.tar.gz" LICENSE -C "$stage" \
        cairn cairn-lifecycle cairn-stage-lifecycle cairn-codex-launch cairn-campaign-launch cairn-term-launch \
        ${semantic_member:+"$semantic_member"}
done

cp install.sh "$out/install.sh"
(
    cd "$out"
    sha256sum cairn-linux-amd64.tar.gz cairn-linux-arm64.tar.gz install.sh > SHA256SUMS
)
