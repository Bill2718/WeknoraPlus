# WeKnora 企业发行版（WeKnoraPlus）

基于 [Tencent/WeKnora](https://github.com/Tencent/WeKnora) v0.9.1 的企业级权限管理发行版。

> 上游基线：`v0.9.1`（ZIP 内嵌提交 `2bb781eb6a25bc48c0d5b52d1d7ee259d8996a90`）
> 分支：`track/upstream`（纯上游镜像）+ `enterprise/main`（企业版）

## 这是什么

上游 WeKnora 的权限粒度止于知识库级，而 RAG 召回发生在 chunk 级。
启用库内权限后若不实现文档级 ACL，必然越权。本发行版补齐这一层：

- 文档/文件夹级 ACL（7 种动作、显式 deny、继承链）
- 检索正向授权（无权内容不进入重排、提示词、引用）
- 关闭 4 个文件泄露面
- 访问类审计（18 个动作）
- 二期：文件夹实体、用户组、安全预览、版本发布
- 三期：我的权限（密级与外发待业务决策）

## 关键指标

| 指标 | 目标 | 实际 |
|---|---|---|
| 上游文件修改 | ≤ 15 | **2** |
| 上游代码改动 | ≤ 500 行 | **22 行** |
| 企业代码占比 | ≥ 80% | **99.9%** |
| 自动化测试 | — | **202 项全绿** |

## 快速开始

```bash
# 环境
export PATH=/tmp/go-sdk/go/bin:$PATH   # Go 1.27.4
export GOPROXY="https://goproxy.cn,direct"

# 构建企业版
go build -tags enterprise -o weknora ./cmd/server

# 测试
go test -tags enterprise ./packages/enterprise/...

# 侵入预算检查
./scripts/check-invasion.sh
```

启动脚本见 `scripts/start-enterprise-local.sh`。

## 目录结构

```
packages/enterprise/          企业代码（零侵入上游）
  acl/          授权策略（不依赖 Gin）
  seam/         接缝层（装饰器、ScopeInjector、泄露面防护）
  store/        ACL 数据唯一写入口
  audit/        访问类审计
  api/          HTTP 接口
  folders/      二期：文件夹实体树
  groups/       二期：用户组（闭包表）
  preview/      二期：安全预览
  publish/      二期：版本状态机
  migrations/   900001+ 编号段（与上游 000143+ 隔离）

docs/enterprise/              设计与交付文档
scripts/                      侵入预算检查、上游升级、启动脚本
.github/workflows/            CI 门禁（8 个 job）
```

## 架构要点

### 三层隔离

```
上游层（2 文件 / 22 行）
  container.go:152  registerEnterpriseProviders
  container.go:346  具体类型断言 → 接口断言（唯一硬阻塞点）
  container.go:854  enterpriseBootstrap
  router.go:213     mountEnterpriseMiddleware
  router.go:341     mountEnterpriseRoutes
  + 4 个 build-tag 钩子文件（零冲突面）
        ↓
接缝层 packages/enterprise/seam
  dig.Decorate 装饰注册表（覆盖 3 条引擎创建路径）
  AuthorizingEngine（嵌入接口，只覆盖 Retrieve）
  请求级 ScopeHolder（sync.Once）
        ↓
企业层 packages/enterprise
```

### 三态语义

由**聚合计数**判定，不由"排除集是否为空"推断：

| 状态 | 判定 | 行为 |
|---|---|---|
| 全授权 | `visible == total` | 不设置 `KnowledgeIDs`，原样透传 |
| 无可见 | `visible == 0 && total > 0` | **不调用驱动**，直接返回空 |
| 部分可见 | `0 < visible < total` | `params.KnowledgeIDs` = 可见集 |

这是 v3.0 排除法方案缺陷的根治点：排除集为空无法区分"全授权"与"无授权"。

### 关键实现决策

| 决策 | 内容 |
|---|---|
| D-01 | 正向下推取代后置过滤（10 驱动均支持 `KnowledgeIDs` AND 语义） |
| D-02 | 决策点在检索边界，7 个入口结构性覆盖 |
| D-03 | 装饰 Registry 而非 EngineFactory（覆盖 3 条创建路径） |
| D-04 | build tag 双文件钩子（沿用上游 `sandbox_host.go` 模式） |
| D-05 | gorm + 自有版本表执行迁移（不改上游 `migration.go`） |
| D-06 | 企业表一律侧表（`ent_*`），无 `ALTER TABLE` 上游表 |

## 前置验证（VP-1/VP-2/VP-3）

三项验证在写业务代码前完成，结论直接影响架构决策：

| 验证 | 结论 |
|---|---|
| VP-1 驱动语义实测 | AND 语义成立；**空切片 = 全库泄露**（必须 `ScopeModeNone` 短路） |
| VP-2 `dig.Decorate` | 生效；具体类型断言必然失败（必须改上游）；嵌入接口不自动获得另一接口方法 |
| VP-3 10 万文档执行计划 | 相关子查询 270ms（超标）→ **LEFT JOIN 11ms**（快 24 倍） |

## 安全修复记录

| 编号 | 问题 | 后果 | 修复 |
|---|---|---|---|
| DR-01 | 唯一索引不含 `effect` | AC-17 物理上无法表达 | 索引加入 `effect` 列 |
| DR-04 | 继承中断丢弃父级 deny | **断开继承即可绕过父级拒绝** | 完整遍历链收集所有 deny |
| VP-1-C | 空 `KnowledgeIDs` = 全库可见 | 无可见文档时泄露全库 | `ScopeModeNone` 短路 |
| LeakGuard | 钩子传零值 Options | 4 个泄露面不防护，ACL 被旁路 | 显式传 `DefaultLeakGuardConfig()` |

## 文档

| 文档 | 内容 |
|---|---|
| [实施交付报告](docs/enterprise/实施交付报告.md) | 关键指标、架构实现、VP 验证、安全修复、环境补齐、CI 门禁、待完成项 |
| [企业级权限管理升级方案](docs/enterprise/企业级权限管理升级方案.md) | v4.2 设计方案（2776 行） |
| [最小侵入架构设计](docs/enterprise/最小侵入架构设计.md) | 三层隔离、装饰器、侵入预算 |
| [架构实现方案](docs/enterprise/架构实现方案-梁承宇.md) | 6 项实现决策 + 精确 diff |
| [三期场景定义与可验收范围](docs/enterprise/三期场景定义与可验收范围.md) | 35 用户故事 / 37 验收标准 / 26 业务规则边界 |
| [三期业务决策请求](docs/enterprise/三期业务决策请求.md) | 20 个待业务方回答的问题 |

## 已知限制

1. `-tags anydoc` 构建不可用 —— 缺 Rust 静态库（需从上游 Git clone `third_party/anydoc-go`）
2. `TestEmbeddedDocsParseAndLinksResolve` 失败 —— 需上游真实文档（>50 篇），ZIP 包不含
3. AC-11 驱动一致性：源码契约 10/10，运行时验证 1/10（9 个驱动需实例）
4. 三期密级与外发分享待业务决策（见 `docs/enterprise/三期业务决策请求.md`）

## 上游升级

```bash
./scripts/upgrade-upstream.sh v0.9.2 --dry-run   # 预览
./scripts/upgrade-upstream.sh v0.9.2             # 执行
```

目标 ≤2 人日/次，冲突 ≤5 文件。超预算时脚本会提示评估长期 fork。

## 许可

上游 WeKnora 采用其原许可条款。企业代码（`packages/enterprise/`）由本仓库维护。
