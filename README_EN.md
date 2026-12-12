# WeknoraPlus

[简体中文](README.md) · English · [日本語](README_JA.md) · [한국어](README_KO.md)

WeknoraPlus adds document-level access control to Tencent WeKnora. For example, one team knowledge base can contain a handbook visible to all its members and a payroll document readable only by explicitly authorized members. Document access also requires the caller's native knowledge-base permission.

- Set access from the document list, cards, or upload confirmation. Existing documents inherit native access by default. Restricted documents require an explicit grant. Trusted sources can supply an external ACL.
- Files and imported pages inherit knowledge base access by default. Choose **Selected members only** to start with yourself selected. Each upload uses one list for the whole batch.
- Open access settings from the upload panel, document list or card. Check or uncheck members and save once. Existing lists keep all grants, including those under **Other access**. Closing the editor discards the draft.
- Use **Set access** to see how many documents will change as you select viewers. Adding or removing viewers skips inherited documents. Replacing the list or restoring inheritance requires confirmation. Retry only failed items after reviewing their latest settings.
- Recover documents you can manage but can no longer read under **Restricted documents**.
- Apply the same document policy to details, chunks, files, and related lists and counts.
- Filter PostgreSQL vector, keyword, and hybrid retrieval before Top-K. Changing a grant does not regenerate embeddings.
- Apply the current caller's permissions to Shared Agent and the current endpoint's permissions to MCP.

## Run from source

Use Docker Engine and Docker Compose. Clone this repository or download its source ZIP. Build the app, UI, and DocReader from this source using the local image names in the setup guide. The DocReader and its initialization service use the same source-built image.

1. Get the source and copy the environment template.
   ```bash
   git clone https://github.com/Bill2718/WeknoraPlus.git
   cd WeknoraPlus
   cp .env.example .env
   ```
2. Set `DB_DRIVER=postgres`, `RETRIEVE_DRIVER=postgres`, `AUTO_MIGRATE=true`, and `DOCUMENT_ACL_LOCAL_MANAGEMENT=true` in `.env`. Set `FRONTEND_PORT=8088` to follow the example URLs.
3. Copy the `compose.plus.yaml` example from the [step-by-step setup guide](docs/quickstart-zh.md#3-构建并启动). Build and start the services.
   ```bash
   docker compose -p weknora-plus -f docker-compose.yml -f compose.plus.yaml build app frontend docreader
   docker compose -p weknora-plus -f docker-compose.yml -f compose.plus.yaml up -d --no-build
   curl -fsS http://localhost:8080/health
   ```
4. Open <http://localhost:8088>, register or sign in, and configure a chat model and an embedding model. Create a document library and upload two test documents.
5. Give a second user native access to the library. Leave one document inherited and restrict the other. Use the second account to verify that it can see the inherited document throughout, gains access to the restricted document after a grant, and loses that access after revocation.

For an existing customized checkout, fetch WeknoraPlus and merge the complete ACL revision `51741e8` into an integration branch based on `ff44a4e`. For a later upstream upgrade, merge the chosen WeKnora revision into the branch that already contains your customizations and ACL. [Integration, upgrades, and rollback (Chinese)](docs/merge-upgrade-zh.md)

[Changes, validation, and known limitations](CHANGELOG.md) · [Documentation index](docs/README.md) · [Pinned upstream revision](https://github.com/Tencent/WeKnora/commit/ff44a4e2e8ac912443ee30cb196edb16863e30a3)

See the [license](LICENSE) and [third-party notices](THIRD_PARTY_NOTICES.md).
