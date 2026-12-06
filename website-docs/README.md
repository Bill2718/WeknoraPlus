# website-docs — 占位内容（本地开发用）

## 状态：占位，非上游原始内容

本仓库基于上游发布的 **ZIP 源码包**（v0.9.1，提交 `2bb781eb`）建立。
上游 ZIP 发布包**不含 `website-docs/` 目录**（文档站点源码未随包分发），
而 `internal/productdocs/library.go:19` 通过同 module 子包引用它：

```go
websitedocs "github.com/Tencent/WeKnora/website-docs"
...
defaultOnce.Do(func() { defaultLib, defaultErr = Load(websitedocs.Pages) })
```

## 本目录提供什么

| 文件 | 作用 |
|---|---|
| `pages.go` | 导出 `Pages embed.FS`，供 `internal/productdocs` 加载 |
| `01-*/` ~ `07-*/index.md` | 7 个分类的占位页面（满足 `//go:embed` 非空目录要求） |
| `.vitepress/config.mts` | 站点 sidebar 配置（与 `productdocs.Categories` 一致） |

**注意**：`website-docs` 是**主 module 的普通子目录**，没有自己的 `go.mod`。
上游主 `go.mod` 未声明它为外部依赖，也没有 `replace`。

## 验证状态

| 项 | 状态 |
|---|---|
| `go build ./...`（标准版全仓库） | ✅ 通过 |
| `go build -tags enterprise ./...` | ✅ 通过 |
| `TestCategoriesMatchTheSiteAndTheEmbed` | ✅ 通过（sidebar 与 Categories 一致） |
| **`TestEmbeddedDocsParseAndLinksResolve`** | ❌ **失败**：`"7" is not greater than "50"` |

### 为什么最后一个测试必然失败

```go
require.Greater(t, len(lib.Docs("")), 50)
```

该测试断言**上游真实文档**数量 > 50 且所有内部链接可解析。
占位内容只有 7 个页面，**无法满足**。

这不是代码缺陷，而是内容缺失。要通过必须恢复真实文档。

## 恢复真实文档

```bash
git clone --depth 1 https://github.com/Tencent/WeKnora.git /tmp/weknora-upstream
cp -r /tmp/weknora-upstream/website-docs/. website-docs/
```

或参考在线文档 <https://weknora.weixin.qq.com/docs>。

## 与企业版的关系

**企业版权限功能不依赖 website-docs**：

```
go list -tags enterprise -deps ./packages/enterprise/... | grep website-docs  →  0
```

`internal/productdocs` 是「产品文档检索」功能（供 Agent 工具查询官方文档），
与 ACL、检索授权、审计、预览等企业能力无关。

## 注意

本目录**不属于上游代码**，是本地开发环境补齐项，不占用侵入预算
（`scripts/check-invasion.sh` 的上游路径统计不含 `website-docs/`）。

执行上游升级（`scripts/upgrade-upstream.sh`）时，若上游 ZIP 同样不含此目录，
需重新应用本占位。
