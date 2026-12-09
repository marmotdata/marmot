#!/usr/bin/env bash
# Checks the files agents read and maintain: R-AGENT-1 (no personal paths or emails), R-AGENT-3 (skills layout), R-AGENT-4 (read-only reviewers) and R-AGENT-5 (length budgets). Pass file paths to check only those, as the pre-commit hook does.
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"

fail=0
err() { echo "check-agent-files: $*" >&2; fail=1; }

scope='(^|/)(AGENTS|CLAUDE|RULES)\.md$|^\.agents/|^\.claude/|^\.githooks/|^\.github/pull_request_template\.md$'
if [ "$#" -gt 0 ]; then
  files=$(printf '%s\n' "$@" | grep -E "$scope" || true)
else
  files=$(git ls-files --cached --others --exclude-standard | grep -E "$scope" || true)
fi

# R-AGENT-1: no home directories or email addresses. Example and no-reply addresses are allowed.
home='/home/[A-Za-z0-9_.-]+|/Users/[A-Za-z0-9_.-]+|[A-Za-z]:\\+Users\\+'
email='[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}'
allowed_email='@example\.(com|org|net)$|^noreply@github\.com$|@users\.noreply\.github\.com$|^git@github\.com$'
while IFS= read -r f; do
  [ -n "$f" ] && [ -f "$f" ] && [ ! -L "$f" ] || continue
  while IFS= read -r hit; do
    [ -n "$hit" ] && err "$f: home directory path ($hit) [R-AGENT-1]"
  done < <(grep -IoE "$home" "$f" || true)
  while IFS= read -r hit; do
    [ -n "$hit" ] || continue
    grep -qE "$allowed_email" <<<"$hit" || err "$f: email address ($hit) [R-AGENT-1]"
  done < <(grep -IoE "$email" "$f" || true)
done <<<"$files"

# R-AGENT-2: personal files are never tracked.
while IFS= read -r f; do
  [ -n "$f" ] && err "$f is personal and must not be tracked [R-AGENT-2]"
done < <(git ls-files | grep -E '(^|/)CLAUDE\.local\.md$|^\.claude/settings\.local\.json$|^\.claude/worktrees/' || true)

# Every CLAUDE.md is exactly an import of the AGENTS.md beside it (D-1).
while IFS= read -r f; do
  [ -n "$f" ] && [ "$(basename "$f")" = CLAUDE.md ] || continue
  [ "$(cat "$f")" = "@AGENTS.md" ] || err "$f must contain exactly @AGENTS.md [D-1]"
  [ -f "$(dirname "$f")/AGENTS.md" ] || err "$f imports an AGENTS.md that does not exist [D-1]"
done <<<"$files"

if [ "$#" -eq 0 ]; then
  # R-AGENT-3: skills live only in .agents/skills (a local .claude/skills link from make agent-setup is never tracked), and each skill names its own directory.
  if git ls-files --error-unmatch .claude/skills >/dev/null 2>&1 || [ -n "$(git ls-files .claude/skills)" ]; then
    err ".claude/skills must not be committed; make agent-setup links it locally [R-AGENT-3]"
  fi
  for dir in .agents/skills/*/; do
    [ -d "$dir" ] || continue
    dir=${dir%/}
    name=$(basename "$dir")
    skill="$dir/SKILL.md"
    if [ ! -f "$skill" ]; then err "$dir has no SKILL.md [R-AGENT-3]"; continue; fi
    grep -qxE "name: $name" "$skill" || err "$skill: frontmatter name must be $name [R-AGENT-3]"
    grep -qE '^description: .{20,}' "$skill" || err "$skill: needs a description saying when to use it [R-AGENT-3]"
  done

  # R-AGENT-4: reviewers are read-only.
  for agent in .claude/agents/*.md; do
    [ -f "$agent" ] || continue
    tools=$(grep -m1 -E '^tools:' "$agent" || true)
    if [ -z "$tools" ]; then
      err "$agent: needs a tools: line, since an agent without one inherits every tool [R-AGENT-4]"
    elif grep -qE '\b(Edit|Write|Bash|NotebookEdit|MultiEdit)\b' <<<"$tools"; then
      err "$agent: reviewers are read-only, so tools must not include $tools [R-AGENT-4]"
    fi
  done

  # R-AGENT-5: length budgets.
  [ "$(wc -l <AGENTS.md)" -lt 100 ] || err "AGENTS.md has $(wc -l <AGENTS.md) lines; keep it under 100 [R-AGENT-5]"
  while IFS= read -r f; do
    [ -n "$f" ] && [ "$f" != AGENTS.md ] && [ "$(basename "$f")" = AGENTS.md ] || continue
    [ "$(wc -l <"$f")" -lt 60 ] || err "$f has $(wc -l <"$f") lines; keep area guides under 60 [R-AGENT-5]"
  done <<<"$files"
fi

if [ "$fail" -ne 0 ]; then
  exit 1
fi
echo "check-agent-files: ok"
