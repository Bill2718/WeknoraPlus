# WeknoraPlus 从下载到验证文档权限

下面以全新本地部署为例。完成后，浏览器可访问 WeknoraPlus，并能用两个账号验证同库文档的授权和撤权。

## 1. 准备环境和源码

安装并启动 Docker Engine 或 Docker Desktop，确认 Compose 可用。首次构建需要能下载基础镜像和构建依赖。

```bash
docker version
docker compose version
git clone https://github.com/Bill2718/WeknoraPlus.git
cd WeknoraPlus
```

也可从 GitHub 仓库的 **Code → Download ZIP** 下载，解压后在包含 `docker-compose.yml` 的根目录执行后续命令。若本机已有原版 Compose 部署，使用干净的 Docker 环境，或在原部署目录运行 `docker compose down` 释放同名容器。该命令保留原部署的数据卷。下面用独立的 Compose 项目名创建 WeknoraPlus 的数据卷。

## 2. 配置 PostgreSQL 和文档 ACL

在新目录创建 `.env`。

```bash
cp .env.example .env
```

编辑 `.env`，把表中的现有变量改为示例值，加入文档权限开关。每个变量保留一行。

| 变量 | 示例值 | 用途 |
| --- | --- | --- |
| `DB_DRIVER` | `postgres` | 使用支持文档 ACL 的主数据库 |
| `RETRIEVE_DRIVER` | `postgres` | 使用支持文档 ACL 前置过滤的检索引擎 |
| `AUTO_MIGRATE` | `true` | 启动时应用原生迁移和独立的文档 ACL 迁移 |
| `DOCUMENT_ACL_LOCAL_MANAGEMENT` | `true` | 打开文档权限配置界面及对应 API |
| `FRONTEND_PORT` | `8088` | 本指南使用的浏览器端口 |
| `APP_PORT` | `8080` | 后端宿主机端口，用于检查健康状态 |

保留模板中的本地存储配置即可完成试跑。其他部署场景可参照 [WeKnora 原生配置说明](../website-docs/01-getting-started/04-configuration.md)。

## 3. 构建并启动

继续在仓库根目录执行以下命令，创建 Compose 覆盖文件。它给本地构建的前端、后端和 DocReader 使用独立镜像名，DocReader 的初始化服务也使用同一个镜像。PostgreSQL 和 Redis 使用基础 Compose 文件中的镜像。

```bash
cat > compose.plus.yaml <<'YAML'
services:
  app:
    image: weknora-plus-app:local
    pull_policy: never
  frontend:
    image: weknora-plus-ui:local
    pull_policy: never
  docreader:
    image: weknora-plus-docreader:local
    pull_policy: never
  docreader-auth-init:
    image: weknora-plus-docreader:local
    pull_policy: never
YAML
```

先构建本仓库的前端、后端和 DocReader，再启动。首次构建会下载依赖，耗时取决于 Docker 环境和网络。

```bash
docker compose -p weknora-plus -f docker-compose.yml -f compose.plus.yaml build app frontend docreader
docker compose -p weknora-plus -f docker-compose.yml -f compose.plus.yaml up -d --no-build
docker compose -p weknora-plus -f docker-compose.yml -f compose.plus.yaml ps
curl -fsS http://localhost:8080/health
```

