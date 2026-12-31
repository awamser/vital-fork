#!/bin/bash
# Exercise both paths without a Fly session, network access or provider calls.
set -euo pipefail
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
export PATH="$tmp:$PATH" LOG="$tmp/steps"
cat > "$tmp/fly" <<'FAKE'
#!/bin/bash
set -eu
echo "$*" >> "$LOG"
case "$*" in
 'auth whoami') ;;
 'sprites list --quiet') echo vital-agent; echo "${EXISTING:-}" ;;
 'sprites create vital-fork-template '*|'sprites config update '*|'sprites file push '*) ;;
 'sprites exec '*)
  case "$*" in
    *'-- uname -m') echo x86_64 ;;
    *'-- test -s '*) exit 1 ;;
    *'--stdin -- '*) [[ "$*" == *'-s vital-agent '* ]] && [[ $(cat) == fm2_test ]] ;;
    *'check-isolation') [[ "$*" == *'-s vital-fork-template '* ]] ;;
    *' reset') [[ "$*" == *'-s vital-agent '* ]] ;;
    *'-- test ! -e '*/data/reset) [[ ${KEPT:-0} == 0 ]] ;;
    *' setup') [[ ${DENY:-0} == 0 ]] ;;
    *' verify')
      if [[ ${FAIL_VERIFY:-0} == 2 ]]; then echo "Run 0123456789ab · 5/5 verified reviews · synthesis false"; exit 1; fi
      [[ "$*" == *'-s vital-agent '* && ${FAIL_VERIFY:-0} == 0 ]] ;;
    *'-- test -f '*|*'-- mkdir '*|*'-- touch '*|*'-- sh -c'*) ;;
    *) exit 3 ;;
  esac ;;
 'tokens create sprites '*) echo fm2_test ;;
 'sprites services logs vital-agent http --no-tail')
   echo "unrelated output"
   echo "Replay request failed checkpoint mismatch"
   echo "Synthesis unavailable 0123456789ab OpenAI synthesize validation: Conflict: missing citations" ;;
 'sprites services register vital-agent http '*|'sprites services restart vital-agent http'|'sprites url vital-agent') ;;
 *) exit 4 ;;
esac
FAKE
chmod 700 "$tmp/fly"
bash scripts/deploy.sh deploy >/dev/null
grep -q 'services register .*--port 8080 .*vitalfork serve' "$LOG"
grep -q -- '--name-prefix vital-fork-' "$LOG"
grep -q 'vitalfork verify' "$LOG"
# Pinecone is repopulated first, then SQLite is reset by the restarted service.
order=$(grep -oE 'vitalfork (setup|reset|verify)$|services restart' "$LOG" | tr '\n' ' ')
[[ $order == 'vitalfork setup vitalfork reset services restart vitalfork verify ' ]]
if grep -qE 'fm2_test|--url-auth public' "$LOG"; then exit 1; fi
: >"$LOG"
if FAIL_VERIFY=1 bash scripts/deploy.sh verify >"$tmp/status" 2>&1; then exit 1; fi
grep -q 'checkpoint mismatch' "$tmp/status"
if FAIL_VERIFY=2 bash scripts/deploy.sh verify >"$tmp/status" 2>&1; then exit 1; fi
grep -q 'Conflict: missing citations' "$tmp/status"
if grep -q 'checkpoint mismatch' "$tmp/status"; then exit 1; fi
if grep -q 'unrelated output' "$tmp/status" || grep -Eq ' setup|register|create sprites' "$LOG"; then exit 1; fi
: >"$LOG"
if EXISTING=vital-fork-template DENY=1 bash scripts/deploy.sh deploy >/dev/null; then exit 1; fi
if grep -Eq 'services register|tokens create|sprites create|vitalfork reset' "$LOG"; then exit 1; fi
if EXISTING=vital-fork-template KEPT=1 bash scripts/deploy.sh deploy >/dev/null 2>&1; then exit 1; fi
if EXISTING=vital-fork-worker-old bash scripts/deploy.sh deploy >/dev/null 2>&1; then exit 1; fi
echo 'PASS deployment rehearsal with fake Fly CLI'
# Exercise the installer itself, including an upload without executable bits.
if ! command -v sha256sum >/dev/null; then
  printf '%s\n' '#!/bin/sh' 'exec shasum -a 256 "$@"' >"$tmp/sha256sum"
  chmod 700 "$tmp/sha256sum"
fi
printf '%s\n' '#!/bin/sh' 'test "$1" = check-runtime' >"$tmp/upload"
chmod 600 "$tmp/upload"
digest=$(shasum -a 256 "$tmp/upload"|awk '{print $1}')
sh scripts/install-sprite.sh "$tmp/upload" "$tmp/app" "$digest"
"$tmp/app" check-runtime
printf bad >"$tmp/upload"
if sh scripts/install-sprite.sh "$tmp/upload" "$tmp/app" "$digest" >/dev/null; then exit 1; fi
"$tmp/app" check-runtime
echo "PASS install, executable check and rejection of damaged upload"
