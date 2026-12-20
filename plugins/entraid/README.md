The Microsoft Entra ID plugin catalogues the security and Microsoft 365 groups and the enterprise applications of an Entra tenant through Microsoft Graph, and optionally its administrative units. A group that is a member of another group feeds it, each group assigned to an application has lineage to that application, and an administrative unit contains its groups.

## People data

Users are never catalogued as assets. With `include_members` on, each group lists the people who are its direct members by display name and work email only, up to `max_members`. No other profile property is read: no phone numbers, manager, job title, employee ID or office. Applications are read without their secrets, certificates, keys or token signing settings, and without the people assigned to them.

## Required permissions

Register an app in the Entra admin center, add these Microsoft Graph **application** permissions and grant admin consent:

| Permission | Needed for |
|---|---|
| `Group.Read.All` | groups and nested groups |
| `Application.Read.All` | enterprise applications and their group assignments |
| `User.ReadBasic.All` | members, listing members and the membership tools |
| `AdministrativeUnit.Read.All` | administrative units, when they are catalogued |
| `GroupMember.ReadWrite.All` | adding and removing group members |
| `AuditLog.Read.All` | the trigger for people added to watched groups |

To sign in with Marmot's identity instead of a client secret or certificate, add a federated credential to the app registration that trusts the pipeline. For a national cloud, set the sign-in host and Graph host of that cloud.

## Naming

Groups, applications and administrative units are named by their object IDs, for example `mrn://asset/group/entra-id/02bd9fd6-8f93-4758-87c3-1fb73740a315`, so renaming one keeps everything people added to it.

By default Entra sends group object IDs in the `groups` claim at sign-in, which is the group's `object_id` and the end of its MRN. When the app registration is set to send group names, Entra sends the display name for cloud-only groups, which is the asset's name, and the account name for groups synced from Active Directory, recorded as `on_premises_sam_account_name`. When Entra is also Marmot's single sign-on provider, map that value to a team in the single sign-on settings, so the catalogued group and the team that owns assets line up.

## Limits

Distribution lists are not catalogued. Tools change members only of assigned, cloud-managed security groups, never dynamic, mail-enabled, Microsoft 365 or synced groups. The trigger reads the directory audit log, which Entra keeps for 7 days on the free tier and 30 days with Entra ID P1 or P2, and which can take several minutes to show a change.
