// VitePress 站点配置（本地开发环境占位，非上游原始内容）。
//
// internal/productdocs 的 TestCategoriesMatchTheSiteAndTheEmbed 会解析本文件，
// 断言其中的 sidebar 分组与 productdocs.Categories 完全一致：
//   格式为 dir + label 的对象，共 7 组。
//
// 恢复真实配置：从上游 Git 仓库 clone 后覆盖本目录。

export default {
  title: 'WeKnora',
  description: 'WeKnora 文档（本地占位）',
  themeConfig: {
    sidebar: [
      {
        text: '文档',
        items: [
          { dir: '01-getting-started', label: '快速开始' },
          { dir: '02-architecture', label: '架构' },
          { dir: '03-features', label: '功能模块' },
          { dir: '04-api', label: 'API 参考' },
          { dir: '05-clients', label: '客户端' },
          { dir: '06-development', label: '开发指南' },
          { dir: '07-releases', label: '版本发布' },
        ],
      },
    ],
  },
}
