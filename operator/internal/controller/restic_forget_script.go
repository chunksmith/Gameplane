package controller

const forgetScript = `set -uf
set -- ${FORGET_SNAPSHOT_ID:-}
[ $# -gt 0 ] || { echo "no snapshot id" >&2; exit 2; }
for id do
  case $id in *[!0-9a-f]*) echo "invalid snapshot id: $id" >&2; exit 2 ;; esac
  [ "${#id}" -ge 8 ] && [ "${#id}" -le 64 ] || { echo "invalid snapshot id: $id" >&2; exit 2; }
done
restic unlock || true
restic forget "$@" --retry-lock ` + resticRetryLock + ` ` + resticStuckRequestTimeout + ` || exit $?
restic list snapshots --retry-lock ` + resticRetryLock + ` ` + resticStuckRequestTimeout + ` > /tmp/snapshots || exit $?
for id do
  if grep -q "^$id" /tmp/snapshots; then
    echo "snapshot $id still present" >&2
    exit 1
  fi
done
`
