The Google Workspace plugin catalogues the directory behind ownership in a Google Workspace account: its groups, its organisational units and its shared drives. A group that is a member of another group feeds that group, and each organisational unit contains the units under it. Every catalogued group with access to a shared drive has lineage to that drive.

## People data

Users are never catalogued as assets. With `include_members` on, each group lists its member users by display name and work email only, up to `max_members`. Names are read from the part of a user's profile everyone in the domain can see. Suspended and archived users are left out, and so are external members who are not users of the account. No phone numbers, addresses, managers, job titles, employee IDs or custom attributes are read. A shared drive records only the groups with access to it, never people's own access, and file contents are never read.

## Before you start

The plugin reads the directory as a service account acting as a Google Workspace admin, through domain-wide delegation.

1. In a Google Cloud project, enable the **Admin SDK API** and the **Google Drive API**, and create a service account.
2. In the Admin console, under **Security > Access and data control > API controls > Domain-wide delegation**, add the service account's client ID with the scopes the pipeline uses.
3. Set `admin_email` to an admin whose role can read groups and organisational units and manage shared drives. A custom role with those privileges is enough to catalogue the account.

| Scope | Needed for |
|---|---|
| `https://www.googleapis.com/auth/admin.directory.group.readonly` | groups, nested groups and the member list tool |
| `https://www.googleapis.com/auth/admin.directory.orgunit.readonly` | organisational units |
| `https://www.googleapis.com/auth/drive.readonly` | shared drives and their group access |
| `https://www.googleapis.com/auth/admin.directory.user.readonly` | members' display names, with `include_members` |
| `https://www.googleapis.com/auth/admin.directory.group.member` | adding and removing group members, only when tools change members |
| `https://www.googleapis.com/auth/admin.reports.audit.readonly` | the trigger for people added to watched groups |

Changing members also needs the admin's role to manage those groups, and the trigger needs access to audit reports. Top-level folders are listed only for shared drives the admin is a member of.

To sign in without a key, choose **Marmot's identity** and create a Workload Identity Federation provider that trusts your Marmot instance. Let the pipeline's principal create tokens for the service account (`roles/iam.serviceAccountTokenCreator`), and authorise the service account for domain-wide delegation as in step 2. The form shows the steps with your pipeline's values filled in.

## Naming

A group is named by its email address, for example `data-team@example.com`, which is how an OpenID Connect provider that reads Google groups sends it in the `groups` claim at sign-in. When people sign in to Marmot through such a provider, map that address to a team in the single sign-on settings. The catalogued group and the team that owns assets then share one name. Groups, organisational units and shared drives are identified by their Google IDs, so renaming one keeps everything people added to it.
