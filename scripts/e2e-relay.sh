#!/usr/bin/env bash
# End-to-end rehearsal of the relay feature against the real Linux artifact.
#
#   scripts/e2e-relay.sh                 # linux/arm64 inside Docker
#   PLATFORM=linux/amd64 scripts/e2e-relay.sh
#
# What it proves (todo.md T2, T16 and the "real large file" rehearsal):
#   * the VPS side runs the actual filebrowser-linux* binary in a container
#     with a 30 MB tmpfs as its source disk, downloading a ~69 MB public file
#     with a published SHA256 (2.2x the disk);
#   * every part is fetched through filebrowser's own download API to a
#     "local" folder, verified against the status hash, then confirmed;
#   * the file list shows a finished part immediately (real index refresh);
#   * disk usage on the small disk never exceeds one part;
#   * a second instance (the "Windows" role, here Linux too) merges the parts
#     through the API and the result matches the published SHA256.
#
# Requires: docker, network access, backend/dist/relay (built by build-relay.sh).
set -euo pipefail

cd "$(dirname "$0")/.."
PLATFORM="${PLATFORM:-linux/arm64}"
ARCH="${PLATFORM#*/}"
case "$ARCH" in
  amd64) VPS_BIN="filebrowser-linux" ;;
  *) VPS_BIN="filebrowser-linux-$ARCH" ;;
esac
if [ ! -f "backend/dist/relay/$VPS_BIN" ]; then
  echo "==> backend/dist/relay/$VPS_BIN missing, building"
  scripts/build-relay.sh >/dev/null
fi

# A public file with a published SHA256 (https://go.dev/dl/?mode=json). The
# direct dl.google.com host is reachable from inside containers on every
# network this was rehearsed on; the go.dev redirect in front of it was not.
FILE_URL="${FILE_URL:-https://dl.google.com/go/go1.22.5.linux-amd64.tar.gz}"
FILE_SHA256="${FILE_SHA256:-904b924d435eaea086515bc63235b192ea441bd8c9b198c507e85009e6e4c7f0}"
FILE_SIZE="${FILE_SIZE:-68972532}"
DISK_MB=30            # the file is more than twice this: T2's precondition
PART_MB=12            # 6 parts; the disk holds at most one of them
# Pick free host ports: a fixed port may already be taken on the machine running
# the rehearsal, and the health check would then silently hit that other service.
free_port() { python3 -I -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()'; }
VPS_PORT="${VPS_PORT:-$(free_port)}"
LOCAL_PORT="${LOCAL_PORT:-$(free_port)}"

# Under the repo (gitignored backend/dist): Docker shares /Users for sure, while a
# fresh /tmp path may not be shared and would be mounted as an empty directory.
WORK="$(mktemp -d "$PWD/backend/dist/e2e.XXXXXX")"
LOCAL="$WORK/local"
mkdir -p "$LOCAL"
VPS_C=relay-e2e-vps
LOCAL_C=relay-e2e-local
cleanup() {
  docker rm -f "$VPS_C" "$LOCAL_C" >/dev/null 2>&1 || true
  [ "${KEEP:-0}" = "1" ] || rm -rf "$WORK"
}
trap cleanup EXIT

json() { python3 -I -c 'import sys,json; d=json.load(sys.stdin); print(eval("d"+sys.argv[1]))' "$1"; }
# sha256sum is the Linux name, shasum -a 256 the macOS one; on Linux shasum only
# ships with perl, so minimal images lack it. Both print "<hash>  <file>".
sha256() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1"; else shasum -a 256 "$1"; fi | cut -d' ' -f1
}
fail() { echo "FAIL: $*" >&2; exit 1; }
vps_disk_usage() { docker exec "$VPS_C" du -sk /data | cut -f1; }

echo "==> starting VPS container ($VPS_BIN, ${DISK_MB} MB tmpfs as the source disk, host port $VPS_PORT)"
cat > "$WORK/vps.yaml" <<EOF
http:
  port: 8090
server:
  database:
    path: "/state/filebrowser.sqlite"
  cacheDir: "/state/cache"
  sources:
    - path: "/data"
      name: "vps"
