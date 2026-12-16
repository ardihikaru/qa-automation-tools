#!/usr/bin/env bash
# Deploy / update qa-automation on app-host. Run ON app-host:
#   deploy.sh              # pull current branch (ff-only) and deploy; fails if pull fails
#   deploy.sh <sha|tag>    # ROLLBACK / pin: deploy exactly that commit (detached HEAD)
#   deploy.sh --branch b   # roll forward: return to branch b, pull, deploy
#   NO_PULL=1 deploy.sh    # deploy the checked-out branch as-is (code shipped via git bundle)
#   QATOOL_INSTANCE=<name> deploy.sh ...   # a second, independent instance from the same checkout:
#       env file .env.<name>, compose project qa-automation-<name>, images :<name>,
#       log deploys.<name>.log. Unset = the default instance (.env.prod, qa-automation, :latest).
# Every deploy is appended to deploy/qa-tool/deploys.log (find the previous sha there).
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO="$(cd "$HERE/../.." && pwd)"
INSTANCE="${QATOOL_INSTANCE:-}"
if [[ -n "$INSTANCE" ]]; then
  [[ "$INSTANCE" =~ ^[a-z][a-z0-9-]{0,20}$ ]] || { echo "QATOOL_INSTANCE must match ^[a-z][a-z0-9-]{0,20}$"; exit 1; }
  ENV_FILE="$HERE/.env.$INSTANCE"
  export QATOOL_ENV_FILE=".env.$INSTANCE" QATOOL_IMAGE_TAG="$INSTANCE"
  COMPOSE=(docker compose -p "qa-automation-$INSTANCE" -f "$HERE/docker-compose.prod.yml")
  LOCAL_OVERRIDE="$HERE/docker-compose.$INSTANCE.local.yml"
  LOG="$HERE/deploys.$INSTANCE.log"
else
  ENV_FILE="$HERE/.env.prod"
  COMPOSE=(docker compose -f "$HERE/docker-compose.prod.yml")
  LOCAL_OVERRIDE="$HERE/docker-compose.local.yml"
  LOG="$HERE/deploys.log"
fi
if [[ -f "$LOCAL_OVERRIDE" ]]; then
  echo "using local compose override: $(basename "$LOCAL_OVERRIDE")"
  COMPOSE+=(-f "$LOCAL_OVERRIDE")
fi
COMPOSE+=(--env-file "$ENV_FILE")

[[ -f "$ENV_FILE" ]] || { echo "missing $ENV_FILE (copy .env.prod.example)"; exit 1; }
[[ "$(stat -c %a "$ENV_FILE")" == "600" ]] || chmod 600 "$ENV_FILE"

cd "$REPO"
case "${1:-}" in
  --branch)
    git fetch --quiet origin
    git checkout --quiet "${2:?usage: deploy.sh --branch <name>}"
    git pull --ff-only --quiet
    ;;
  "")
    if ! git symbolic-ref -q HEAD >/dev/null; then
      echo "ERROR: HEAD is detached at $(git rev-parse --short HEAD) (previous rollback)."
      echo "       Roll forward with: deploy.sh --branch main   (or deploy.sh <sha> to stay pinned)"
      exit 1
    fi
    if [[ "${NO_PULL:-}" == "1" ]]; then
      echo "NO_PULL=1: deploying the checked-out branch without pulling"
    else
      git pull --ff-only --quiet || { echo "ERROR: git pull --ff-only failed; resolve, deploy an explicit <sha>, or NO_PULL=1 for bundle-shipped code"; exit 1; }
    fi
    ;;
  *)
    git fetch --quiet origin || true
    git checkout --quiet "$1"
    ;;
esac
SHA="$(git rev-parse --short=7 HEAD)"
REF="$(git symbolic-ref -q --short HEAD || echo detached)"
echo "deploying $SHA ($REF)"
# Baked into both images: /health reports it as "commit", the dashboard shows it in the sidebar.
GIT_SHA="$SHA"
[[ -z "$(git status --porcelain --untracked-files=no -- ai-backend dashboard)" ]] || GIT_SHA="$SHA-dirty"
BUILD_TIME="$(date -u +%FT%TZ)"
export GIT_SHA BUILD_TIME

"${COMPOSE[@]}" up -d --build --remove-orphans
docker image prune -f >/dev/null

# shellcheck disable=SC1090
source <(grep -E '^QATOOL_(BIND_IP|PORT)=' "$ENV_FILE")
BASE="http://${QATOOL_BIND_IP:-127.0.0.1}:${QATOOL_PORT:-8140}"

# Health gate: liveness is not enough. The DB must be connected (otherwise cookie auth
# is DISABLED and the API is open) and an anonymous /api call must be rejected.
ok=""
for _ in $(seq 1 30); do
  if out="$(curl -fsS -m 5 "$BASE/health" 2>/dev/null)"; then
    # Also wait for the NEW backend: its /health must report the commit just built.
    if [[ "$out" == *'"database":"connected"'* && "$out" == *"\"commit\":\"$GIT_SHA\""* ]]; then ok=1; break; fi
  fi
  sleep 2
done
auth_code="$(curl -s -o /dev/null -m 5 -w '%{http_code}' "$BASE/api/auth/me" || true)"
echo "health: ${out:-<none>}"
echo "anonymous /api/auth/me: $auth_code"

if [[ -n "$ok" && "$auth_code" == "401" ]]; then
  [[ "$out" == *'"ai":"ok"'* ]] || echo "warn: ai-manager not ok (AI features degraded, deploy kept)"
  [[ "$out" == *'"executor":"ok"'* ]] || echo "warn: playwright-executor not ok (QA/docs jobs will fail or simulate, deploy kept; see deploy/playwright-executor)"
  echo "$(date -u +%FT%TZ) $SHA $REF OK" >> "$LOG"
  exit 0
fi

echo "DEPLOY GATE FAILED (database must be connected, /health must report commit $GIT_SHA, and /api/auth/me must be 401)"
echo "$(date -u +%FT%TZ) $SHA $REF FAILED" >> "$LOG"
"${COMPOSE[@]}" ps
"${COMPOSE[@]}" logs --tail 50 backend
echo "Roll back with: deploy.sh <last OK sha from $LOG>"
exit 1
