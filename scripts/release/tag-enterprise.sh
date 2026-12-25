#!/usr/bin/env bash
# Tags the enterprise repository with this release's version, on the commit
# the enterprise submodule pins at HEAD, so that a host can require
# github.com/TykTechnologies/ai-studio-enterprise/v2 at the same version as
# github.com/TykTechnologies/midsommar/v2.
#
#   GH_TOKEN=<token with contents:write on ai-studio-enterprise> \
#     scripts/release/tag-enterprise.sh v2.3.0
#
# It refuses to tag a pin that is neither on the enterprise repository's main
# branch nor on the version's release branch (release/2.3 for v2.3.2), such as
# a core PR merged while pinned to an open enterprise PR's branch,
# and is idempotent: an existing tag on the same commit is fine, one on a
# different commit is an error.
set -euo pipefail

TAG=${1:?usage: $0 <tag>}
REPO=TykTechnologies/ai-studio-enterprise

SHA=$(git ls-tree HEAD enterprise | awk '$2 == "commit" {print $3}')
if [ -z "$SHA" ]; then
  echo "tag-enterprise: HEAD has no enterprise submodule entry" >&2
  exit 1
fi

version=${TAG#v}
release="release/$(cut -d. -f1,2 <<< "$version")"
found=
for branch in main "$release"; do
  # A version without a release branch answers 404.
  status=$(gh api "repos/$REPO/compare/$branch...$SHA" --jq .status 2>/dev/null) || continue
  case "$status" in
    identical|behind) found=$branch; break ;;
  esac
done
if [ -z "$found" ]; then
  echo "tag-enterprise: the pinned enterprise commit $SHA is not on $REPO main or $release; re-pin the submodule to a commit there before releasing" >&2
  exit 1
fi

if existing=$(gh api "repos/$REPO/git/ref/tags/$TAG" --jq '.object.sha + " " + .object.type' 2>/dev/null); then
  read -r obj type <<< "$existing"
  if [ "$type" = tag ]; then
    obj=$(gh api "repos/$REPO/git/tags/$obj" --jq .object.sha)
  fi
  if [ "$obj" = "$SHA" ]; then
    echo "tag-enterprise: $REPO already has $TAG on $SHA"
    exit 0
  fi
  echo "tag-enterprise: $REPO already has $TAG on $obj, not the pinned $SHA" >&2
  exit 1
fi

gh api -X POST "repos/$REPO/git/refs" -f "ref=refs/tags/$TAG" -f "sha=$SHA" >/dev/null
echo "tag-enterprise: tagged $REPO $TAG on $SHA"
