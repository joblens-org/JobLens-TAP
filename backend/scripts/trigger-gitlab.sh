#!/usr/bin/env sh
set -eu

ref="${1:-${DEPLOY_REF:-main}}"
gitlab_url="${GITLAB_URL:-}"
project_id="${GITLAB_PROJECT_ID:-}"
token="${GITLAB_TOKEN:-${DEPLOY_TRIGGER_TOKEN:-}}"

if [ -z "$gitlab_url" ]; then
  echo "GITLAB_URL is required" >&2
  exit 1
fi

if [ -z "$project_id" ]; then
  echo "GITLAB_PROJECT_ID is required" >&2
  exit 1
fi

if [ -z "$token" ]; then
  echo "GITLAB_TOKEN or DEPLOY_TRIGGER_TOKEN is required" >&2
  exit 1
fi

api_url="${gitlab_url%/}/api/v4/projects/${project_id}/trigger/pipeline"
set --

if [ -n "${TRIGGER_VARS:-}" ]; then
  while IFS='=' read -r key value; do
    [ -n "$key" ] || continue
    set -- "$@" --form "variables[$key]=$value"
  done <<EOF
$TRIGGER_VARS
EOF
fi

curl --fail --show-error --silent --request POST \
  --form "token=$token" \
  --form "ref=$ref" \
  "$@" \
  "$api_url"
