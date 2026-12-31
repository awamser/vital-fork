#!/bin/sh
# Run as the Sprite user. The file service may own the incoming upload.
set -eu
umask 077
upload=$1
dest=$2
expected=$3
stage=
fail() {
    printf '%s\n' "$1"
    exit 1
}
cleanup() {
    rm -f "$upload" || :
    if [ -n "$stage" ]; then
        rm -f "$stage/vitalfork" || :
        rmdir "$stage" || :
    fi
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
stage=$(mktemp -d "$dest.stage.XXXXXXXX") || fail staging
candidate=$stage/vitalfork
install -m 700 "$upload" "$candidate" || fail copy
sum=$(sha256sum "$candidate") || fail checksum
[ "${sum%% *}" = "$expected" ] || fail checksum
"$candidate" check-runtime || fail execution
[ ! -d "$dest" ] || fail destination
mv -f "$candidate" "$dest" || fail destination
