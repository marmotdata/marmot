The Asana plugin catalogues the workspaces, teams, portfolios, projects, sections, goals and custom fields of Asana, and the open tasks of each project, so the plan behind a pipeline and the work open against it sit next to it in the catalogue. Each workspace contains its teams, portfolios and custom fields, each team its projects, each project its sections, and each section its tasks. A portfolio contains its projects and the portfolios inside it, and a parent goal contains its sub-goals. The projects and portfolios that support a goal become `DEPENDS_ON` edges to it. A project's custom fields become the columns of its schema, and project, goal and task notes become documentation.

People appear by display name only, as owners and assignees. The plugin never asks Asana for email addresses or photos. Private projects, goals and portfolios for their members only and private custom fields are left out, with the tasks in them. So is a secret team with all it holds, unless `teams` names it, and a project for its team only when others have to ask to join that team. A private project its team is a member of counts as one for its team. A goal goes with its team, also when the account cannot see that team. Something that somebody wrote on in Marmot before it was limited stays, with its last name, description and metadata, until somebody deletes it. It also leaves out comments, attachments, completion percentages, task counts and goal progress.

## Before you start

Create a personal access token in the Asana developer console, or a service account token in the Admin console on an Enterprise plan, and set it as `token`. Each token reads only what its account can see.

An OAuth app with granular scopes needs `workspaces:read`, `teams:read`, `projects:read`, `portfolios:read`, `goals:read`, `custom_fields:read`, `tasks:read`, `tags:read` and `users:read` to catalogue. The write tools also need `tasks:write` and `stories:write`. The trigger reads Asana's `/events`, reading goals its `/goal_relationships` and telling whether a private project is its team's its `/memberships`. These have no granular scope, so they need a token or an app with full permissions, and a run that is refused one of them fails.

Asana lists only the portfolios a token's own user owns, so a personal token catalogues that user's portfolios. A service account token catalogues every portfolio in the workspace.

## Limits

Tasks are read in each project's own order, up to `max_tasks_per_project`; completed tasks are left out unless `include_completed_tasks` is set. Tasks past the limit leave the catalog. Reading goals costs one request per goal, to find its sub-goals and supporting work, and each private project of a team one more, to tell whether the team is a member. A rate-limited read is retried after Asana's `Retry-After`, up to a minute; a longer wait fails the run.
