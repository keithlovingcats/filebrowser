#!/usr/bin/env bash
# Deploy (or upgrade) FileBrowser on the VPS from the image built on the Mac.
#
#   1. Put filebrowser-relay-linux-amd64.tar next to this script.
#   2. Run:  bash deploy.sh            (first run: also writes .env and config.yaml)
#   3. Upgrade later: copy the new tar over, run deploy.sh again.
#
# What it does: docker load the image, create $DATA_DIR, copy config.yaml there
# if missing, replace the old "filebrowser" container, start with compose, wait
# for the health check, print the generated admin password (first start only).
set -euo pipefail

cd "$(dirname "$0")"
IMAGE="filebrowser-relay:linux-amd64"
TAR="${TAR:-filebrowser-relay-linux-amd64.tar}"

say() { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
die() { printf '\033[1;31merror:\033[0m %s\n' "$*" >&2; exit 1; }

command -v docker >/dev/null 2>&1 || die "docker is not installed"
if docker compose version >/dev/null 2>&1; then COMPOSE="docker compose"; else COMPOSE="docker-compose"; fi
[ -f "$TAR" ] || die "$TAR is missing: copy it here first (built on the Mac by `make deploy`)"
[ -f docker-compose.yaml ] || die "docker-compose.yaml is missing: keep this directory together"
[ -f config.yaml ] || die "config.yaml is missing: keep this directory together"

if docker image inspect "$IMAGE" >/dev/null 2>&1; then
  say "image $IMAGE already loaded (loading $TAR again to be safe)"
fi
docker load -i "$TAR"

# Settings for compose; edit .env and rerun to change.
if [ ! -f .env ]; then
  cat > .env <<'EOF'
DATA_DIR=/root/app/filebrowser/data
FILES_DIR=/root/share
PORT=32330
TZ=Asia/Shanghai
EOF
  say "wrote .env (DATA_DIR, FILES_DIR, PORT, TZ) with defaults — edit and rerun to change"
fi
getenv() { grep "^$1=" .env | tail -1 | cut -d= -f2-; }
DATA_DIR="$(getenv DATA_DIR)"; FILES_DIR="$(getenv FILES_DIR)"; PORT="$(getenv PORT)"
[ -d "$FILES_DIR" ] || die "FILES_DIR=$FILES_DIR does not exist (edit .env)"
mkdir -p "$DATA_DIR"
if [ ! -f "$DATA_DIR/config.yaml" ]; then
  cp config.yaml "$DATA_DIR/config.yaml"
  say "wrote $DATA_DIR/config.yaml (edit freely, then: $COMPOSE restart)"
fi

# A container named "filebrowser" from elsewhere (the classic image, or a
# previous deploy from another directory) would block compose; ours is the
# one compose manages from this directory (its working_dir label).
if docker ps -a --format '{{.Names}}' | grep -qx filebrowser; then
  OURS="$(docker inspect -f '{{ index .Config.Labels "com.docker.compose.project.working_dir" }}' filebrowser 2>/dev/null || true)"
  if [ "$OURS" != "$PWD" ]; then
    say "replacing the existing container named filebrowser (image: $(docker inspect -f '{{.Config.Image}}' filebrowser))"
    docker rm -f filebrowser >/dev/null
  fi
fi

say "starting"
$COMPOSE up -d --force-recreate

say "waiting for http://127.0.0.1:$PORT/api/health"
for i in $(seq 1 60); do
  curl -sf -m 3 "http://127.0.0.1:$PORT/api/health" >/dev/null 2>&1 && break
  sleep 1
  [ "$i" = 60 ] && { docker logs filebrowser 2>&1 | tail -20; die "container did not become healthy"; }
done

echo
PASSWORD="$(docker logs filebrowser 2>&1 | grep 'Generated initial admin password' | tail -1 | awk '{print $NF}')"
if [ -n "$PASSWORD" ]; then
  printf '\033[1;33m    admin password (shown once): %s\033[0m\n' "$PASSWORD"
  say "user: admin — change the password in the UI"
else
  say "user: admin (password unchanged; set when the instance was first created)"
fi
say "ready: http://<vps-address>:$PORT   (data in $DATA_DIR, files in $FILES_DIR)"
say "logs: $COMPOSE logs -f   stop: $COMPOSE down"
