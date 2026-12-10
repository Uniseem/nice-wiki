# nice-wiki 主题市场

每个主题由作者在自己的 GitHub 仓库维护。市场保存索引条目，并通过静态站点提供已校验的主题包。

## 提交主题

1. 在主题仓库填写 `theme.json` 和许可证。执行 `nice-wiki --pack-theme . --theme-output ./theme.zip`。
2. 在作者仓库创建与清单一致的发布标签，例如 `v1.2.0`，上传 `theme.zip`。
3. 向市场提交 PR，添加或更新 `entries/<主题 ID>.json`。把打包输出的摘要填到 `digest`。下面的记录是格式示例。

```json
{
  "repository": "example-owner/example-theme",
  "version": "1.2.0",
  "asset": "theme.zip",
  "digest": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
  "publishedAt": "2026-01-01T00:00:00Z"
}
```

更新主题时使用新版本号。维护者用 PR 审核仓库归属、许可、预览和可读性，主题所有权变更需单独确认。PR 检查下载对应 GitHub Release 附件，核对主题 ID、版本、内容摘要和格式。

## 发布静态目录

```sh
nice-wiki --build-theme-market ./entries --theme-output ./public
```

构建输出包含 `market.json`、`packages/` 和可选的 `previews/`。用静态站点托管 `public/`，在 Wiki 后台「外观市场」填写完整的索引地址，例如 `https://example.com/themes/market.json`。Wiki 从市场安装时保存本地副本，已安装的主题继续随实例运行。

本仓库的工作流在 PR 上验证目录，在合入 main 后发布到 GitHub Pages。先将 Pages 来源设为 GitHub Actions，并登记变量 `NICE_WIKI_BINARY_URL` 和 `NICE_WIKI_BINARY_SHA256`，指向支持主题市场命令的 Linux amd64 单文件和校验值。

[GitHub Pages 工作流文档](https://docs.github.com/en/pages/getting-started-with-github-pages/configuring-a-publishing-source-for-your-github-pages-site)
