#!/usr/bin/env bash
# Check native evidence selection without Actions, root, or provider traffic.
set -euo pipefail
cd "$(dirname "$0")/.."
source release/native-evidence.sh
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
git init -q "$work/core"
echo one > "$work/core/source"
git -C "$work/core" add source
git -C "$work/core" -c user.name=test -c user.email=test@localhost commit -qm initial
export ImageOS=ubuntu ImageVersion=1 GITHUB_EVENT_NAME=push GITHUB_REF=refs/tags/v1
export GITHUB_RUN_ID=20 GITHUB_REPOSITORY=example/repo
export GITHUB_OUTPUT="$work/output" GITHUB_STEP_SUMMARY="$work/summary"
key=$(fingerprint "$work/core")
status=success
fake_tag=v1.28.0-ach.21
commit=ddaaca3fbaf95bca18e04e91cf75e9f0e8ff460a
fake_ref=$commit
fake_blob=$(git hash-object .github/workflows/release-binaries.yml)
gh() {
  case "$2" in
    *"artifacts?name=native-server-$key&"*) echo 10 ;;
    */runs/10) printf '.github/workflows/release-binaries.yml\tpush\t%s\texample/repo\t%s\t%s\n' "$status" "$fake_tag" "$commit" ;;
    */git/ref/tags/*) echo "$fake_ref" ;;
    */contents/*) echo "$fake_blob" ;;
    *) return 1 ;;
  esac
}
expect() {
  : > "$GITHUB_OUTPUT"
  main "$work/core"
  result=full
  if grep -qx 'reuse=10' "$GITHUB_OUTPUT"; then result=reuse; fi
  [[ $result == "$1" ]] || { echo "expected $1, got $result" >&2; exit 1; }
}
expect reuse
status=failure expect full
fake_tag=v-feature expect full
fake_ref=other expect full
fake_blob=other expect full
GITHUB_REF=refs/heads/v-feature expect full
GITHUB_RUN_ID=10 expect full
GITHUB_EVENT_NAME=workflow_dispatch expect full
ImageVersion=2 expect full
ImageOS='' expect full
echo shared > "$work/core/quality.go"
git -C "$work/core" add quality.go
expect full
git -C "$work/core" reset -q --hard HEAD
expect reuse
echo dirty >> "$work/core/source"
expect full
echo 'Native evidence selection passed'

# Compare real working changes, including both ends of renames and new files.
mkdir -p "$work/repo/tests"
cp tests/impact.sh "$work/repo/tests/"
(
  cd "$work/repo"
  git init -q
  mkdir -p panel/quality docs
  echo original > panel/quality/path.go
  git add .
  git -c user.name=test -c user.email=test@localhost commit -qm initial
  plan() {
    local actual
    actual=$(bash tests/impact.sh HEAD)
    [[ $actual == "$1" ]] || { echo "unexpected plan $actual" >&2; exit 1; }
  }
  plan ''
  touch docs/change.md
  plan docs
  touch panel/warp_dns.go
  plan $'docs\npanel\nwarp'
  rm docs/change.md panel/warp_dns.go
  git mv panel/quality/path.go docs/old.md
  plan $'docs\nnative\npanel'
  git reset --hard -q HEAD
  for f in release/dependencies.env .github/workflows/release-binaries.yml unknown; do
    mkdir -p "$(dirname "$f")"
    touch "$f"; plan full; rm "$f"
  done
  touch install.sh
  plan $'host\ninstaller'
)
echo 'Worktree impact selection passed'
