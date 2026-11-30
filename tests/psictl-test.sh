#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
awk '/^install_psictl\(\)/{fn=1} fn && /^#!\/usr\/bin\/env bash$/{copy=1} copy && /^EOF$/{exit} copy{print}' install.sh > "$work/psictl"
test -s "$work/psictl"
cat > "$work/curl" <<'STUB'
#!/usr/bin/env bash
set -eu
printf '%s\n' "$@" > "$PSICTL_CURL_ARGS"
while (($#)); do
  case "$1" in -o) printf '{"ok":true}\n' > "$2"; shift 2;; *) shift;; esac
done
printf 200
STUB
chmod +x "$work/curl"
export PATH="$work:$PATH" PSICTL_CURL_ARGS="$work/args"
bash "$work/psictl" test de-1 upload-aggregate | grep -F '{"ok":true}'
grep -Fx 'http://localhost/locations/de-1/test?mode=upload-aggregate' "$PSICTL_CURL_ARGS"
rm "$PSICTL_CURL_ARGS"
for name in '' '../escape' 'a/b' 'A' 'a?mode=upload' '-n'; do
  if bash "$work/psictl" test "$name" upload > /dev/null 2>&1; then
    echo "accepted invalid location name: $name" >&2; exit 1
  fi
  test ! -e "$PSICTL_CURL_ARGS"
done
if bash "$work/psictl" test de-1 invalid >/dev/null 2>&1; then exit 1; fi
test ! -e "$PSICTL_CURL_ARGS"
echo PSICTL_TEST_ARGUMENTS_PASS
