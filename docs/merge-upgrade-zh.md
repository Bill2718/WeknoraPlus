# 合入已有 WeKnora 项目与跟进上游升级

已有二开项目可以单独合入 WeknoraPlus 的文档级 ACL。ACL 代码和本仓库的首页文档使用独立提交，方便接入方保留自己的说明、配置和开发历史。

| 用途 | 固定版本 |
| --- | --- |
| WeknoraPlus 使用的 WeKnora 原版基线 | [`10f8f98`](https://github.com/Tencent/WeKnora/commit/10f8f980428ba2b07129a1f194ad2997435d289d) |
| 完整 ACL 集成版本 | [`162b284`](https://github.com/Bill2718/WeknoraPlus/commit/162b2849c92183843c99a8449f6c384eb5f8d0db) |

## 1. 合入已有二开仓库

### 已经使用 Git 管理二开代码

在自己的仓库根目录执行。先用 `git status --short` 检查改动，将准备保留的个性化修改提交后，再从当前分支建立备份引用和集成分支。

```bash
git status --short
git branch backup/pre-weknoraplus
git switch -c integrate/weknora-plus-acl

acl_base=10f8f980428ba2b07129a1f194ad2997435d289d
acl_commit=162b2849c92183843c99a8449f6c384eb5f8d0db

git fetch --no-tags https://github.com/Bill2718/WeknoraPlus.git refs/heads/codex/plus-acl6813-sync
git merge-base --is-ancestor "$acl_base" HEAD
```

- 基线检查通过，说明当前分支包含锁定的上游基线。继续执行下面的 ACL 合入命令。若当前分支已经更靠前，按第 2 节检查相关接入点并验证。
- 基线检查未通过，先运行 `git merge-base HEAD "$acl_base"`。如果有共同祖先，先在集成分支执行 `git merge --no-edit "$acl_base"`，保留个人提交并合入该基线。若合并冲突，解决后提交；需要退出时用 `git merge --abort`。
- 如果没有共同祖先，先确认是否为浅克隆，必要时补齐历史。历史确实独立的仓库可采用下一节的补丁方式。

执行以下命令合入 ACL。该版本包含多笔相互依赖的提交，只取最后一笔会漏掉前面的权限实现。已有相同 ACL 提交的分支可直接进入验证。

```bash
git merge --no-ff --no-edit "$acl_commit"
git log -1 --oneline
git diff --check HEAD^ HEAD
git diff --stat HEAD^ HEAD
```

若有冲突，结合自己的改动确认哪些调用需要文档权限检查。逐个处理文件，用 `git add` 标记，然后 `git merge --continue`。若要回到合并前的状态，运行 `git merge --abort`。验证通过后，再用团队既有的评审流程合入开发主线。

### 只有下载的源码目录，或使用独立 Git 历史

先备份当前目录，并在副本上操作。从 WeknoraPlus 仓库导出完整 ACL 差异：

```bash
git clone https://github.com/Bill2718/WeknoraPlus.git WeknoraPlus-source
git -C WeknoraPlus-source diff --binary \
  10f8f980428ba2b07129a1f194ad2997435d289d \
  162b2849c92183843c99a8449f6c384eb5f8d0db > weknora-plus-acl.patch
```

进入自己项目的**副本根目录**，下面的补丁路径换成实际绝对路径。检查成功再应用。检查失败时，以原来使用的 WeKnora 版本建立 Git 基线，按上一节合并，或逐个适配冲突接入点。

```bash
git apply --check /path/to/weknora-plus-acl.patch
git apply /path/to/weknora-plus-acl.patch
```

## 2. 已经接入 ACL，继续升级 WeKnora

从包含**个性化改动和 ACL** 的当前分支建立升级分支。多次升级时，可在分支名中加上目标版本。在交付前选定官方版本标签或明确的提交哈希。以下先从官方 `main` 获取一个待检查的版本，再把它解析成固定提交；采用发布标签时，将 `refs/heads/main` 换成已选定的 `refs/tags/<版本标签>`。

```bash
git status --short
git branch backup/pre-weknora-upgrade
git switch -c upgrade/weknora-upstream

git fetch --no-tags https://github.com/Tencent/WeKnora.git refs/heads/main
upstream_revision=$(git rev-parse 'FETCH_HEAD^{commit}')
git show -s --oneline "$upstream_revision"
git merge --no-ff --no-commit "$upstream_revision"
```

1. 查看 `git status` 和 `git diff --cached --stat`。保留团队已有的改动。若上游重构了文档读取、检索或 Agent 调用，就在新入口复用文档权限判定。
2. 重点核对原生库权限与文档权限取交集、PostgreSQL 检索在 Top-K 前过滤、共享 Agent 和 MCP 使用实际调用者、迁移目录被打包，以及权限界面仍能读取和保存策略。如果新的官方版本也加入文档 ACL，先对照策略语义、数据模型与迁移方案。
3. 用 `git diff --cached --check` 检查改动，完成下一节的验证后用 `git commit` 记录升级。若需要退出本次合并，用 `git merge --abort`。这条路线会保留已有的 ACL 提交历史。

也可以在新的官方版本上建立**全新**集成分支，移植团队改动并按第 1 节应用一次 ACL。跟进 WeknoraPlus 后续更新时，按第 1 节合入新的完整 ACL 版本，并记录新基线和提交号，便于后续追踪。

## 3. 构建、迁移与回退

1. **备份并留存当前版本。** 保存上线版本的源码提交和镜像、PostgreSQL 数据库、文件存储及部署配置和密钥。先在隔离环境恢复备份，再验证升级。Git 分支只保留代码历史。
2. **构建同一提交的应用镜像。** 从升级分支构建前端、后端和 DocReader，让初始化服务使用同一个 DocReader 镜像。环境可参照[逐步部署指南](quickstart-zh.md#3-构建并启动)。现有自定义 Compose 文件需继续挂载正确的 PostgreSQL 数据和文件存储。需要配置授权时，保持 `DB_DRIVER=postgres`、`RETRIEVE_DRIVER=postgres` 和 `DOCUMENT_ACL_LOCAL_MANAGEMENT=true`。
3. **核对迁移。** 新版本先执行 WeKnora 的原生迁移，再处理 `extensions/document-acl/migrations/`。已应用的脚本受版本和校验和检查，后续变更应新增迁移文件。当前 ACL 版本记录为 1–4。使用 `AUTO_MIGRATE=false` 时，应用启动前要求迁移已经完成。可在 PostgreSQL 用 `SELECT version FROM acl_schema_migrations ORDER BY version;` 核对。
4. **只验证受影响的 ACL。** 确认普通文档仍可用，受限文档在授权前、授权后和撤权后表现正确。至少贯通列表、详情、分块、文件及向量、关键词、混合检索。若使用 Shared Agent 或 MCP，再核对实际调用者。已有解析、模型等原生行为沿用上游测试；如升级涉及这些入口的 ACL 接入，只补对应的定向检查。
5. **回退时让应用和数据匹配。** 已写入 ACL 的数据库和文件，应由能执行文档 ACL 且兼容当前迁移版本的应用访问。若必须回到首次启用 ACL 前的原版，应先在隔离环境恢复启用前的数据库和文件备份，核对回退会丢失哪些上线后的写入，再切流量。

## 4. ACL 文件在哪里

| 路径 | 作用 |
| --- | --- |
| [`internal/documentacl/`](../internal/documentacl/) | ACL 判定、授权数据、检索条件、迁移执行及对原生服务的适配 |
| [`extensions/document-acl/migrations/`](../extensions/document-acl/migrations/) | 独立 PostgreSQL 迁移，随应用镜像打包 |
| [`frontend/src/extensions/document-acl/`](../frontend/src/extensions/document-acl/) | 文档权限状态、设置面板和管理接口 |
| 原生路由、读取、检索、问答和 Agent 调用点 | 把 ACL 接到实际请求和内容输出上，完整接入由 ACL 集成版本交付 |

扩展实现集中在上述目录，接口接入留在 WeKnora 的原生调用位置。合入时以完整 ACL 集成版本或它导出的补丁为单位。

## 5. 已验证的合入示例

2026-12-12 从上表中的基线导出完整 ACL 差异并在独立 Git 索引中应用，生成的文件树与 ACL 集成版本一致。安装 Go 和 Docker 后，可运行 `bash scripts/test-document-acl.sh`，脚本会在临时数据库中验证迁移、授权和检索。

以下为 2026-12-09 首版单提交的历史验证记录。当前版本请使用第 1 节的合并命令。

- 与锁定基线相同的二开分支用 cherry-pick 合入后，自己的 README 和配置原样保留。上一个上游提交的二开分支也通过先合入基线、再合入 ACL 的流程。
- 无 Git 历史的源码副本应用导出的 ACL 补丁后，保留了自己的 README 改动。
- 已带 ACL 的二开分支与当日官方 `main` 合并时，隔离样例未发生冲突，ACL 策略和两组问答权限定向测试通过。这个结果对应当次代码，迁移和上线验证按第 3 节针对各自环境执行。 [验证使用的上游提交](https://github.com/Tencent/WeKnora/commit/3e7749a8d9082336adf0e532393f3f806937426f)

[新部署指南](quickstart-zh.md) · [改动、测试和已知性能问题](../CHANGELOG.md)
