#!/usr/bin/env bash
# Tests for scripts/next-version.sh, in throw-away git repositories.
set -euo pipefail

script="$(cd "$(dirname "$0")" && pwd)/next-version.sh"
fail=0

# check NAME EXPECTED TAG COMMIT... : a repository tagged TAG (none if
# empty), then one commit per message; next-version.sh must print EXPECTED.
check() {
  local name="$1" want="$2" tag="$3"; shift 3
  local repo got
  repo="$(mktemp -d)"
  git -C "$repo" init -q
  git -C "$repo" -c user.name=t -c user.email=t@t commit -q --allow-empty -m "feat: start"
  [[ -n "$tag" ]] && git -C "$repo" tag -a "$tag" -m "$tag"
  for msg in "$@"; do
    git -C "$repo" -c user.name=t -c user.email=t@t commit -q --allow-empty -m "$msg"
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

exit $fail
