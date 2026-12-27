#!/usr/bin/env bash
# Exercise version selection using only a disposable Git repository.
set -euo pipefail
cd "$(dirname "$0")/.."
root=$PWD
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
cd "$work"
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR GIT_NAMESPACE \
  GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
version() {
  sh "$root/scripts/with-version.sh" sh -c 'printf "%s %s\n" "$PORTCULLIS_BUILD_VERSION" "$PORTCULLIS_BUILD_REVISION"'
}
expect() {
  local actual
  actual=$(version)
  [[ $actual == "$1 $2" ]] || { echo "expected $1 $2, got $actual" >&2; exit 1; }
}
printf '0.1.0-rc.1\n' > VERSION
expect v0.1.0-rc.1+dev.unknown unknown
git init -q
git config user.name "Build test"
git config user.email "build@example.invalid"
git add VERSION
git commit -qm 'test candidate'
sha=$(git rev-parse HEAD)
dev="v0.1.0-rc.1+dev.${sha:0:12}"
expect "$dev" "$sha"
git tag v0.1.0-rc.1
expect "$dev" "$sha"
git tag -fa v0.1.0-rc.1 -m candidate >/dev/null
expect v0.1.0-rc.1 "$sha"
git init -q "$work/.git/foreign"
GIT_DIR="$work/.git/foreign/.git" GIT_WORK_TREE="$work/.git/foreign" expect v0.1.0-rc.1 "$sha"
touch untracked
expect "$dev.dirty" "$sha"
git add untracked
expect "$dev.dirty" "$sha"
git commit -qm 'after tag'
sha=$(git rev-parse HEAD)
expect "v0.1.0-rc.1+dev.${sha:0:12}" "$sha"
echo '1.0.0' > VERSION
expect "v1.0.0+dev.${sha:0:12}.dirty" "$sha"
for bad in '' 'v1.0.0' '1.0' '01.1.0' '1.0.0-rc.01' '1.0.0 extra' $'1.0.0\n2.0.0'; do
  printf '%s\n' "$bad" > VERSION
  if version >/dev/null 2>&1; then echo 'invalid VERSION accepted' >&2; exit 1; fi
done
echo 'Version selection checks passed'
