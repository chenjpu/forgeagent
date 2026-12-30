#!/usr/bin/env bash
set -euo pipefail

# Run one Renovate pass for all Gitea repositories accessible to the token.
# Designed for cron/systemd timer or manual execution (single pass, container removed after run).

ENV_FILE="${RENOVATE_ENV_FILE:-/etc/forgeagent/renovate.env}"
if [[ -f "$ENV_FILE" ]]; then
  set -a
  # shellcheck disable=SC1090
  . "$ENV_FILE"
  set +a
fi

: "${RENOVATE_TOKEN:?RENOVATE_TOKEN is required (dedicated Renovate Gitea bot PAT)}"
export RENOVATE_TOKEN

if ! command -v docker >/dev/null 2>&1; then
  echo "renovate: docker command not found" >&2
  exit 1
fi

ENDPOINT="${RENOVATE_ENDPOINT:-https://git.hgci.io}"
AUTODISCOVER="${RENOVATE_AUTODISCOVER:-true}"
AUTODISCOVER_FILTER="${RENOVATE_AUTODISCOVER_FILTER:-}"
ONBOARDING="${RENOVATE_ONBOARDING:-false}"
IMAGE="${RENOVATE_IMAGE:-renovate/renovate:latest}"
CACHE_VOLUME="${RENOVATE_CACHE_VOLUME:-forgeagent-renovate-cache}"
LOG_LEVEL="${RENOVATE_LOG_LEVEL:-info}"
DRY_RUN="${RENOVATE_DRY_RUN:-}"
NAME="${RENOVATE_CONTAINER_NAME:-forgeagent-renovate}"

# Prevent overlapping runs when invoked by cron.
if command -v flock >/dev/null 2>&1; then
  LOCK_FILE="${RENOVATE_LOCK_FILE:-/tmp/forgeagent-renovate.lock}"
  exec 9>"$LOCK_FILE"
  if ! flock -n 9; then
    echo "renovate: another run is active ($LOCK_FILE), skipping"
    exit 0
  fi
fi

# NOTE: RENOVATE_TOKEN is passed via `-e VAR` (inherited from the exported host env)
# rather than `-e VAR=value`, so the secret does not appear in the host process argv.
args=(
  --rm
  --name "$NAME"
  -e RENOVATE_TOKEN
  -e RENOVATE_PLATFORM=gitea
  -e "RENOVATE_ENDPOINT=$ENDPOINT"
  -e "RENOVATE_AUTODISCOVER=$AUTODISCOVER"
  -e "RENOVATE_ONBOARDING=$ONBOARDING"
  -e "RENOVATE_LOG_LEVEL=$LOG_LEVEL"
  -v "$CACHE_VOLUME:/tmp/renovate"
)

if [[ -n "$AUTODISCOVER_FILTER" ]]; then
  args+=(-e "RENOVATE_AUTODISCOVER_FILTER=$AUTODISCOVER_FILTER")
fi

if [[ -n "$DRY_RUN" ]]; then
  args+=(-e "RENOVATE_DRY_RUN=$DRY_RUN")
fi

# Optional extra CA bundle for internal HTTPS Gitea instances.
if [[ -n "${RENOVATE_CA_CERT:-}" ]]; then
  if [[ ! -f "$RENOVATE_CA_CERT" ]]; then
    echo "renovate: RENOVATE_CA_CERT not found: $RENOVATE_CA_CERT" >&2
    exit 1
  fi
  args+=(
    -v "$RENOVATE_CA_CERT:/etc/ssl/certs/renovate-extra-ca.pem:ro"
    -e NODE_EXTRA_CA_CERTS=/etc/ssl/certs/renovate-extra-ca.pem
  )
fi

# Optional proxy passthrough.
if [[ -n "${HTTPS_PROXY:-}${HTTP_PROXY:-}${NO_PROXY:-}" ]]; then
  for proxy_var in HTTPS_PROXY HTTP_PROXY NO_PROXY; do
    if [[ -n "${!proxy_var:-}" ]]; then
      args+=(-e "$proxy_var")
      export "$proxy_var"
    fi
  done
fi

exec docker run "${args[@]}" "$IMAGE" "$@"
