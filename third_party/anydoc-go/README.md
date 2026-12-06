# third_party/anydoc-go — 占位模块（本地开发用）

## 状态：占位，非上游原始内容

上游 `go.mod` 通过 `replace` 将 `github.com/firecrawl/anydoc/go` 指向本目录：

```
// The anydoc Go bindings are not published yet (firecrawl/anydoc#30 is still
// open), so they are vendored. Drop this replace once upstream tags go/vX.Y.Z.
replace github.com/firecrawl/anydoc/go => ./third_party/anydoc-go
```

本仓库基于上游发布的 **ZIP 源码包**（v0.9.1，提交 `2bb781eb`）建立，
而**上游 ZIP 发布包不含 `third_party/` 目录**（vendored 依赖未随包分发）。

## 为什么需要这个占位

Go 在**模块图加载阶段**会解析 `go.mod` 中所有 `replace` 目标。
目标目录缺失时，即便没有任何包 import 它，`go build ./...` 也会失败：

```
internal/productdocs/library.go:19:2: github.com/firecrawl/anydoc/go@v0.1.8
(replaced by ./third_party/anydoc-go): reading third_party/anydoc-go/go.mod:
no such file or directory
```

注意报错指向 `productdocs/library.go:19`，但该文件与 anydoc **无关**——
这是模块解析失败的误导性报错位置。

## anydoc 是什么

`internal/infrastructure/docparser/anydoc/` 是一个**可选**的文档解析引擎：

| 文件 | build tag | 作用 |
|---|---|---|
| `backend_cgo.go` | `anydoc && cgo` | 链接 Rust 静态库（需 Rust 工具链） |
| `backend_stub.go` | `!anydoc \|\| !cgo` | 桩实现，`Available()` 返回 false |

**默认构建走 stub**，不需要本模块的真实内容。

## 本占位的限制

| 构建场景 | 是否可用 |
|---|---|
| 标准版 `go build ./...` | ✅ 可用 |
| 企业版 `go build -tags enterprise ./...` | ✅ 可用 |
| `go test ./...`（不含 anydoc tag） | ✅ 可用 |
| **`go build -tags anydoc`** | ❌ **不可用**（缺 Rust 静态库与真实绑定） |
| **`go test -tags anydoc ./internal/infrastructure/docparser/anydoc/`** | ❌ **不可用** |

## 恢复完整功能

需要以下任一条件：

1. 从上游 Git 仓库 clone（ZIP 发布包不含此目录）：
   ```bash
   git clone --depth 1 https://github.com/Tencent/WeKnora.git /tmp/weknora-upstream
   cp -r /tmp/weknora-upstream/third_party/anydoc-go/. third_party/anydoc-go/
   ```
2. 或按 `firecrawl/anydoc#30` 的说明自行构建 Rust 静态库
3. 或等上游发布 `go/vX.Y.Z` 标签后，移除 `go.mod` 中的 `replace`

## 与企业版的关系

企业版权限功能**不依赖 anydoc**。本占位仅解除模块解析阻塞，
不影响 ACL、检索授权、审计、预览等任何企业能力。

## 注意

本目录**不属于上游代码**，是本地开发环境补齐项。
执行上游升级（`scripts/upgrade-upstream.sh`）时，若上游 ZIP 同样不含此目录，
需重新应用本占位。

---

## 附：website-docs 同样缺失

`internal/productdocs/library.go:19` 引用 `github.com/Tencent/WeKnora/website-docs`
（同仓库子目录，go.mod 未声明为外部依赖），但 ZIP 发布包同样不含该目录。

影响范围：

| 包 | 依赖 website-docs | 企业版是否需要 |
|---|---|---|
| `internal/productdocs` | 是 | 否 |
| `internal/agent/tools`（product_docs.go） | 是 | 否 |
| `internal/application/service/agent_service.go` | 是 | 否 |

**企业版不依赖**：`go list -tags enterprise -deps ./packages/enterprise/...`
的输出中不含 `productdocs` 或 `website-docs`。

完整验证需从上游 Git 仓库 clone（ZIP 发布包不含这两个目录）。
