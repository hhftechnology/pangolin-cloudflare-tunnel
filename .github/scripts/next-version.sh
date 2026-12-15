#!/usr/bin/env bash
# Tags SHA with the next vX.Y.Z after the highest existing one and starts CI
# on the new tag. BUMP (major, minor or patch) wins; otherwise a release:major,
# release:minor or release:patch label in LABELS (a JSON list); otherwise minor.
# With DRY_RUN=true it only prints the version.
set -euo pipefail

semver='^v(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$'

existing=$(git tag --points-at "$SHA" | grep -E "$semver" | sort -V | tail -1 || true)
if [[ -n "$existing" ]]; then
  echo "$SHA is already released as $existing."
  exit 0
fi

bump=${BUMP:-}
if [[ -z "$bump" ]]; then
  bump=minor
  for level in major minor patch; do
    if jq -e --arg l "release:$level" 'index($l) != null' <<<"${LABELS:-[]}" >/dev/null 2>&1; then
      bump=$level
      break
    fi
  done
fi

latest=$(git tag --list 'v*' | grep -E "$semver" | sort -V | tail -1 || true)
latest=${latest:-v0.0.0}
[[ "$latest" =~ $semver ]]
major=${BASH_REMATCH[1]} minor=${BASH_REMATCH[2]} patch=${BASH_REMATCH[3]}
case "$bump" in
  major) next="v$((major + 1)).0.0" ;;
  minor) next="v$major.$((minor + 1)).0" ;;
  patch) next="v$major.$minor.$((patch + 1))" ;;
  *) echo "Unknown bump: $bump" >&2; exit 1 ;;
esac

echo "Latest release tag: $latest. Bump: $bump. Next: $next."
if [[ "${DRY_RUN:-false}" == true ]]; then
  echo "$next"
  exit 0
fi

gh api "repos/$GITHUB_REPOSITORY/git/refs" -f ref="refs/tags/$next" -f sha="$SHA" >/dev/null
gh api -X POST "repos/$GITHUB_REPOSITORY/actions/workflows/ci.yml/dispatches" -f ref="$next"
echo "Tagged $SHA as $next and started CI on it. The release appears once the image is published." >> "$GITHUB_STEP_SUMMARY"
