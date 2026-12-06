# WeKnora Document ACL Extension

WeKnoraPlus 为 [WeKnora](https://github.com/Tencent/WeKnora) 开发文档级访问控制扩展。V1 采用 Extension + Thin Hooks，以原生权限与文档 ACL 的交集限制访问。

> W00 本地 PoC 已完成，正在开发 ACL 数据基础；迁移、仓储和判定代码尚未接入应用，文档权限和检索过滤尚不可用。

## 文档

- [产品与技术设计定稿](docs/document-acl-v1-spec.txt)
- [W00 验证记录](docs/w00/README.md) · [本地技术验证结论](docs/w00/decision.md)
- [开发约定](docs/development.md)
- [源码装配](docs/assembly.md)
- [ACL 数据结构](docs/database.md)
- [实施与验收顺序](docs/implementation-plan.md)
- [官方扩展点](upstream/WeKnora/website-docs/06-development/03-extension-points.md)

## 上游源码

```bash
git submodule update --init --recursive
```

`upstream.lock` 和 Git submodule 固定官方 main 的完整提交。源码的 `VERSION` 不等同于该提交是对应 release。

可使用 Docker 和 Python 3 复现目前的 W00 实验（首次运行需要下载镜像和 Go 依赖）：

```bash
./scripts/w00-check.sh
```

脚本验证源码版本和干净状态，在临时 PostgreSQL 容器中运行实验，构建上游服务并执行选定测试；完成后删除临时数据库容器。脚本通过不代表 W00 或产品验收全部通过。

仓储的 PostgreSQL 集成测试使用独立临时容器，验证版本冲突与事务回滚：

```bash
./tests/integration/test_repository.sh
./tests/integration/test_migration_runner.sh
```
