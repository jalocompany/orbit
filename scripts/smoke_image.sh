#!/usr/bin/env bash
# Arranca la imagen sin core-api y comprueba que responde y que se apaga bien. Lo usa el CI,
# donde la máquina es desechable: por eso no borra el contenedor. Solo usa valores desechables.
set -euo pipefail
image="${1:?uso: smoke_image.sh <imagen>}"
name=orbit-smoke

fail() {
  echo "[ERROR] $1"
  docker logs --tail 30 "$name"
  exit 1
}

docker run -d --name "$name" --memory 128m -p 127.0.0.1:8080:8080 \
  -e ENVIRONMENT=staging -e CORE_API_URL=http://127.0.0.1:9 -e CORE_API_MESSAGES_URL=http://127.0.0.1:9 \
  -e MESSAGING_API_KEY="$(openssl rand -hex 32)" -e ORBIT_API_KEY="$(openssl rand -hex 32)" "$image"

curl -fsS --retry 15 --retry-delay 1 --retry-all-errors http://127.0.0.1:8080/live || fail "No arrancó"

expect() {
  got="$(curl -sS -o /dev/null -w '%{http_code}' "http://127.0.0.1:8080$1")"
  [ "$got" = "$2" ] || fail "$1 respondió $got, se esperaba $2"
  echo "[OK] $1 $2"
}
expect /health 503 # No hay core-api.
expect /v1/chat 401

docker stop -t 20 "$name"
[ "$(docker inspect -f '{{.State.ExitCode}}' "$name")" = 0 ] || fail "No se apagó bien"
echo "[SUCCESS] La imagen responde"
