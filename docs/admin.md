# Administración: equipos, miembros, proyectos y llaves

La instancia se administra desde la CLI que vive dentro del contenedor del servicio (`/agent-notify`). Todos los comandos piden el servicio local con el bearer `NOTIFY_API_TOKEN` (el token admin), así que corren con `docker compose exec`:

```bash
docker compose exec agent-notify /agent-notify team list
```

Lo mismo se puede hacer por HTTP con el token admin: la referencia de rutas está en [api.md](api.md#administración).

## Equipos

Cada equipo es un grupo de Telegram (`chat_id`) con sus miembros, proyectos y llaves. La instalación crea un equipo `default` con `TELEGRAM_CHAT_ID` y los usuarios de `TELEGRAM_ALLOWED_USER_IDS` como aprobadores.

```bash
/agent-notify team list
/agent-notify team create <slug> <nombre> [--chat <id>]
/agent-notify team update <team> [--slug s] [--name n] [--chat id]
/agent-notify team delete <team>
```

- `<team>` acepta el id o el slug del equipo (en toda la CLI y la API).
- Si aún no conoces el `chat_id`, corre `whoami` primero ([telegram-setup.md](telegram-setup.md)).
- `team delete` borra en cascada los miembros, proyectos y llaves del equipo.
- El equipo `default` no se puede borrar ni renombrar: recibe lo que envía el token admin y el arranque lo completa desde el `.env`. Sí puedes cambiar su nombre visible y su chat.

## Miembros

Los miembros definen quién puede responder preguntas: los roles `admin` y `aprobador` con cuenta de Telegram vinculada pueden contestar; los `observador` no.

```bash
/agent-notify member list <team>
/agent-notify member add <team> <nombre> [--tg <user_id>] [--role aprobador|admin|observador]   # default aprobador
/agent-notify member update <id> [--name n] [--tg id] [--role r]
/agent-notify member remove <id>
```

- `--tg` es el id de usuario de Telegram; lo obtienes con `whoami`.
- Cambiar el rol no requiere reiniciar el servicio: se consulta en cada respuesta.

## Proyectos

Los proyectos enrutan los avisos a un tema (thread) del grupo. Cuando un agente manda `project: "web"`, el servicio busca el proyecto `web` del equipo y lo manda a su `topic`; si el tema no existe, lo crea.

```bash
/agent-notify project list <team>
/agent-notify project add <team> <nombre> [--topic t]
/agent-notify project remove <id>
```

Sin proyecto o sin tema, el aviso va al tema General.

## Llaves de agente

Cada agente debe tener su propia llave, ligada a un equipo y con permisos (`notify` y/o `ask`). La llave en claro se muestra **una única vez**, al crearla; en la base solo queda su hash.

```bash
/agent-notify key list <team>
/agent-notify key create <team> <nombre> [--scopes notify,ask]
/agent-notify key revoke <id>
```

`key create` imprime el token en su propia línea:

```
asn_abcd1234_9xT…Lw
Guárdala ahora: no se puede volver a mostrar.
```

Guárdala en el gestor de contraseñas y entrégasela al agente (nunca al revés: no regales tu `NOTIFY_API_TOKEN`, que administra toda la instancia).

## Darle una llave a un agente

En la máquina del agente, en lugar de `NOTIFY_API_TOKEN`:

**CLI** (`~/.config/agent-notify/env`, chmod 600):

```
NOTIFY_URL=http://<host>:8787
NOTIFY_API_TOKEN=asn_…
```

**MCP** (Claude Code):

```bash
claude mcp add --transport http --scope user notify http://<host>:8787/mcp \
  --header "Authorization: Bearer asn_…"
```

En opencode y Kiro, la variable o el header es el mismo bearer `asn_…` (ver [agents.md](agents.md)).

Para revocar el acceso de un agente:

```bash
/agent-notify key revoke <id>
```

La llave deja de funcionar al instante (401) y queda listada como revocada.
