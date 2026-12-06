# 快速开始

> 本页为本地开发环境占位内容，非上游原始文档。
> 完整文档见 https://weknora.weixin.qq.com/docs

## 安装

占位页面：上游 ZIP 发布包不含 `website-docs/` 目录，
此文件用于满足 `//go:embed` 对非空目录的要求。

## 恢复真实文档

从上游 Git 仓库 clone 后覆盖本目录：

```bash
git clone --depth 1 https://github.com/Tencent/WeKnora.git /tmp/weknora-upstream
cp -r /tmp/weknora-upstream/website-docs/. website-docs/
```
