The Linear plugin catalogues a Linear workspace's teams, projects and issues, and optionally its current and upcoming cycles, so the project behind a pipeline and the issues open against it sit next to it in the catalog. Each team contains its projects and cycles; an issue sits under its project when the project is catalogued, and under its team otherwise. Assignees and project leads become owners, labels become tags, and project content and issue descriptions become documentation. The plugin draws no other lineage. A private team is left out with its issues, cycles and projects unless `teams` names it; a project it shares with a catalogued team stays. While the issues of another team cannot be read, the private team's issues in such a project stay until a run reads everything. Something that somebody wrote on in Marmot before it was limited stays, with its last name, description and metadata, until somebody deletes it.

## Required permissions

Cataloguing, the read tools and the triggers need read access only. Create a personal API key under **Settings > Security & access** in Linear and limit it to reading. **Connect to Linear** asks for the `read` scope only.

Tools change issues only in the teams named in `tools.teams`, and need an API key or OAuth token with the `write` scope. A token limited to `issues:create` and `comments:create` can create issues and comment, but not change, label, link or delete them. Each change is made as the key's user, so Linear's issue history shows that user; new issues and comments end in a line naming the task run.

The tools leave out a private team as discovery does, unless `teams` or `tools.teams` names it. An issue or project of such a team is answered for as if it weren't there, and a search or an issue's relations don't show its issues. A search that finds more than its limit makes one more request, to tell whether any of the rest may be read. A trigger reads the teams its own settings name.

## Limits

Linear allows 2,500 requests an hour for an API key and 5,000 for an OAuth app, and caps the complexity of each query, so issues are read 50 at a time. Issues past `max_issues_per_team` leave the catalog. A rate-limited query is retried after Linear's `Retry-After`, up to a minute; a longer wait fails the run.
