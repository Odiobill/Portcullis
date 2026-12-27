#!/bin/sh
# From the project root, run a build with one consistent source identity.
set -eu
base=$(awk '
  NR != 1 || !/^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-rc\.[1-9][0-9]*)?$/ {exit 1}
  {print "v" $0}
  END {if (NR != 1) exit 1}
' VERSION) || { echo 'Expected VERSION to contain X.Y.Z or X.Y.Z-rc.N' >&2; exit 1; }

# Build the checkout in this directory even when invoked from a Git hook.
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR GIT_NAMESPACE \
    GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES
# A source copy without .git must not inherit a parent repository's identity.
revision=unknown
version="$base+dev.unknown"
if [ -e .git ] && command -v git >/dev/null 2>&1 && head=$(git rev-parse --verify HEAD 2>/dev/null); then
    revision=$head
    version="$base+dev.$(printf '%.12s' "$head")"
    changes=$(git --no-optional-locks status --porcelain --untracked-files=normal)
    ref="refs/tags/$base"
    if [ -n "$changes" ]; then
        version="$version.dirty"
    elif [ "$(git cat-file -t "$ref" 2>/dev/null)" = tag ] &&
         [ "$(git rev-parse --verify "$ref^{commit}")" = "$head" ]; then
        version=$base
    fi
fi
export PORTCULLIS_BUILD_VERSION="$version" PORTCULLIS_BUILD_REVISION="$revision"
exec "$@"
