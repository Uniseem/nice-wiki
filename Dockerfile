# 仓库默认编译当前源码，安装包下载对应版本，发版任务直接使用已构建的发布文件。
ARG VERSION=dev
ARG SOURCE=source

FROM --platform=$BUILDPLATFORM golang:1.26-bookworm AS go
FROM --platform=$BUILDPLATFORM node:24-bookworm AS source
COPY --from=go /usr/local/go /usr/local/go
ENV PATH=/usr/local/go/bin:$PATH
WORKDIR /src
COPY package.json pnpm-lock.yaml ./
RUN corepack enable && pnpm install --frozen-lockfile
COPY . .
ARG TARGETARCH
RUN --mount=type=cache,target=/root/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    python3 scripts/build_single.py --goos linux --goarch "$TARGETARCH" --output /nice-wiki

FROM --platform=$BUILDPLATFORM alpine:3.23 AS download
ARG VERSION
ARG TARGETARCH
WORKDIR /release
RUN set -eu; \
    file="nice-wiki-${VERSION}-linux-${TARGETARCH}"; \
    url="https://github.com/Uniseem/nice-wiki/releases/download/${VERSION}"; \
    wget -q "$url/SHA256SUMS"; \
    wget -q "$url/$file"; \
    awk -v name="$file" '$2 == name {print}' SHA256SUMS > checksum; \
    test -s checksum; \
    sha256sum -c checksum; \
    mv "$file" /nice-wiki

FROM scratch AS artifacts
ARG VERSION
ARG TARGETARCH
COPY nice-wiki-${VERSION}-linux-${TARGETARCH} /nice-wiki

FROM ${SOURCE} AS binary

FROM alpine:3.23
ARG VERSION
LABEL org.opencontainers.image.source="https://github.com/Uniseem/nice-wiki" \
      org.opencontainers.image.version="$VERSION" \
      org.opencontainers.image.licenses="AGPL-3.0-only"
COPY --from=binary --chmod=0755 /nice-wiki /usr/local/bin/nice-wiki
ENV TZ=Asia/Shanghai
USER 10001:10001
WORKDIR /data
VOLUME ["/data"]
EXPOSE 8080
HEALTHCHECK --interval=10s --timeout=5s --start-period=10s --retries=3 \
    CMD ["wget", "-q", "-T", "3", "-O", "/dev/null", "http://127.0.0.1:8080/readyz"]
ENTRYPOINT ["/usr/local/bin/nice-wiki", "--listen", "0.0.0.0:8080", "--data-dir", "/data"]
