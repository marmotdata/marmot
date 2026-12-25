The Google Drive plugin catalogues the folders, files and spreadsheets a team keeps in Drive, so the spreadsheet a report is built from can be found next to the warehouse tables feeding it. A drive is imported as a tree: the drive at the root, folders under it and files under the folder holding them. Each sheet of a Google Sheets file can be catalogued as a table whose header row becomes the columns. Every sheet is catalogued, hidden ones included; a sheet with fewer rows than `header_row` has no header row and is catalogued without columns. `folder_id` reads the folder and everything under it.

A folder with limited access, which only the people added to it can open, is left out with everything in it unless `folder_id` names it. With `max_files` set, so is an item whose folder was not among those read. Something that somebody wrote on in Marmot before it was limited stays, with its last name, description and metadata, until somebody deletes it.

The asset types and names match what the OpenMetadata plugin produces for a Google Drive service, so a drive imported from OpenMetadata is taken over, not duplicated, when this plugin later reads Drive directly.

## Required access

The plugin reads Drive as a Google service account. Enable the **Google Drive API**, and the **Google Sheets API** for sheet columns. It asks for these read-only scopes:

```
https://www.googleapis.com/auth/drive.metadata.readonly
https://www.googleapis.com/auth/spreadsheets.readonly
```

A spreadsheet the login may not read is catalogued without its sheets, and the run fails when it may not read any. While Google has too much to do, a read is tried again for about a minute, and past its quota for as long as other reads get through. A spreadsheet takes two reads and Google allows 60 a minute for one user by default, so a drive of 1,000 spreadsheets takes about half an hour.

A service account sees only files **shared with its email address**, which suits a handful of shared folders. To read a whole organisation's Drive, give it [domain-wide delegation](https://developers.google.com/workspace/guides/create-credentials#optional_set_up_domain-wide_delegation_for_a_service_account) for those scopes and set `impersonate_user` to a Workspace user to act as. Impersonating a user needs a service account key.

## Sign in with Marmot's identity

Choose **Marmot's identity** when adding the source to sign in without a key. Create a Workload Identity Federation provider that trusts your Marmot instance and let the pipeline impersonate a service account, then share the folders with that service account's email. The form shows the steps with your pipeline's values filled in. This cannot be combined with `impersonate_user`.
