# WeKnora Document ACL Extension

WeKnoraPlus 为 [WeKnora](https://github.com/Tencent/WeKnora) 开发文档级访问控制扩展。V1 采用 Extension + Thin Hooks，以原生权限与文档 ACL 的交集限制访问。

> 当前处于 W00 技术验证阶段，尚未实现或验证完整 ACL，不能用于保护生产数据。

## 文档

- [产品与技术设计定稿](docs/document-acl-v1-spec.txt)
- [W00 验证记录](docs/w00/README.md)
- [官方扩展点](upstream/WeKnora/website-docs/06-development/03-extension-points.md)

## 上游源码

```bash
git submodule update --init --recursive
```

`upstream.lock` 和 Git submodule 固定官方 main 的完整提交。源码的 `VERSION` 不等同于该提交是对应 release。构建和安全验收方案在 W00 完成后确定。
