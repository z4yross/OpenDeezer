#!/usr/bin/env bash
# Deploys odrelay (the Connect relay) to the Raspberry Pi.
#
# Run from the repository root on the build machine (Git Bash works):
#   PI=user@pi-host PI_DIR=server ./packaging/odrelay/deploy.sh
#
# PI_DIR is the compose project directory on the Pi, relative to the remote
# home or absolute (default: server). It is passed quoted, so "~" is not
# expanded: write it relative instead. The Pi's Docker must use BuildKit
# (the default since Docker 23).
#
# What it does: cross-compiles a static linux/arm64 binary here (no Docker or
# emulation needed locally), copies it with the Dockerfile to $PI:$PI_DIR/odrelay,
# builds the tiny "prebuilt" image there and (re)starts the odrelay service of
# the compose project in $PI_DIR.
#
# One-time setup on the Pi, by hand (see README.md next to this script):
#   1. add the service of compose.snippet.yml to $PI_DIR's compose file;
#   2. add the ingress rule of cloudflared-ingress.snippet.yml to the
#      cloudflared config, above the catch-all, and restart cloudflared;
#   3. route the hostname to the tunnel:  cloudflared tunnel route dns home connect.z4yross.com
#      (or a CNAME connect -> <tunnel-id>.cfargotunnel.com in the dashboard).
set -euo pipefail

: "${PI:?set PI=user@host of the Raspberry Pi}"
PI_DIR="${PI_DIR:-server}"
case "$PI_DIR" in
  *$'\n'*|'') echo "invalid PI_DIR" >&2; exit 1 ;;
esac
Q_DIR="$(printf '%q' "$PI_DIR")"
OUT="$(mktemp -d)"
trap 'rm -rf "$OUT"' EXIT

echo "==> building odrelay for linux/arm64"
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o "$OUT/odrelay" ./cmd/odrelay
cp packaging/odrelay/Dockerfile "$OUT/Dockerfile"

echo "==> copying to $PI:$PI_DIR/odrelay"
ssh "$PI" "mkdir -p -- $Q_DIR/odrelay"
scp -q "$OUT/odrelay" "$OUT/Dockerfile" "$PI:$Q_DIR/odrelay/"

echo "==> building the image and restarting the service"
ssh "$PI" "set -e
  cd -- $Q_DIR/odrelay
  DOCKER_BUILDKIT=1 docker build -q --target prebuilt -t odrelay:latest .
  cd -- $Q_DIR
  if docker compose config --services | grep -qx odrelay; then
    docker compose up -d odrelay
  else
    echo 'odrelay is not in the compose file yet: add compose.snippet.yml, then run: docker compose up -d odrelay'
  fi"

echo "==> health"
ssh "$PI" "sleep 2; docker exec odrelay /odrelay -healthcheck http://127.0.0.1:8790/healthz && echo relay ok; docker stats --no-stream --format '{{.Name}} {{.MemUsage}}' odrelay" || true
echo "From outside: curl -fsS https://connect.z4yross.com/healthz"
