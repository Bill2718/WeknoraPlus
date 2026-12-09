# WeknoraPlus

[简体中文](README.md) · [English](README_EN.md) · [日本語](README_JA.md) · 한국어

WeknoraPlus는 Tencent WeKnora에 문서 단위 접근 제어를 추가합니다. 같은 지식 베이스 안에서 기존 권한을 상속하는 문서와 명시적으로 권한을 받은 사용자만 읽을 수 있는 문서를 함께 관리할 수 있습니다.

문서 ACL을 사용하려면 PostgreSQL을 사용하고 이 저장소의 소스로 프런트엔드, 백엔드, DocReader Docker 이미지를 빌드합니다. 서버의 `.env`에서 `DOCUMENT_ACL_LOCAL_MANAGEMENT=true`를 설정하면 문서 목록과 업로드 화면에서 권한을 설정할 수 있습니다.

- [영어 설치 안내](README_EN.md#run-from-source)
- [중국어 배포 및 권한 검증 가이드](docs/quickstart-zh.md)
- [변경 사항, 검증 결과 및 알려진 제한 사항](CHANGELOG.md)
