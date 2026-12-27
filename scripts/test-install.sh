#!/usr/bin/env bash
# Check the prospective checkout and parse Compose without loading .env
# or starting a service. Never print the interpolated configuration.
set -euo pipefail
cd "$(dirname "$0")/.."
failures=0
fail() { printf 'FAIL %s\n' "$1" >&2; failures=$((failures+1)); }

tracked=$(git ls-files -- 'sites/manual/*.caddy' 'sites/generated/*.caddy')
[[ -z $tracked ]] || fail 'fresh checkout contains active tenant routes'
[[ -z $(git ls-files -- docs/verification/) ]] || fail 'fresh checkout contains local deployment records'
for path in sites/manual/test.caddy sites/generated/test.caddy docs/verification/test.md; do
  git check-ignore -q --no-index "$path" || fail "runtime file would be tracked: $path"
done
for path in sites/manual/ sites/generated/ docs/verification/; do
  grep -Fxq "$path" .rsyncignore || fail "local files could be deployed: $path"
done
grep -Fxq '.env.*.local' .rsyncignore || fail 'local environment overrides could be deployed'

unset DB_PASSWORD PORTCULLIS_PASSCODE PORTCULLIS_SESSION_SECRET
compose=(docker compose --env-file .env.example -f docker-compose.yml)
if "${compose[@]}" config --quiet 2>/dev/null; then
  fail 'unchanged example credentials accepted'
fi

DB_PASSWORD=$(openssl rand -hex 32)
PORTCULLIS_PASSCODE=$(openssl rand -hex 24)
PORTCULLIS_SESSION_SECRET=$(openssl rand -hex 32)
export DB_PASSWORD PORTCULLIS_PASSCODE PORTCULLIS_SESSION_SECRET
for key in DB_PASSWORD PORTCULLIS_PASSCODE PORTCULLIS_SESSION_SECRET; do
  if (unset "$key"; "${compose[@]}" config --quiet 2>/dev/null); then
    fail "missing $key accepted"
  fi
  if (export "$key="; "${compose[@]}" config --quiet 2>/dev/null); then
    fail "empty $key accepted"
  fi
done
"${compose[@]}" config --quiet
"${compose[@]}" --profile backup config --quiet
((failures == 0))
echo 'Clean-install checks passed'

# Check the actual interpolated build arguments for each project image.
export PORTCULLIS_BUILD_VERSION=v1.2.3-rc.4 PORTCULLIS_BUILD_REVISION=0123456789abcdef
export DB_USER=install_test
check_builds() {
  python3 -c '
import json, os, sys
project = json.load(sys.stdin)
services = project["services"]
if services["control_plane"]["image"] != services["migrate"]["image"]:
    sys.exit("migrate must use the control plane image")
if project["name"] == "portcullis-test-smoke" and not services["control_plane"]["image"].startswith(project["name"] + "-"):
    sys.exit("smoke image must be scoped to the compose project")
for name in sys.argv[1:]:
    args = services[name]["build"].get("args", {})
    for key in ("PORTCULLIS_BUILD_VERSION", "PORTCULLIS_BUILD_REVISION"):
        if args.get(key) != os.environ[key]:
            sys.exit(f"{name} missing {key}")
' "$@"
}
"${compose[@]}" --profile backup config --format json | check_builds caddy migrate control_plane backup
docker compose --env-file /dev/null -p portcullis-test-smoke -f docker-compose.smoke.yml config --format json | check_builds migrate control_plane
echo 'Compose build metadata checks passed'
