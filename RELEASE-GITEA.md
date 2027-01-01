# 发版

在[个人 Gitea](https://gitea.anylocate.cc/Uniseem/nice-wiki/actions) 选择 `main`，设置 `release_tag` 为本次版本标签。本仓库的发版工作流需要手动触发。先核对两端的 main 与标签指向同一提交，普通推送和推送标签都不会构建发布附件。

## macOS

按同一版本运行 python3 scripts/build_single.py --goos darwin --goarch arm64 --output nice-wiki-$TAG-darwin-arm64，另用 amd64 构建 Intel 版。把两个文件放在本地待发布目录。打包、签名和公证均由维护者在自己的 Mac 上完成。

## 下载和发布

从同一条成功的 Gitea 流水线下载 `linux`、`image-wiki` 的作业归档。只取各归档中 `release-files/` 目录内的文件，核对版本、提交和架构。加入本机生成的 macOS 成品。将成品原样上传到同一标签的 GitHub Release 草稿，检查校验值后再发布。GitHub Actions 不构建发布包。

## 容器镜像

- ghcr.io/uniseem/nice-wiki（linux/amd64,linux/arm64）。可用 IMAGE_OVERRIDE_WIKI 指定有权限的目标。

## 构建条件

- 默认生成 OCI 归档。需要推送时，在个人 Gitea 设置 Actions Secrets 中的 GHCR_USER 和 GHCR_TOKEN，将令牌设为掩码，发版流水线传 push_images=1。

使用 Release 工作流。核对归档内的 commit、tag 和 sha256 后解开 bundle.tar.gz，发版产物保留 14 天。仅在明确授权时填写推送开关或手动发布作业名。
