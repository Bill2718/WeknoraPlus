# packages/enterprise — 企业发行版

WeKnora 企业级权限管理能力的实现主体。设计目标：**最小侵入上游代码**。

## 结构

| 目录 | 职责 |
|---|---|
| `seam/` | 接缝层：薄适配上游，隔离变更（< 1000 行） |
| `acl/` | 授权策略：Authorize / CompileAuthorizedScope / Revalidate |
| `folders/` | 文件夹实体模型（复用 wiki_folders 范式） |
| `publish/` | 文档版本与发布状态机 |
| `preview/` | 安全预览（服务端渲染 + 会话句柄 + 水印） |
| `audit/` | 访问类审计动作 |
| `migrations/` | 企业迁移脚本（编号段 900001+，与上游隔离） |

## 侵入预算

| 指标 | 上限 | 检查方式 |
|---|---|---|
| 上游文件修改 | 15 个 | `scripts/check-invasion.sh` |
| 上游代码改动 | 500 行 | 同上 |
| 企业代码占比 | ≥ 80% | 同上 |

## 构建

企业代码通过 build tag 隔离：

```bash
# 标准版（不含企业代码）
go build ./...

# 企业版
go build -tags enterprise ./...
```

## 设计文档

- `docs/企业级权限管理升级方案.md`（WK-ENT-ACL-001 v4.2）
- `docs/最小侵入架构设计.md`（WK-ENT-ARCH-002 v1.0）
