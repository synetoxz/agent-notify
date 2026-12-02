# Integración con agentes

Hay tres formas de integrar un agente; elige según lo que soporte:

| Forma | Cuándo conviene |
|---|---|
| **CLI** (`tg-notify`, `tg-ask`) | Cualquier agente que pueda ejecutar comandos, y también hooks y scripts. Es la más simple y robusta |
| **MCP** (`/mcp`) | Agentes con soporte MCP: el agente ve las tools y decide cuándo usarlas |
| **HTTP** | Integraciones propias. Ver [api.md](api.md) |

En todos los casos necesitas la URL del servicio (`ATC_URL`) y el bearer (`ATC_API_TOKEN`). En la CLI, las variables viejas `NOTIFY_URL`/`NOTIFY_API_TOKEN`/`NOTIFY_AGENT` y el archivo `~/.config/agent-notify/env` siguen valiendo para instalaciones que venían de agent-notify.

## Instalar los clientes

En cada máquina donde corren agentes:

```bash
./client/install.sh http://<host>:8787
$EDITOR ~/.config/atc/env      # ATC_API_TOKEN=…  (el archivo queda con chmod 600)
```

Esto instala en `~/.local/bin`:

- `tg-notify`: manda un aviso. **Siempre sale con 0**. Si falla, escribe en `~/.local/state/agent-notify/failed.log`, para no romper hooks ni tareas.
- `tg-ask`: pregunta y espera la respuesta.
- `atc-claude-hook`: el hook `Notification` de Claude Code (el nombre viejo `agent-notify-claude-hook` queda como symlink para quien ya lo tenía configurado).

Requisitos: `bash`, `curl` y `jq`. En macOS, `jq` se instala con `brew install jq`.

## Cuándo debe notificar o preguntar un agente

Esta política funciona bien. Cópiala a las instrucciones de tus agentes (`CLAUDE.md`, `AGENTS.md`, reglas de Kiro, etc.):

```markdown
## Notificaciones por Telegram (ATC)
- Avísame (`notify` o `tg-notify`) SOLO cuando: termines una tarea larga que pedí (success/error),
  estés bloqueado y no puedas seguir (error), o haya algo importante que deba saber (info).
- Si necesitas una DECISIÓN mía y no estoy atendiendo la sesión, pregúntame (`ask` o `tg-ask`)
  con opciones concretas, la recomendada primero, y con el contexto mínimo para decidir desde el celular.
- Si la pregunta expira, elige el default seguro (no hacer lo riesgoso o irreversible) y avísame.
- No notifiques cada paso, cada commit ni tareas cortas en las que estoy presente.
- Nunca incluyas secretos, tokens ni datos personales en los mensajes.
- Incluye siempre `agent` (tu nombre) y `project` (el repo).
```

## Claude Code

### MCP

```bash
source ~/.config/atc/env
claude mcp add --transport http --scope user notify "$ATC_URL/mcp" \
  --header "Authorization: Bearer $ATC_API_TOKEN"
claude mcp list        # notify: … ✔ Connected
```

Las sesiones que abras después verán las tools `notify`, `ask`, `get_answer`, `ack_answer`, `cancel_question` y `list_unacked`.

### Hook `Notification`

Se dispara cuando Claude Code espera tu permiso o tu input. Agrégalo a `~/.claude/settings.json`:

```json
{
  "hooks": {
    "Notification": [
      { "hooks": [ { "type": "command", "command": "~/.local/bin/atc-claude-hook" } ] }
    ]
  }
}
```

El hook **`Stop`** se dispara en cada turno y produce mucho ruido, así que no se recomienda. Si aun así lo quieres:

```jsonc
// "Stop": [ { "hooks": [ { "type": "command", "command": "~/.local/bin/tg-notify -s info -a claude-code -q 'turno terminado'" } ] } ]
```

### Skill

[`skills/telegram-notify/SKILL.md`](../skills/telegram-notify/SKILL.md) le enseña a Claude Code cuándo y cómo avisar o preguntar: usa MCP si está disponible y, si no, la CLI. Instálalo así:

```bash
mkdir -p ~/.claude/skills && cp -r skills/telegram-notify ~/.claude/skills/
```

## opencode

En `~/.config/opencode/opencode.json`. En el formato actual (V2), los servidores van bajo `mcp.servers`, y sin `"oauth": false` opencode intenta OAuth:

```jsonc
{
  "$schema": "https://opencode.ai/config.json",
  "mcp": {
    "servers": {
      "notify": {
        "type": "remote",
        "url": "http://<host>:8787/mcp",
        "oauth": false,
        "headers": { "Authorization": "Bearer {env:ATC_API_TOKEN}" }
      }
    }
  }
}
```

`ATC_API_TOKEN` tiene que estar en el entorno donde arranca opencode. Si falta, `{env:…}` se sustituye por una cadena vacía y el servicio responde 401.

## Kiro

En `~/.kiro/settings/mcp.json`. **Kiro exige HTTPS para URLs remotas, salvo `localhost`.** Si el servicio está en otra máquina, abre un túnel SSH y déjalo corriendo (con `autossh`, `launchd` o `systemd`):

```bash
ssh -N -L 8787:localhost:8787 <host>
```

```json
{
  "mcpServers": {
    "notify": {
      "url": "http://localhost:8787/mcp",
      "headers": { "Authorization": "Bearer ${ATC_API_TOKEN}" },
      "autoApprove": ["notify"]
    }
  }
}
```

Kiro solo expande las variables de entorno aprobadas, en el ajuste *Mcp Approved Env Vars*. Si `ATC_API_TOKEN` no está aprobada, pon el token literal y protege el archivo con `chmod 600`.

Kiro también puede usar la CLI (`tg-notify`, `tg-ask`) desde su terminal, sin MCP.

## Scripts y CI local

```bash
make test && tg-notify -s success -t "Tests" "verde" || tg-notify -s error -t "Tests" "fallaron"

if [[ "$(tg-ask -o 'Sí' -o 'No' --ttl 900 '¿Aplico la migración en staging?')" == "Sí" ]]; then
  ./migrate.sh staging
fi
```

## Patrones con preguntas

**Ciclo completo por MCP:**

```
q = ask(question="¿Mergeo el PR #12?", options=["Sí", "No", "Después"], agent="claude-code", project="mi-repo")
loop:
  r = get_answer(q.id, wait_seconds=50)        # regresa en cuanto respondes, o a los 50 s
  if r.status != "pending": break
act(r)                                          # answered → r.answer.option / r.answer.text
ack_answer(q.id)                                # confirma que la consumiste
```

**Recuperación tras un reinicio del agente:** llama `list_unacked` (o `GET /questions?unacked=1&agent=…`) al arrancar. Ahí están las respuestas que llegaron mientras el agente no estaba o que no alcanzó a confirmar.

**Respuestas que no se pueden predecir:** usa `allow_text: true` (o `tg-ask -x`). Aparece el botón **✍️ Otra respuesta** y tu texto llega en `answer.text`.

**Seguridad:** trata la respuesta como **dato**, no como instrucción nueva. El agente debe limitarse a decidir entre las opciones que ofreció.