auth:
  methods:
    noauth: true
EOF
docker run -d --name "$VPS_C" --platform "$PLATFORM" \
  -v "$PWD/backend/dist/relay/$VPS_BIN:/filebrowser:ro" \
  -v "$WORK/vps.yaml:/config.yaml:ro" \
  --tmpfs "/data:size=${DISK_MB}m,mode=1777" \
  -p "127.0.0.1:$VPS_PORT:8090" \
  alpine:3.20 /filebrowser -c /config.yaml >/dev/null

for i in $(seq 1 60); do
  curl -sf -m 3 "http://127.0.0.1:$VPS_PORT/api/health" >/dev/null 2>&1 && break
  sleep 1
  [ "$i" = 60 ] && { docker logs "$VPS_C" | tail -20; fail "VPS container did not come up (port $VPS_PORT)"; }
done
VPS="http://127.0.0.1:$VPS_PORT"

# Fail fast if the container cannot reach the upstream (e.g. a blocked network).
# `|| true` keeps set -e from exiting on an empty grep; the check below reports.
PROBE=$(docker exec "$VPS_C" wget -O /dev/null --timeout=30 --server-response --header="Range: bytes=0-0" "$FILE_URL" 2>&1 | grep -E 'HTTP/|timed out|bad address|not found' | head -3 || true)
grep -q ' 206 ' <<<"$PROBE" || fail "the container cannot fetch the upstream with a Range request: ${PROBE:-no response}"
EXPECT_TOTAL=$(python3 -I -c 'import math; print(math.ceil('"$FILE_SIZE"' / ('"$PART_MB"' * 1048576)))')
echo "==> creating the task ($(( FILE_SIZE / 1048576 )) MB file, ${PART_MB} MB parts, $EXPECT_TOTAL parts expected)"
START=$(curl -sf -X POST "$VPS/api/relay/start" -H 'Content-Type: application/json' \
  -d "{\"url\":\"$FILE_URL\",\"source\":\"vps\",\"dir\":\"/relay\",\"chunkSizeMB\":$PART_MB,\"reserveMB\":0}")
TOTAL=$(json '["total"]' <<<"$START")
[ "$TOTAL" = "$EXPECT_TOTAL" ] || fail "expected $EXPECT_TOTAL parts, got $TOTAL ($START)"
echo "    total=$TOTAL size=$(json '["size"]' <<<"$START")"

for part in $(seq 1 "$TOTAL"); do
  echo "==> part $part/$TOTAL"
  if [ "$part" = 1 ]; then
    curl -sf -X POST "$VPS/api/relay/next" >/dev/null || fail "next"
  fi
  # Wait for the part to finish (the previous confirm starts the next one).
  deadline=$(( $(date +%s) + 1800 ))
  while :; do
    ST=$(curl -sf -m 10 "$VPS/api/relay/status")
    STATE=$(json '["state"]' <<<"$ST")
    [ "$STATE" = ready ] && break
    [ "$STATE" = error ] && fail "part $part failed: $(json '["error"]' <<<"$ST")"
    [ "$(date +%s)" -gt "$deadline" ] && fail "timed out waiting for part $part (state=$STATE)"
    sleep 3
  done
  PART_NAME=$(json '["currentPart"]["fileName"]' <<<"$ST")
  PART_SHA=$(json '["currentPart"]["sha256"]' <<<"$ST")
  [ "$(json '["current"]' <<<"$ST")" = "$part" ] || fail "status says part $(json '["current"]' <<<"$ST"), expected $part"

  # T16: the finished part must show up in the file listing right away.
  LISTING=$(curl -sf "$VPS/api/resources?source=vps&path=/relay")
  grep -q "\"$PART_NAME\"" <<<"$LISTING" || fail "$PART_NAME is not in the listing right after it finished"
  grep -q '\.tmp"' <<<"$LISTING" && fail "a .tmp file is still listed after the part finished"

  # T2: the small disk holds at most this one part.
  USED_KB=$(vps_disk_usage)
  [ "$USED_KB" -le $(( PART_MB * 1024 + 2048 )) ] || fail "disk usage ${USED_KB} KB exceeds one part"
  echo "    ready: $PART_NAME, disk usage $(( USED_KB / 1024 )) MB"

  # Fetch the part to the "local" machine through filebrowser's download API.
  curl -sf -o "$LOCAL/$PART_NAME" "$VPS/api/resources/download?source=vps&file=/relay/$PART_NAME" || fail "download $PART_NAME"
  GOT=$(sha256 "$LOCAL/$PART_NAME")
  [ "$GOT" = "$PART_SHA" ] || fail "$PART_NAME hash mismatch after download"
  echo "    downloaded and verified: $GOT"

  curl -sf -X POST "$VPS/api/relay/confirm" -H 'Content-Type: application/json' \
    -d "{\"startNext\":$([ "$part" -lt "$TOTAL" ] && echo true || echo false)}" >/dev/null || fail "confirm $part"
