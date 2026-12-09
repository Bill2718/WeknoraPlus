# WeknoraPlus

[简体中文](README.md) · [English](README_EN.md) · 日本語 · [한국어](README_KO.md)

WeknoraPlus は Tencent WeKnora に文書単位のアクセス制御を追加します。同じナレッジベースの中で、既存の権限を継承する文書と、明示的に許可された利用者だけが読める文書を管理できます。

文書 ACL を利用するには、PostgreSQL を使い、このリポジトリからフロントエンド、バックエンド、DocReader の Docker イメージをビルドします。サーバーの `.env` で `DOCUMENT_ACL_LOCAL_MANAGEMENT=true` を設定すると、文書一覧やアップロード時に権限を設定できます。

- [英語のセットアップ手順](README_EN.md#run-from-source)
- [中国語のデプロイ手順と権限の確認方法](docs/quickstart-zh.md)
- [変更内容、検証結果、既知の制約](CHANGELOG.md)
