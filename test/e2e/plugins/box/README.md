# box

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `api.box.com` and `dl.boxcloud.com`,
Box's content host, where the text Box extracts from a file is downloaded. The plugin has no setting for either address,
so it reaches them through `HTTPS_PROXY`, and the proxy answers with a certificate signed by the stack's test CA. The
plugin never calls `account.box.com`, where a browser goes to connect a pipeline to Box; the test checks it sent nothing
there. The mappings were written from Box's published OpenAPI description, not recorded from an enterprise.

| Endpoint | Fixture |
|---|---|
| `POST /oauth2/token` | the client credentials grant, matched on `client_id`, `client_secret`, `grant_type`, `box_subject_type` and `box_subject_id` |
| `GET /2.0/metadata_templates/enterprise` | two pages through `next_marker`: Contract Info with five fields, the classification template, and a hidden Retention template with none |
| `GET /2.0/metadata_templates/enterprise/securityClassification-6VMVochwUWo/schema` | two labels, Public and Confidential |
| `GET /2.0/folders/100` and `.../items` | the Finance folder, then two pages: the Contracts folder, `policy.docx`, `ledger.csv` and a web link |
| `GET /2.0/folders/200/items` | `acme-msa.pdf` |
| `GET /2.0/{folders,files}/<id>/metadata` | Contract Info on Contracts and on `acme-msa.pdf`, which also carries its classification instance and a global property |
| `GET /2.0/folders/<id>/collaborations` | a person, an accepted group and a pending group on Finance |
| `GET /2.0/files/<id>?fields=representations` with `X-Rep-Hints: [extracted_text]` | ready text for `policy.docx`, pending for `acme-msa.pdf` |
| `GET dl.boxcloud.com/api/2.0/internal_files/300/...` | the text of `policy.docx` |
| `GET /2.0/files/300/comments` | a comment the plugin must never read |

The answers carry privacy traps: owners' and collaborators' logins, a collaborating person, shared link URLs, comment
counts, a comment and a global property naming a person. The test fails if any of them appears in an asset. Marmot keeps a run's
documentation as a count, so the test checks that one document carried text and the plugin's unit tests check the text. `fixture/remove` lists the Contracts folder without `acme-msa.pdf`. `fixture/break` renames the Status
field of Contract Info.

Sources, read 2026-12-20: the Box Platform API OpenAPI description (https://github.com/box/box-openapi,
`openapi.json`, version 2024.0, Apache-2.0) for the paths and the `PostOAuth2Token`, `AccessToken`, `MetadataTemplates`,
`MetadataTemplate`, `ClassificationTemplate`, `Folder--Full`, `File--Full`, `Items`, `Metadatas`, `Metadata--Full`,
`Collaborations` and `Comments` shapes, including the `representations` object and its `url_template` on
`dl.boxcloud.com`.

The tools and the `file_uploaded` and `file_classified` triggers are covered by the plugin's unit tests against a fake
of the same shapes. The suite has no way to call a plugin's tools through Marmot.
