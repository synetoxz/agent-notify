#!/usr/bin/env bash
# Sincroniza el repo a ~/services/atc en un host con Docker (vía SSH) y
# (re)levanta el servicio. Nunca copia .env: ese archivo vive solo en el host.
#   ./scripts/deploy.sh <host-ssh>        (o DEPLOY_HOST=<host-ssh> ./scripts/deploy.sh)
#
# ¿Vienes de agent-notify? Tenías el repo en ~/services/agent-notify con su .env:
# muévelo (mv ~/services/agent-notify/.env ~/services/atc/.env) y, si el volumen
# de datos se llamaba agent-notify_data, agrega ATC_DATA_VOLUME=agent-notify_data
# al .env antes de levantar. Más detalle en docs/deploy.md.
set -euo pipefail
host="${1:-${DEPLOY_HOST:-}}"
[[ -n "$host" ]] || { echo "uso: $0 <host-ssh>  (o define DEPLOY_HOST)" >&2; exit 2; }
dest="services/atc"
cd "$(dirname "$0")/.."
version=$(git describe --always --dirty 2>/dev/null || echo dev)

ssh -o BatchMode=yes "$host" "mkdir -p ~/$dest"
rsync -az --delete --exclude .git --exclude .env --exclude bin ./ "$host:~/$dest/"
ssh -o BatchMode=yes "$host" "cd ~/$dest && \
  if [ ! -f .env ]; then echo 'Falta ~/$dest/.env: cp .env.example .env && chmod 600 .env, llénalo y vuelve a correr. ¿Vienes de agent-notify? Trae tu .env viejo de ~/services/agent-notify y pon ATC_DATA_VOLUME=agent-notify_data si aplica.'; exit 1; fi; \
  chmod 600 .env && VERSION=$version docker compose up -d --build && docker compose ps"
