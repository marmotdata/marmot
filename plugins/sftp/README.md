The SFTP plugin walks directories on an SFTP server and catalogues them as Folders and Files, inferring columns for delimited and JSON files. The user it logs in as only needs read access to the directories to walk. Leaving `host_key` empty accepts any server key, so set it to the server's `known_hosts` line outside a trusted network.

A Folder or File is named by its path below the configured root, with no leading slash: `incoming/2026-09` and `incoming/2026-09/orders.csv`. A root other than `/` contributes nothing to the name, so the same tree served from `/data` or from `/` produces the same assets. The root itself is not an asset.

## Columns

`.csv` and `.tsv` files get columns typed INT, FLOAT, BOOLEAN, DATETIME or STRING from their first `sample_rows` rows. `.json` (an array of objects) and `.jsonl` files get the union of their top-level keys plus one level of nesting, written `parent.child`. `.parquet` and `.avro` files are catalogued but get no columns. A row count taken from a read cut short by `max_read_bytes` is marked `row_count_exact: false`.

## Limits

Symlinks are skipped unless `follow_symlinks` is on, and a directory already walked is never walked again, so a link pointing back up the tree cannot loop.
