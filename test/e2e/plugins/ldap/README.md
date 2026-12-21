# ldap

A real OpenLDAP 2.6 (`osixia/openldap`, Alpine, about 16 MB) with the core, cosine, inetorgperson and nis schemas,
so posixGroup is structural. The test seeds it with `ldapmodify -a` from `fixture/seed.ldif` and binds as the
database's root DN.

| Entry | Fixture |
|---|---|
| Organisational units | People, Groups, and Engineering inside Groups |
| People | Ada (display name and mail), Grace (a display name that differs from her cn) and Linus (no display name, no mail); each carries a phone number, a title, an employee number and a password hash, Ada a manager, none of which may reach the catalog |
| groupOfNames | SRE (Grace) and Platform (Ada and the SRE group, an owner and a mail address) in Engineering; Finance (Linus) in Groups |
| groupOfUniqueNames | Data Platform (Ada and the Platform group), with a space in its cn and no description |
| posixGroup | developers, gidNumber 5000, memberUid ada, grace and ghost, who has no entry |

The server assigns each entry a new entryUUID when the seed loads, so the test reads them back with `ldapsearch` to fill the
`UUID_` placeholders in `expected.json`. `fixture/remove.ldif` deletes Finance. `fixture/rename.ldif` renames Data Platform
to Data Engineering, which must keep its asset. `fixture/move.ldif` moves developers from Groups into Engineering,
which must keep its asset and lose the CONTAINS edge from Groups. `fixture/break.ldif` redescribes SRE and
removes Platform's mail address.
`fixture/toolcall` drives the built plugin over the plugin protocol for the member tools, which the OSS server has no
endpoint for: it lists developers, adds Linus to SRE by sign-in name and undoes it, checking the server with
`ldapsearch` in between.
