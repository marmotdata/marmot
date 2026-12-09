#!/usr/bin/env bash
# R-AGENT-6: every id in RULES.md is well formed and unique, every rule row names what checks it and every rule or decision id cited anywhere in the repository exists in RULES.md.
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"

fail=0
rules=RULES.md
id_cell='^\| *((R-[A-Z]+|D)-[0-9]+) *\|'

defined=$(grep -oE "$id_cell" "$rules" | sed -E 's/^\| *//; s/ *\|$//' | sort)
if [ -z "$defined" ]; then
  echo "check-rule-ids: no ids found in $rules" >&2
  exit 1
fi

# Rows whose first cell looks like an id but is not R-AREA-N or D-N.
while IFS= read -r bad; do
  echo "check-rule-ids: $rules: malformed id in row: $bad" >&2
  fail=1
done < <(grep -E '^\| *[A-Z]+-[A-Za-z0-9-]* *\|' "$rules" | grep -vE "$id_cell" | grep -vE '^\| *(ID|Id) *\|' || true)

while IFS= read -r dup; do
  echo "check-rule-ids: $rules: duplicate id $dup" >&2
  fail=1
done < <(uniq -d <<<"$defined")

# Each rule row has four cells and a non-empty "Checked by".
while IFS= read -r row; do
  checked=$(awk -F'|' '{ gsub(/^ +| +$/, "", $5); print $5 }' <<<"$row")
  cells=$(awk -F'|' '{ print NF - 2 }' <<<"$row")
  if [ "$cells" -ne 4 ] || [ -z "$checked" ]; then
    echo "check-rule-ids: $rules: rule row needs | ID | Rule | Why | Checked by |: ${row:0:80}" >&2
    fail=1
  fi
done < <(grep -E '^\| *R-[A-Z]+-[0-9]+ *\|' "$rules")

# Ids cited in any tracked or unignored file must be defined.
cited=$(git ls-files -z --cached --others --exclude-standard -- ':!RULES.md' \
  | xargs -0 grep -IHoE '(^|[^A-Za-z0-9_./-])(R-[A-Z]+-[0-9]+|D-[0-9]+)\b' 2>/dev/null \
  | sed -E 's/^([^:]+):[^A-Z]?/\1 /' || true)

while read -r file id; do
  [ -n "${id:-}" ] || continue
  if ! grep -qxF "$id" <<<"$defined"; then
    echo "check-rule-ids: $file cites $id, which is not in $rules" >&2
    fail=1
  fi
done <<<"$cited"

if [ "$fail" -ne 0 ]; then
  exit 1
fi
echo "check-rule-ids: $(wc -l <<<"$defined") ids, all citations resolve"
