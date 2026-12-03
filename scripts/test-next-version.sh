#!/usr/bin/env bash
# Tests for scripts/next-version.sh, in throw-away git repositories.
set -euo pipefail

script="$(cd "$(dirname "$0")" && pwd)/next-version.sh"
fail=0
# CI runners have no Git identity.
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@t GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@t

# check NAME EXPECTED TAG COMMIT... : a repository tagged TAG (none if
# empty), then one commit per message; next-version.sh must print EXPECTED.
check() {
  local name="$1" want="$2" tag="$3"; shift 3
  local repo got
  repo="$(mktemp -d)"
  git -C "$repo" init -q
  git -C "$repo" commit -q --allow-empty -m "feat: start"
  [[ -n "$tag" ]] && git -C "$repo" tag -a "$tag" -m "$tag"
  for msg in "$@"; do
    git -C "$repo" commit -q --allow-empty -m "$msg"
  done
  got="$(cd "$repo" && "$script")"
  rm -rf "$repo"
  if [[ "$got" == "$want" ]]; then
    echo "ok   $name"
  else
    echo "FAIL $name: got '$got', want '$want'"
    fail=1
  fi
}

check "nothing new"            ""      v0.3.0
check "docs and ci only"       ""      v0.3.0 "docs: x" "ci: y" "test: z" "chore: w"
check "fix"                    0.3.1   v0.3.0 "docs: x" "fix(agent): y"
check "build changes images"   0.3.1   v0.3.0 "build: bump layers"
check "feat"                   0.4.0   v0.3.1 "fix: x" "feat(player): y"
check "breaking on 0.y"        0.4.0   v0.3.1 "feat!: x"
check "breaking footer on 0.y" 0.4.0   v0.3.1 $'fix: x\n\nBREAKING CHANGE: y'
check "breaking on 1.y"        2.0.0   v1.2.3 "refactor(agent)!: x"
check "feat on 1.y"            1.3.0   v1.2.3 "feat: x"
check "after an rc"            0.3.0   v0.3.0-rc.5 "fix: x"
check "nothing after an rc"    ""      v0.3.0-rc.5 "docs: x"
check "Release-As"             1.0.0   v0.9.2 $'docs: ready\n\nRelease-As: 1.0.0'
check "first release"          0.1.0   ""     "fix: x"

# A maintenance branch tagged after main's last release, merged into main:
# main's own last release (v0.4.0) is the baseline, not v0.3.5, which would
# offer 0.4.0 again.
repo="$(mktemp -d)"
(
  cd "$repo"
  d=1700000000
  c() { d=$((d + 60)); GIT_AUTHOR_DATE="@$d" GIT_COMMITTER_DATE="@$d" git commit -q --allow-empty -m "$1"; }
  git init -q -b main
  c "feat: start"
  git tag -a v0.3.0 -m v0.3.0
  c "feat: new"
  git tag -a v0.4.0 -m v0.4.0
  git switch -q -c release/0.3 v0.3.0
  for i in 1 2 3 4 5 6 7 8 9 10; do c "fix: backport $i"; done
  git tag -a v0.3.5 -m v0.3.5
  git switch -q main
  GIT_COMMITTER_DATE="@$((d + 60))" git merge -q --no-ff -m "chore: merge release/0.3" release/0.3
)
got="$(cd "$repo" && "$script")"
rm -rf "$repo"
if [[ "$got" == 0.4.1 ]]; then
  echo "ok   merged maintenance tag"
else
  echo "FAIL merged maintenance tag: got '$got', want '0.4.1'"
  fail=1
fi

exit $fail