首次启动时，等待 `app` 变为健康。健康接口应返回 `{"status":"ok"}`。确认 `ps` 中的前端、后端和 DocReader 分别使用 `weknora-plus-ui:local`、`weknora-plus-app:local` 和 `weknora-plus-docreader:local`，然后打开 [http://localhost:8088](http://localhost:8088)。如果更改了端口，按 `.env` 中的值访问。

## 4. 登录、配置模型并上传文档

1. 在 Web 界面注册或登录，进入工作空间。首次允许自助注册时，注册者可以使用自己的工作空间。
2. 创建一个文档知识库。在初始化向导中选择或配置一个对话模型和一个向量模型，使用「测试」确认模型连接。已有模型的工作空间可以直接选择。
3. 在同一知识库上传两份内容容易区分的测试文档，例如 `普通文档.md` 和 `受限文档.md`。等两份文档的解析状态都显示完成后继续。
4. 在空间设置的「成员」里邀请第二个账号，让该账号加入当前空间且能读取这个知识库。可用不同浏览器或隐私窗口登录第二个账号，先确认两份文档都能看到。

本地 Ollama 或远程模型的连接方式见 [原生模型配置](../website-docs/03-features/06-models.md)。

## 5. 验证文档级权限

使用有文档管理权限的第一个账号操作：

1. 保持 `普通文档.md` 继承知识库权限。在列表或卡片点击 `受限文档.md` 旁的「继承知识库」，选「仅指定成员」，确认已勾选自己并保存。也可以在上传时设置，一批文件共用一份名单。
2. 用第二个账号刷新列表。普通文档仍可查看。受限文档不出现在列表，直接访问原文或详情也应被拒绝。在新一轮问答中，选择该知识库并用受限文档的独特关键词提问，确认引用和答案未使用该内容。
3. 第一个账号点击「指定成员」，搜索并勾选第二个账号，点击「保存」。用第二个账号刷新，确认两份文档均可打开，受限文档可作为问答引用。
4. 第一个账号取消勾选第二个账号并保存。用第二个账号发起新请求，确认只能访问普通文档。管理员拥有文档管理资格时，读取受限内容也需要文档授权。
5. 第一个账号取消勾选自己，点击「保存」并确认清空名单。如果文档从列表消失，打开「受限文档」，按编号和权限更新时间找到该文档，重新授权后再检查可见性。
6. 勾选两份文档，点击「设置权限」，选择「添加可查看成员」并勾选第二个账号。确认界面显示「1 份将更新，1 份跳过」。点击「查看明细」可核对跳过的是普通文档。点击「确认修改」。若有版本冲突，点击「重试」重新加载失败项，核对后再提交。已保存的文档会保留更改。

修改授权后无需重新上传、解析或生成向量。文档授权只在调用者本来能访问该知识库时生效。

### 验证共享空间成员授权

将知识库共享给另一个空间，选择一个仅通过该共享访问知识库的账号。在已上传文档的「指定成员」或批量「设置权限」中，按用户名或邮箱搜索该账号，勾选并保存。重新打开权限窗口核对名单，用该账号验证受限文档可读。

人员查询接口 `GET /api/v1/extensions/document-acl/subjects` 在 `type=user` 时按文档确定知识库，合并所属空间和有效共享空间的活跃成员。按用户 ID 去重后分页，同一账号只出现一次。未共享空间的成员不会仅因加入该空间而成为候选人。

取消唯一共享后，该账号不再出现在新增候选中，原有个人授权记录保留，账号无法读取文档。恢复共享后，仍有效的个人授权自动生效。如果该账号还可通过另一条共享路径访问知识库，取消其中一条不会影响通过其余路径读取已授权文档。

## 6. 常用检查与停止服务

| 现象 | 检查方式 |
| --- | --- |
| 页面打开但没有文档权限入口 | 用 `ps` 核对两个本地镜像名，检查 `DB_DRIVER=postgres` 和 `DOCUMENT_ACL_LOCAL_MANAGEMENT=true`。修改 `.env` 后，用步骤 3 的 `up` 命令重新创建受影响的容器，并使用具备文档管理资格的账号。 |
| 后端健康检查失败 | 查应用日志，确认 PostgreSQL、Redis 和数据库迁移已经完成。若端口被占用，修改 `.env` 中的宿主机端口并重新启动。 |
| 文档已上传但无法检索 | 检查解析状态和向量模型连接，再检查当前账号的库权限与文档授权。 |
| 构建 DocReader 时连不上 Debian 的 HTTP 软件源 | 通过 `APT_MIRROR=https://deb.debian.org` 使用 HTTPS，重试构建 DocReader。 |
| DocReader 初始化报 `init_token.py` 不存在 | 检查覆盖文件里的 `docreader` 和 `docreader-auth-init` 是否都使用 `weknora-plus-docreader:local`，按步骤 3 重新构建并启动。 |
| 更新源码后界面或行为仍旧 | 再执行步骤 3 的 `build app frontend docreader` 和 `up -d --no-build`，让容器使用新构建的镜像。 |

用 HTTPS 源重试 DocReader 构建的命令如下。完成后重新执行步骤 3 的启动命令。

```bash
APT_MIRROR=https://deb.debian.org docker compose -p weknora-plus -f docker-compose.yml -f compose.plus.yaml build docreader
```

查看日志和停止本项目的命令如下。

```bash
docker compose -p weknora-plus -f docker-compose.yml -f compose.plus.yaml logs --tail=100 app
docker compose -p weknora-plus -f docker-compose.yml -f compose.plus.yaml stop
```

已有原版部署或二开仓库的读者，按[合入与升级指南](merge-upgrade-zh.md)处理代码合并、数据备份、迁移和回退。 [变更记录与已知性能问题](../CHANGELOG.md)
