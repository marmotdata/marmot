The Linear plugin catalogues a Linear workspace's teams, projects and issues, and optionally its current and upcoming cycles, so the project behind a pipeline and the issues open against it sit next to it in the catalogue. Each team CONTAINS its projects and cycles; an issue sits under its project when the project is catalogued, and under its team otherwise. Assignees and project leads become owners, labels become tags, and project content and issue descriptions become documentation.

Only open issues are read by default, most recently updated first, up to `max_issues_per_team` per team.

## Signing in

On a Marmot with a Linear connection, select **Connect to Linear**: Marmot asks for the `read` scope only.

Otherwise, create a personal API key under **Settings > Security & access** in Linear, limit it to reading, and set it as `token`. The plugin needs only read access.

## Limits

Linear allows 2,500 requests an hour for an API key and 5,000 for an OAuth app, and caps the complexity of each query, so issues are read 50 at a time. A rate-limited query is retried after Linear's `Retry-After`, up to a minute; a longer wait fails the run.
