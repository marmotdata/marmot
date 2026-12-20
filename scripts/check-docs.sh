#!/usr/bin/env bash
# Structural checks on the user docs in web/docs/docs that Vale cannot make, plus the site's plugin list: R-DOC-7 (warning boxes only for data loss or security, cards only on landing pages, no collapsed content), R-DOC-9 (no shell prompts in code blocks) and R-DOC-12 (plugin READMEs leave out what the plugin metadata shows). Existing cases are listed in KNOWN below, which may only shrink.
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
docs=web/docs/docs
fail=0

# Existing cases, to fix and then remove from this list; never add to it.
KNOWN=(
  "web/docs/docs/SDK/index.md:R-DOC-7 TipBox"
  "web/docs/docs/queries.md:R-DOC-7 Collapsible"
)

report() { # file rule-and-kind message
  local key="$1:$2"
  for k in "${KNOWN[@]}"; do [ "$k" = "$key" ] && return 0; done
  echo "check-docs: $1: $3 [${2%% *}]" >&2
  fail=1
}

while IFS= read -r -d '' f; do
  base=$(basename "$f")
  landing=0
  [[ "$base" == index.md || "$base" == introduction.md ]] && landing=1

  # R-DOC-7: a TipBox is a warning or danger box; Markdown admonitions are not used.
  if grep -qE '<TipBox(\s[^>]*)?>' "$f" && grep -E '<TipBox(\s[^>]*)?>' "$f" | grep -qvE 'variant="(warning|danger)"'; then
    report "$f" "R-DOC-7 TipBox" 'a TipBox is only for data loss or security, with variant="warning" or "danger"'
  fi
  if grep -qE '^:::[a-z]+' "$f"; then
    report "$f" "R-DOC-7 admonition" 'use <TipBox variant="warning"> for data loss or security, and a sentence for anything else'
  fi
  # R-DOC-7: cards only on landing pages, and no essential content in collapsibles.
  if [ "$landing" -eq 0 ] && grep -qE '<(DocCard|CalloutCard|FeatureCard|FeaturedCard)\b' "$f"; then
    report "$f" "R-DOC-7 cards" 'cards belong only on section landing pages; link inline and in "Next steps"'
  fi
  if grep -qE '<(Collapsible|details)\b' "$f"; then
    report "$f" "R-DOC-7 Collapsible" 'readers who scan and agents miss collapsed content; use headings'
  fi

  # R-DOC-9: no "$ " prompt in shell code blocks.
  if awk '/^[[:space:]]*```/{ if (inb) { inb=0 } else { inb=1; lang=$0; sub(/^[[:space:]]*```/, "", lang) } next }
          inb && (lang=="" || lang ~ /^(bash|sh|shell|console)/) && /^[[:space:]]*\$ / { found=1 }
          END { exit !found }' "$f"; then
    report "$f" "R-DOC-9 prompt" 'drop the "$ " prompt so the command copies as it is'
  fi
done < <(find "$docs" -name '*.md' -print0)

# Every plugin has an entry in the site's plugin data, and every entry is a plugin, so the homepage and registry links stay current.
data=web/docs/src/data/plugins.ts
for mod in plugins/*/go.mod; do
  id=$(basename "$(dirname "$mod")")
  grep -q "^    id: \"$id\",$" "$data" || { echo "check-docs: $data has no entry for plugins/$id" >&2; fail=1; }
done
while IFS= read -r id; do
  [ -f "plugins/$id/go.mod" ] || { echo "check-docs: $data lists $id, which is not a plugin" >&2; fail=1; }
done < <(sed -nE 's/^    id: "([^"]+)",$/\1/p' "$data")

# R-DOC-12: a plugin README leaves out what the plugin's metadata already shows in the registry and the console.
for f in plugins/*/README.md; do
  if grep -qiE '^##+ (tools|triggers?|configuration|config|settings|data preview|preview|signing in|sign-in methods|removal and failures|assets)\s*$' "$f"; then
    report "$f" "R-DOC-12 section" 'tools, triggers, config, sign-in methods and preview are shown from the plugin metadata; document them in their descriptions'
  fi
  if grep -qiE '^\|\s*(tool|trigger|field|setting|config|option|asset|mrn|type)\s*\|' "$f"; then
    report "$f" "R-DOC-12 table" 'drop the field, tool, asset or MRN table; the registry renders these from the plugin metadata'
  fi
done

# A known case that is fixed must leave the list, so it can only shrink.
for k in "${KNOWN[@]}"; do
  file=${k%%:*}; kind=${k#*:}; kind=${kind#* }
  case "$kind" in
    TipBox) grep -E '<TipBox(\s[^>]*)?>' "$file" | grep -qvE 'variant="(warning|danger)"' ;;
    Collapsible) grep -qE '<(Collapsible|details)\b' "$file" ;;
    *) false ;;
  esac || { echo "check-docs: $file no longer has $kind; remove it from KNOWN in $0" >&2; fail=1; }
done

if [ "$fail" -ne 0 ]; then
  exit 1
fi
echo "check-docs: ok"
