# 发版

在[个人 GitLab](https://gitlab.anylocate.cc/anylocate/nice-wiki/-/pipelines/new) 选择 `main`，设置 `RELEASE_TAG` 为本次版本标签。推送受保护的版本标签也会启动发版。使用同一提交构建。日常推送不发版。

## macOS

按同一版本运行 python3 scripts/build_single.py --goos darwin --goarch arm64 --output nice-wiki-$TAG-darwin-arm64，另用 amd64 构建 Intel 版。把两个文件放在本地待发布目录。打包、签名和公证均由维护者在自己的 Mac 上完成。

## 下载和发布

从同一条成功的 GitLab 流水线下载 `linux`、`image-wiki` 的作业归档。只取各归档中 `release-files/` 目录内的文件，核对版本、提交和架构。加入本机生成的 macOS 成品。将成品原样上传到同一标签的 GitHub Release 草稿，检查校验值后再发布。GitHub Actions 不构建发布包。

## 容器镜像

- ghcr.io/uniseem/nice-wiki（linux/amd64,linux/arm64）。可用 IMAGE_OVERRIDE_WIKI 指定有权限的目标。

## 构建条件

- 默认生成 OCI 归档。需要推送时，在个人 GitLab 设置受保护的 GHCR_USER 和 GHCR_TOKEN，将令牌设为掩码，发版流水线传 PUSH_IMAGES=1。
- 归档较大时，作业把成品按 48 MiB 分片保存到本项目 Generic Packages 的 ci-delivery/<作业 ID>。下载作业归档中的 parts.sha256，按序下载并校验各分片，连接后解开 tar.gz。小文件直接保留在作业归档里。
