---
title: Anonymous access
---

# Anonymous access

Anonymous access lets people browse the catalog without signing in. Requests without credentials get the permissions of one role, and anyone who signs in still gets their own.

Turn it on in your configuration:

```yaml
auth:
  anonymous:
    enabled: true
    role: user
```

Or with environment variables:

```bash
MARMOT_AUTH_ANONYMOUS_ENABLED=true
MARMOT_AUTH_ANONYMOUS_ROLE=user
```

| Key | Description | Default |
| --- | --- | --- |
| `auth.anonymous.enabled` | Serve requests that carry no credentials | `false` |
| `auth.anonymous.role` | The role those requests get | `user` |

The `user` role reads assets, the glossary, ingestion runs, teams and metrics. To show less, [create a role](access-control.md#roles) with only the permissions you want public, such as `assets:view` and `glossary:view`, and name it in `role`.

## What visitors don't see

People who browse without signing in don't see what Marmot [counted in a table's columns](../data-queries.md#tables-marmot-checks-by-itself), such as the values a status takes, how many rows have each and how often a column is empty, nor the joins it found. They do see the table's columns, the keys its source declares and its number of rows, as far as the role allows. Everyone with an account who can see the table sees the counts too.

## Next steps

- [Users, roles and access](access-control.md): what each permission allows.
