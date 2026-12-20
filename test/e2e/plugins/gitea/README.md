# gitea

Gitea 28.5.0 from the pinned rootless image, on SQLite with Actions and packages on. `ROOT_URL` is fixed at `http://gitea.e2e.test:3000/` and `PUBLIC_URL_DETECTION` is `never` (by default Gitea builds links from the request's Host), so the links Gitea sends do not change with the host port a run publishes; the plugin reaches the API on that port and never follows the links.

The test creates an admin with `gitea admin user create`, then seeds through the API as that admin, with file contents from `fixture/files/`:

- organisation `analytics` with four repositories: `pipelines` (topics, `orders.py`, `.gitea/workflows/ci.yml`, branch `feature/dedupe` with open pull request #1 and open issue #2, both labelled `data-quality`), `warehouse-models` (README and a closed issue), `legacy-reports` (archived) and `secrets` (private);
- team `data-eng` writing to `pipelines`, and team `readers` reading every repository;
- generic package `orders-export` linked to `pipelines`.

The plugin signs in as `reader`, a member of `readers`, with a token scoped `read:repository`, `read:organization`, `read:issue`, `read:user` and `read:package`: the access its README asks for. The pipeline turns `include_packages` on.

The break step closes issue #2 after seeding. Removal deletes `warehouse-models` and asserts what web/docs/docs/MRNs/index.md documents: the repository and its branch are deleted with their edges.

The plugin's tools and triggers have no harness path here. `plugins/gitea/main_test.go` runs a read and a reversible write through the built binary against a real server when `GITEA_TEST_URL`, `GITEA_TEST_TOKEN`, `GITEA_TEST_OWNER`, `GITEA_TEST_REPO` and `GITEA_TEST_ISSUE` are set; this fixture, kept up with `E2E_KEEP_FIXTURES=1`, serves for that with an admin token.
