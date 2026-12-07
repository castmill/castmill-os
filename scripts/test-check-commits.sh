#!/usr/bin/env bash
# Tests for scripts/check-commits.sh, in a throw-away git repository.
set -euo pipefail

script="$(cd "$(dirname "$0")" && pwd)/check-commits.sh"
repo="$(mktemp -d)"
trap 'rm -rf "$repo"' EXIT
export GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@t
git -C "$repo" init -q
git -C "$repo" -c user.name=t -c user.email=t@t commit -q --allow-empty -m "chore: start"
base="$(git -C "$repo" rev-parse HEAD)"
fail=0

check() {
  local name="$1" expected="$2" author_name="$3" author_email="$4" message="$5"
  local result=0
  GIT_AUTHOR_NAME="$author_name" GIT_AUTHOR_EMAIL="$author_email" \
    git -C "$repo" commit -q --allow-empty -m "$message"
  (cd "$repo" && "$script" "$base" HEAD) >/dev/null 2>&1 || result=$?
  if [[ "$result" == "$expected" ]]; then
    echo "ok   $name"
  else
    echo "FAIL $name: got exit $result, want $expected"
    fail=1
  fi
  git -C "$repo" reset -q --hard "$base"
}

bot='dependabot[bot]'
bot_email='49699333+dependabot[bot]@users.noreply.github.com'
check "author sign-off" 0 Alice alice@example.com $'fix: change\n\nSigned-off-by: Alice <alice@example.com>'
check "missing sign-off" 1 Alice alice@example.com 'fix: change'
check "Dependabot sign-off" 0 "$bot" "$bot_email" $'ci: bump\n\nSigned-off-by: dependabot[bot] <support@github.com>'
check "Dependabot author sign-off" 0 "$bot" "$bot_email" $'ci: bump\n\nSigned-off-by: dependabot[bot] <49699333+dependabot[bot]@users.noreply.github.com>'
check "Dependabot missing sign-off" 1 "$bot" "$bot_email" 'ci: bump'
check "wrong bot author" 1 "$bot" other@example.com $'ci: bump\n\nSigned-off-by: dependabot[bot] <support@github.com>'
check "other author with bot sign-off" 1 Alice alice@example.com $'fix: change\n\nSigned-off-by: dependabot[bot] <support@github.com>'
check "partial bot sign-off" 1 "$bot" "$bot_email" $'ci: bump\n\nSigned-off-by: dependabot[bot] <support@github.com>.invalid'
check "invalid bot subject" 1 "$bot" "$bot_email" $'Bump dependency\n\nSigned-off-by: dependabot[bot] <support@github.com>'

GIT_AUTHOR_NAME=Alice GIT_AUTHOR_EMAIL=alice@example.com \
  git -C "$repo" commit -q --allow-empty -m 'fix: unsigned'
GIT_AUTHOR_NAME="$bot" GIT_AUTHOR_EMAIL="$bot_email" \
  git -C "$repo" commit -q --allow-empty -m $'ci: bump\n\nSigned-off-by: dependabot[bot] <support@github.com>'
if (cd "$repo" && "$script" "$base" HEAD) >/dev/null 2>&1; then
  echo "FAIL unsigned commit alongside Dependabot commit"
  fail=1
else
  echo "ok   unsigned commit alongside Dependabot commit"
fi

exit "$fail"
