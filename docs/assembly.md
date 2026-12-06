# 源码装配

`python3 scripts/assemble.py` 将固定版本的 WeKnora 源码、扩展源码和原生补丁装配到新的目录。当前已开始开发 ACL 数据迁移，后端、前端和原生补丁尚未完成；因此默认输入仍不齐全，装配工具本身不能产生可使用的权限产品。

## 输入与输出

需要 Python 3.9 或更高版本、Git 和 tar。默认输入为 `upstream/WeKnora`、`upstream.lock`、`extensions/document-acl` 与 `patches`。可通过参数覆盖输入，并必须指定一个不存在的输出目录：

```bash
python3 scripts/assemble.py \
  --extension /path/to/document-acl \
  --patches /path/to/patches \
  --output build/weknora
```

扩展输入需要 `backend/`、`native-adapter/`、`frontend/` 和 `migrations/` 四个目录，分别复制到装配目录的 `internal/documentacl/`、`internal/documentacl/native/`、`frontend/src/extensions/document-acl/` 和 `extensions/document-acl/migrations/`。原生适配器依赖上游 Go 类型，只在装配后的上游模块中编译和测试。独立迁移执行器已经开发，但目前尚未接入应用启动；装配本身只复制迁移文件。补丁按文件名顺序应用，补丁集不能为空。

后端根目录可包含独立测试用的 `go.mod` 和 `go.sum`；装配时不复制这两个文件，扩展代码随上游 Go 模块编译。后端子目录中的嵌套 Go 模块不受支持，发现后装配会失败。

装配器核验上游 checkout 位于仓库根目录、工作树干净且完整提交 SHA 与锁文件一致，然后从该提交导出干净源码。扩展目录冲突、补丁应用失败或输出目录已存在时会报错；它不会覆盖已有输出或修改上游 checkout。当前不支持上游嵌套 Git submodule 或扩展目录内的符号链接。

## 验证

```bash
python3 -m unittest discover -s tests/assembly -v
```

W00 还使用固定上游源码、测试 Provider 和临时补丁验证装配后编译；这不是 ACL 功能验收。完整验证进展见 [W00 记录](w00/README.md)。
