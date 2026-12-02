#!/usr/bin/env bash
# Instala tg-notify, tg-ask (y sus alias atc-notify, atc-ask) y el hook de
# Claude Code en ~/.local/bin, y crea la config.
#   ./client/install.sh [ATC_URL]
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
url="${1:-http://localhost:8787}"
conf_dir="${XDG_CONFIG_HOME:-$HOME/.config}/atc"
conf_legacy="${XDG_CONFIG_HOME:-$HOME/.config}/agent-notify"
bin="$HOME/.local/bin"

mkdir -p "$bin" "$conf_dir"
install -m 755 "$here/tg-notify" "$bin/tg-notify"
install -m 755 "$here/tg-ask" "$bin/tg-ask"
ln -sfn tg-notify "$bin/atc-notify"
ln -sfn tg-ask "$bin/atc-ask"
install -m 755 "$here/hooks/claude-notification.sh" "$bin/atc-claude-hook"
# Compatibilidad: el nombre viejo del hook sigue funcionando para quien ya lo
# tenía configurado en ~/.claude/settings.json.
ln -sfn atc-claude-hook "$bin/agent-notify-claude-hook"

if [[ ! -f "$conf_dir/env" ]]; then
  umask 077
  if [[ -f "$conf_legacy/env" ]]; then
    cp "$conf_legacy/env" "$conf_dir/env"
    chmod 600 "$conf_dir/env"
    echo "Copiado $conf_legacy/env a $conf_dir/env. Los nombres viejos (NOTIFY_*) siguen valiendo."
  else
    printf 'ATC_URL=%s\nATC_API_TOKEN=\n' "$url" >"$conf_dir/env"
    echo "Creado $conf_dir/env (chmod 600). Pon ahí ATC_API_TOKEN."
  fi
else
  echo "$conf_dir/env ya existe; no lo toco."
fi
command -v jq >/dev/null || echo "AVISO: instala jq (brew install jq)."
echo "Listo: $(command -v tg-notify || echo "$bin/tg-notify")"
