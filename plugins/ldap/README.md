The LDAP plugin catalogues the groups and organisational units of an LDAP v3 directory, OpenLDAP or Active Directory, the org structure behind ownership. Each organisational unit contains the units and groups directly inside it, and a group nested in another feeds the group it belongs to, since its members are members of that group too. In OpenLDAP a group is a groupOfNames, groupOfUniqueNames or posixGroup; in Active Directory it is a group, with its security or distribution type and its scope.

## People data

People are never catalogued as assets. With `include_members` on, each group lists its members by display name and email only, up to `max_members`. Nothing else is read from a person's entry: no phone numbers, titles, managers, employee IDs, photos or password hashes. A group's owner, from `managedBy` in Active Directory or `owner` in OpenLDAP, is recorded by display name.

## Before you start

Create an account for Marmot to bind as, with a password, and give it read access to the groups, organisational units and the people in them. In Active Directory an ordinary domain user can already read these.

Tools that add and remove members need write access to the member attribute of the groups listed in `tools.write_groups`: `member`, `uniqueMember` or `memberUid` in OpenLDAP, and the **Write Members** permission delegated on those groups in Active Directory.

## Naming

Groups and organisational units are named by their permanent ID, `entryUUID` in OpenLDAP and `objectGUID` in Active Directory, for example `mrn://asset/group/ldap/33221100-5544-7766-8899-aabbccddeeff`. Renaming an entry or moving it to another organisational unit keeps its asset and everything people added to it, and its new name and DN replace the old ones. An entry on a server too old to keep either ID is named by its DN instead, so renaming or moving it replaces its asset, and each run logs a warning saying how many entries this affects.

A group's name is its cn, which is what a single sign-on provider backed by the directory usually sends in the `groups` claim, and its full DN is kept with it. When that provider is also Marmot's single sign-on, map the group to a team in the single sign-on settings and its members join the team as they sign in, so the catalogued group and the team that owns assets share one name.
