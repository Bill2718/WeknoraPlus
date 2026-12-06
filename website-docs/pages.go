// Package website-docs 承载 WeKnora 官方文档站点（VitePress）的 Markdown 源文件，
// 并通过 embed 暴露给主程序，用于进程内文档检索（internal/productdocs）。
//
// 本文件是 **本地开发环境补齐的占位实现**，非上游原始内容。
// 详见同目录 README.md。
package websitedocs

import "embed"

// Pages 是文档站点全部 Markdown 页面的只读文件系统。
//
// 目录结构对应 internal/productdocs.Categories：
//
//	01-getting-started/  快速开始
//	02-architecture/     架构
//	03-features/         功能模块
//	04-api/              API 参考
//	05-clients/          客户端
//	06-development/      开发指南
//	07-releases/         版本发布
//
// 消费方（internal/productdocs）通过 fs.Glob(fsys, cat.Dir+"/*.md")
// 按分类枚举页面，因此 embed 模式必须覆盖全部二级目录。
//
//go:embed all:01-getting-started all:02-architecture all:03-features all:04-api all:05-clients all:06-development all:07-releases
var Pages embed.FS