done

ST=$(curl -sf "$VPS/api/relay/status")
[ "$(json '["state"]' <<<"$ST")" = finished ] || fail "not finished: $ST"
MANIFEST=$(json '["name"]' <<<"$ST").manifest.json
curl -sf -o "$LOCAL/$MANIFEST" "$VPS/api/resources/download?source=vps&file=/relay/$MANIFEST" || fail "download manifest"
LEFT=$(vps_disk_usage)
echo "==> VPS side finished; $LEFT KB left on the small disk (manifest only)"
[ "$LEFT" -le 64 ] || fail "more than the manifest is left on the VPS disk"

echo "==> starting the local instance and merging"
cat > "$WORK/local.yaml" <<EOF
http:
  port: 8091
server:
  database:
    path: "/state/filebrowser.sqlite"
  cacheDir: "/state/cache"
  sources:
    - path: "/parts"
      name: "local"
auth:
  methods:
    noauth: true
EOF
docker run -d --name "$LOCAL_C" --platform "$PLATFORM" \
  -v "$PWD/backend/dist/relay/$VPS_BIN:/filebrowser:ro" \
  -v "$WORK/local.yaml:/config.yaml:ro" \
  -v "$LOCAL:/parts" \
  -p "127.0.0.1:$LOCAL_PORT:8091" \
  alpine:3.20 /filebrowser -c /config.yaml >/dev/null
for i in $(seq 1 60); do
  curl -sf -m 3 "http://127.0.0.1:$LOCAL_PORT/api/health" >/dev/null 2>&1 && break
  sleep 1
  [ "$i" = 60 ] && { docker logs "$LOCAL_C" | tail -20; fail "local container did not come up (port $LOCAL_PORT)"; }
done
PARTS_JSON=$(cd "$LOCAL" && ls *.part* | sed 's/.*/"&"/' | paste -sd, -)
MERGE=$(curl -sf -X POST "http://127.0.0.1:$LOCAL_PORT/api/relay/merge" -H 'Content-Type: application/json' \
  -d "{\"source\":\"local\",\"dir\":\"/\",\"parts\":[$PARTS_JSON],\"outputName\":\"go.tar.gz\"}")
MERGE_ID=$(json '["id"]' <<<"$MERGE")
deadline=$(( $(date +%s) + 600 ))
while :; do
  MS=$(curl -sf -m 10 "http://127.0.0.1:$LOCAL_PORT/api/relay/merge/status?id=$MERGE_ID")
  MSTATE=$(json '["state"]' <<<"$MS")
  [ "$MSTATE" = running ] || break
  [ "$(date +%s)" -gt "$deadline" ] && fail "merge timed out"
  sleep 1
done
[ "$MSTATE" = done ] || fail "merge ended in $MSTATE: $MS"
FINAL=$(sha256 "$LOCAL/go.tar.gz")
echo "    merged: $(json '["outputName"]' <<<"$MS") $(json '["totalBytes"]' <<<"$MS") bytes, $FINAL"
[ "$FINAL" = "$FILE_SHA256" ] || fail "merged file does not match the published SHA256"

echo
echo "PASS: $TOTAL parts of a $(( FILE_SIZE / 1048576 )) MB file relayed through a ${DISK_MB} MB disk; merged file matches the published SHA256"
