#!/usr/bin/env bash
# Called after applying and staging all Core patches. Only a trusted, successful
# tag run may supply evidence. Missing metadata or API access means run locally.
set -euo pipefail

fingerprint() {
  local core=$1 extra
  [[ -n ${ImageOS:-} && -n ${ImageVersion:-} ]] || return 1
  git -C "$core" diff --exit-code --quiet || return 1
  extra=$(git -C "$core" ls-files --others --exclude-standard) || return 1
  [[ -z $extra ]] || return 1
  {
    git -C "$core" rev-parse HEAD || return 1
    git -C "$core" write-tree || return 1
    sha256sum tests/native-udp-server.sh release/native-evidence.sh \
      .github/workflows/release-binaries.yml || return 1
    GOTOOLCHAIN=local go version || return 1
    uname -rm || return 1
    printf '%s\n' "$ImageOS" "$ImageVersion"
  } | sha256sum | cut -d' ' -f1
}

previous_run() {
  local name=$1 id meta tag sha ref blob local_blob
  local workflow=.github/workflows/release-binaries.yml
  id=$(gh api "repos/$GITHUB_REPOSITORY/actions/artifacts?name=$name&per_page=10" \
    --jq '[.artifacts[] | select(.expired == false) | .workflow_run.id][0] // empty') || return 1
  [[ $id =~ ^[0-9]+$ && $id != "$GITHUB_RUN_ID" ]] || return 1
  meta=$(gh api "repos/$GITHUB_REPOSITORY/actions/runs/$id" \
    --jq '[.path,.event,.conclusion,.head_repository.full_name,.head_branch,.head_sha] | @tsv') || return 1
  sha=${meta##*$'\t'}
  tag=${meta%$'\t'*}
  tag=${tag##*$'\t'}
  [[ $tag =~ ^v[0-9]+[.][0-9]+[.][0-9]+(-ach[.][1-9][0-9]*)?$ && $sha =~ ^[0-9a-f]{40}$ ]] || return 1
  [[ $meta == "$workflow"$'\tpush\tsuccess\t'"$GITHUB_REPOSITORY"$'\t'"$tag"$'\t'"$sha" ]] || return 1
  ref=$(gh api "repos/$GITHUB_REPOSITORY/git/ref/tags/$tag" --jq '.object.sha') || return 1
  [[ $ref == "$sha" ]] || return 1
  blob=$(gh api "repos/$GITHUB_REPOSITORY/contents/$workflow?ref=$sha" --jq .sha) || return 1
  local_blob=$(git hash-object "$workflow") || return 1
  [[ $blob == "$local_blob" ]] || return 1
  echo "$id"
}

main() {
  local digest name prior
  [[ $GITHUB_EVENT_NAME == push && $GITHUB_REF == refs/tags/v* ]] || return 0
  digest=$(fingerprint "$1") || return 0
  [[ $digest =~ ^[a-f0-9]{64}$ ]] || return 0
  name=native-server-$digest
  echo "name=$name" >> "$GITHUB_OUTPUT"
  if prior=$(previous_run "$name"); then
    echo "reuse=$prior" >> "$GITHUB_OUTPUT"
    echo "Same isolated server inputs as successful run $prior ($name)" >> "$GITHUB_STEP_SUMMARY"
  fi
}
if [[ ${BASH_SOURCE[0]} == "$0" ]]; then main "$@"; fi
