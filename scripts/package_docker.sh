#!/bin/sh
# 把当前版本写入安装包的默认值，解压后可直接使用，也可指定 NW_VERSION 升级。
set -eu
cd "$(dirname "$0")/.."
tag=${1:?请提供发布标签}
out=${2:-dist}
printf '%s\n' "$tag" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+$' || { echo '版本号应形如 v0.9.0' >&2; exit 1; }
mkdir -p "$out"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
sed -e "s/^ARG VERSION=.*/ARG VERSION=$tag/" \
    -e '/^ARG SOURCE=/,/^FROM .* AS download$/{ /^FROM .* AS download$/!d; }' \
    -e '/^FROM scratch AS artifacts/,/^FROM .* AS binary$/d' \
    -e 's/--from=binary /--from=download /' Dockerfile > "$work/Dockerfile"
sed "s/NW_VERSION:-dev/NW_VERSION:-$tag/g" compose.yaml > "$work/compose.yaml"
cp Dockerfile.dockerignore "$work/"
cp deploy/docker.md "$work/README.md"
COPYFILE_DISABLE=1 tar -czf "$out/nice-wiki-$tag-docker.tar.gz" -C "$work" Dockerfile Dockerfile.dockerignore compose.yaml README.md
# 单独下载的编排也支持 --build，从本次 Release 取二进制，无需另外下载 Dockerfile。
awk 'FNR == NR { gsub(/[$]/, "$$"); dockerfile = dockerfile "        " $0 "\n"; next }
     /^      context: / { print "      dockerfile_inline: |"; printf "%s", dockerfile; next }
     { print }' "$work/Dockerfile" "$work/compose.yaml" > "$out/compose.yaml"
