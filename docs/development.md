# 开发约定

本项目以 `upstream.lock` 指向的 WeKnora 提交为参考；升级上游时，应重新检查对应的规范和工具，而不是假定本文件永远不变。

## 代码与测试

- Go 版本跟随上游 `go.mod`，当前为 Go 1.26；Go 代码使用 `gofmt`，并按改动包运行测试。上游完整测试入口为 `make test`，其中包含 `scripts/docker-entrypoint_test.sh` 和 `go test -v ./...`。
- 前端采用上游 Vue 3、TypeScript 与 Vite，使用上游 `frontend/package.json` 中的 `test`、`type-check` 和 `build` 等命令；依赖版本及安装方式以上游锁定文件为准。
- 集中维护文档 ACL 核心；上游适配只传递身份、调用接口和应用过滤条件。上游改动必须可追溯为补丁，不能直接在子模块中累积未提交修改。
- 针对改动路径编写功能测试；权限变化涉及列表、文件或检索时，需要验证真实入口及撤权后的行为，不能仅测试内部判断函数。
- 提交前运行 `git diff --check`；适用时运行上游的变更范围 lint，并记录无法运行的完整检查及原因。具体要求参考上游 `.github/pull_request_template.md`。
- 提交信息参考上游的 Conventional Commits，例如 `feat:`、`fix:`、`docs:` 和 `test:`。

## 文档

- 产品范围和安全规则以 [V1 定稿](document-acl-v1-spec.txt) 为准；实验结果和未完成事项记录在 [W00](w00/README.md)。
- 面向使用者的操作变更同步更新 README、部署文档及适用的 API 文档；实现及升级约定放入 `docs/`。写明验证范围，区分已实现、实验验证和计划事项。
- 上游架构及扩展接口以子模块中的 `website-docs/06-development/01-dev-guide.md`、`02-database-schema.md` 和 `03-extension-points.md` 为参考。
