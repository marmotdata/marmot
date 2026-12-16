The OpenAPI plugin reads every `.json`, `.yaml` and `.yml` file under `spec_path`, including subdirectories, and catalogues each OpenAPI v3 specification as a Service with one Endpoint per operation. `spec_path` can be a local directory, an S3 prefix or a Git repository, which is downloaded for the run and removed afterwards.

A Service is named after the specification's `info.title` and an Endpoint after its method and path, for example `GET /orders/{id}`. Two files with the same title produce one Service, so give each API its own title. Files that are not valid OpenAPI v3, including Swagger 2.0, are skipped with a warning in the run log.

A schema with no example gets one made up from its type and constraints, and the same spec always gets the same made-up examples.
