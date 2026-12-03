#!/usr/bin/env bash
# Print the version to release for HEAD, or nothing if there's nothing to
# release. Used by release.yml on every push to main.
#
# The Conventional Commits since the last release tag decide it
# (CONTRIBUTING.md#versioning):
#
#   feat                        -> MINOR
#   fix, perf, build, revert    -> PATCH (they change the images)
#   docs, ci, test, chore, ...  -> no release
#   "!" or "BREAKING CHANGE:"   -> MAJOR (MINOR while the version is 0.y.z)
#   "Release-As: X.Y.Z" footer  -> exactly X.Y.Z (e.g. to release 1.0.0)
#
# After a pre-release tag vX.Y.Z-rc.N, the next release is X.Y.Z.
set -euo pipefail

semver='^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?$'

# --first-parent: the last release of this branch, not a tag on a branch
# merged into it.
if last="$(git describe --tags --abbrev=0 --first-parent --match 'v[0-9]*.[0-9]*.[0-9]*' 2>/dev/null)"; then
  range="$last..HEAD"
else
  last="v0.0.0"
  range="HEAD"
fi
[[ "${last#v}" =~ $semver ]] || { echo "error: tag $last is not SemVer" >&2; exit 1; }
major="${BASH_REMATCH[1]}" minor="${BASH_REMATCH[2]}" patch="${BASH_REMATCH[3]}" pre="${BASH_REMATCH[4]}"

bump=0  # 0 none, 1 patch, 2 minor, 3 major
release_as=""
for c in $(git rev-list --no-merges "$range"); do
  subject="$(git log -1 --format=%s "$c")"
  body="$(git log -1 --format=%b "$c")"
  # Newest first: the most recent Release-As wins.
  if [[ -z "$release_as" ]] && ra="$(grep -m1 -oE '^Release-As: *v?[0-9]+\.[0-9]+\.[0-9]+' <<< "$body")"; then
    release_as="${ra##*[ :v]}"
  fi
  if [[ "$subject" =~ ^[a-z]+(\([^\)]*\))?!: ]] || grep -qE '^BREAKING[ -]CHANGE:' <<< "$body"; then
    b=3
  elif [[ "$subject" =~ ^feat(\(|:) ]]; then
    b=2
  elif [[ "$subject" =~ ^(fix|perf|build|revert)(\(|:) ]]; then
    b=1
  else
    b=0
  fi
  (( b > bump )) && bump=$b
done

if [[ -n "$release_as" ]]; then
  echo "$release_as"
elif (( bump == 0 )); then
  exit 0
elif [[ -n "$pre" ]]; then
  echo "$major.$minor.$patch"
elif (( bump == 3 && major > 0 )); then
  echo "$((major + 1)).0.0"
elif (( bump >= 2 )); then
  echo "$major.$((minor + 1)).0"
else
  echo "$major.$minor.$((patch + 1))"
fi
