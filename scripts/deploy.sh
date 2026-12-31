#!/bin/bash
# Deploy from a signed-in workstation. No workstation process survives deployment.
set -euo pipefail
cd "$(dirname "$0")/.."
export FLY_ORG=${FLY_ORG:-personal}
agent=vital-agent
template=vital-fork-template
dir=/home/sprite/.vitalfork-investigators
binary=$dir/vitalfork
fail() { echo "$*" >&2; exit 1; }
remote() {
  local sprite=$1
  shift
  fly sprites exec -s "$sprite" --no-port-forward --no-stdin -- "$@"
}
verify() {
  local result run_id
  fly sprites url "$agent"
  echo "Verifying one billable five-Sprite investigation and saved replay"
  if ! result=$(remote "$agent" "$binary" verify 2>&1); then
    printf '%s\n' "$result" >&2
    run_id=$(sed -nE 's/^Run ([0-9a-f]{12}) .*/\1/p' <<<"$result" | tail -1)
    if [[ -n "$run_id" ]]; then
      echo "Service diagnostics for run $run_id" >&2
    else
      echo "Recent VitalFork service errors (may include earlier runs)" >&2
    fi
    fly sprites services logs "$agent" http --no-tail |
      grep -E 'Replay request failed|Review unavailable|Synthesis unavailable|Draft correction|Fork ownership unconfirmed|Inspect worker cleanup' |
      grep -F "$run_id" |
      tail -12 >&2 || true
    return 1
  fi
  printf '%s\n' "$result"
}
case ${1:-} in
  verify) verify; exit ;;
  deploy) ;;
  *) fail "Use make deploy or make verify" ;;
esac
echo "Deploying VitalFork in $FLY_ORG. Fly, Pinecone and OpenAI usage may incur charges."
fly auth whoami >/dev/null
names=$(fly sprites list --quiet)
grep -Fxq "$agent" <<<"$names" || fail "$agent is missing in $FLY_ORG"
if grep -q '^vital-fork-worker-' <<<"$names"; then
  fail "Check outstanding VitalFork workers before deploying. No workers were deleted."
fi
# Reserve the namespace before granting control over it.
if grep '^vital-fork-' <<<"$names" | grep -vx "$template"; then
  fail "The vital-fork- prefix must be dedicated to the template and temporary workers"
fi
if grep -Fxq "$template" <<<"$names"; then
  remote "$template" test -f "$dir/managed-v1" || fail "Existing template lacks the ownership marker"
else
  fly sprites create "$template" --skip-console --label app:vitalfork --idle-timeout 5m --yes
  remote "$template" mkdir -p "$dir"
  remote "$template" touch "$dir/managed-v1"
fi
installer=$(cat scripts/install-sprite.sh)
for name in "$template" "$agent"; do
  echo "Installing and testing on $name"
  fly sprites config update "$name" --url-auth sprite --yes
  remote "$name" mkdir -p "$dir"
  case $(remote "$name" uname -m) in
    x86_64) arch=amd64 ;;
    aarch64|arm64) arch=arm64 ;;
    *) fail "Unknown CPU on $name" ;;
  esac
  file=bin/vitalfork-linux-$arch
  digest=$(shasum -a 256 "$file" | awk '{print $1}')
  upload="$dir/upload-$$-$RANDOM"
  fly sprites file push -s "$name" "$file" "$upload"
  remote "$name" sh -c "$installer" install-sprite "$upload" "$binary" "$digest"
  if [[ $name == "$template" ]]; then remote "$name" "$binary" check-isolation; fi
done

remote "$agent" sh -c 'command -v sqlite3 >/dev/null || { echo "Install sqlite3 on vital-agent before setup" >&2; exit 1; }'
echo "Checking agent connectors and preparing the Pinecone index"
remote "$agent" "$binary" setup

# Only a narrowed, expiring credential travels through stdin. No secrets in
# argv, deployment logs, service configuration, the browser or the template.
if [[ ${RENEW_CONTROLLER:-0} == 1 ]] || ! remote "$agent" test -s "$dir/controller.token"; then
  fly tokens create sprites --org "$FLY_ORG" --name "VitalFork-$(date +%s)" \
    --expiry 168h --max-sprites 250 --name-prefix vital-fork- \
    --sprite '*=read,exec,start,checkpoint,fork,create,destroy' |
    fly sprites exec -s "$agent" --no-port-forward --stdin -- sh -ceu '
      umask 077
      token=$(cat)
      case "$token" in fm2_?*) ;; *) exit 1 ;; esac
      dest="$1/controller.token"
      tmp=$(mktemp "$dest.XXXXXX")
      printf "%s" "$token" >"$tmp"
      mv -f "$tmp" "$dest"
    ' controller "$dir"
fi
# Pinecone is ready. The next service start replaces the SQLite database.
remote "$agent" "$binary" reset
fly sprites services register "$agent" http --port 8080 --cwd "$dir" --restart always -- "$binary" serve
fly sprites services restart "$agent" http
remote "$agent" sh -ceu '
  for i in $(seq 1 45); do
    if curl -fsS --max-time 3 http://127.0.0.1:8080/healthz 2>/dev/null | grep -qx vitalfork-ready; then exit 0; fi
    sleep 2
  done
  echo "Dashboard failed its readiness check. Inspect the http service logs." >&2
  exit 1
'
remote "$agent" test ! -e "$dir/data/reset" || fail "The service started without resetting SQLite"
echo "PASS SQLite reset"
verify
