# WeknoraPlus

简体中文 · [English](README_EN.md) · [日本語](README_JA.md) · [한국어](README_KO.md)

WeknoraPlus 是基于腾讯 WeKnora 的文档级访问控制扩展。团队仍通过 WeKnora 的工作空间、角色和知识库共享管理访问范围。同一个知识库内，可以给不同文档设置不同的读取权限。例如，部门手册可供全体库成员查阅，薪酬文件可在同一库内只授权给指定成员。

## 增加了什么

| 功能 | WeknoraPlus 的改动 |
| --- | --- |
| 文档权限设置 | 在上传确认中勾选成员，或上传后从任务面板、列表和卡片调整权限。可从「受限文档」找回管理入口。批量设置实时统计影响范围，支持单独重试失败项。既有文档默认继承知识库权限。受限文档只对授权主体开放，空授权列表拒绝读取。可信数据源可同步外部 ACL。 |
| 内容读取 | 对文档详情、分块、文件及相关列表和统计应用同一文档权限。文档授权仍以原生知识库访问权限为前提。 |
| 检索和问答 | PostgreSQL 向量、关键词、混合检索在选取 Top-K 之前过滤。问答和工具使用文档时复核权限。更新 ACL 无需重新生成向量。 |
| Agent 与 MCP | Shared Agent 使用实际调用者的文档权限。MCP 使用当前端点的权限。生成中检测到撤权时，相关输出按当前权限处理。 |

[查看完整改动、验证结果和已知限制](CHANGELOG.md)

## 从下载到运行

本地运行需要 Docker Engine 和 Docker Compose。下载本仓库的源码后，使用仓库里的 Dockerfile 构建 **前端、后端和 DocReader**。部署指南给出了独立的本地镜像名，确保网页、后端及文档解析初始化都使用同一份源码。

1. **下载源码。** 用 Git 克隆，或从本页的 **Code → Download ZIP** 下载后解压，再进入仓库根目录。
   ```bash
   git clone https://github.com/Bill2718/WeknoraPlus.git
   cd WeknoraPlus
   ```
2. **配置并启动。** 复制 `.env.example`，启用 PostgreSQL 和文档权限管理，再根据指南构建本地镜像、启动 Compose 并检查健康接口。 [逐步部署指南](docs/quickstart-zh.md)
3. **验证文档权限。** 在同一个知识库上传两份测试文档，用两个拥有库读取权限的账号分别验证授权前、授权后和撤权后的结果。 [授权与撤权操作步骤](docs/quickstart-zh.md#5-验证文档级权限)

[合入已有项目与跟进上游升级](docs/merge-upgrade-zh.md) · [文档目录](docs/README.md) · [上游 WeKnora 项目](https://github.com/Tencent/WeKnora)

本项目基于 [WeKnora 上游提交 `ff44a4e`](https://github.com/Tencent/WeKnora/commit/ff44a4e2e8ac912443ee30cb196edb16863e30a3)，沿用仓库内的 [许可证](LICENSE)和 [第三方声明](THIRD_PARTY_NOTICES.md)。
