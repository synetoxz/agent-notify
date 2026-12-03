# Administración: equipos, miembros, proyectos y llaves

La instancia se administra desde la CLI que vive dentro del contenedor del servicio (`/atc`). Todos los comandos piden el servicio local con el bearer `ATC_API_TOKEN` (el token admin), así que corren con `docker compose exec`:

```bash
docker compose exec atc /atc team list
```

Lo mismo se puede hacer por HTTP con el token admin: la referencia de rutas está en [api.md](api.md#administración).

## Equipos

Cada equipo es un grupo de Telegram (`chat_id`) con sus miembros, proyectos y llaves. La instalación crea un equipo `default` con `TELEGRAM_CHAT_ID` y los usuarios de `TELEGRAM_ALLOWED_USER_IDS` como aprobadores.

```bash
/atc team list
/atc team create <slug> <nombre> [--chat <id>]
/atc team update <team> [--slug s] [--name n] [--chat id]
/atc team delete <team>
```

- `<team>` acepta el id o el slug del equipo (en toda la CLI y la API).
- Si aún no conoces el `chat_id`, corre `whoami` primero ([telegram-setup.md](telegram-setup.md)) o elige el grupo desde el backoffice ([backoffice.md](backoffice.md#dar-de-alta-un-equipo-con-su-grupo-desde-la-web-issue-31)).
- **El `chat_id` es exclusivo (issue #31):** un grupo de Telegram no puede ser el chat de dos equipos. `team create`/`team update` fallan con **HTTP 409** (`error: … ya lo usa otro equipo`; la CLI imprime ese mensaje y sale con 1) si el chat ya lo usa otro equipo. Antes no se validaba: dos equipos podían compartir grupo y los temas (threads) se mezclaban. Quedar sin chat (`""`) siempre está permitido.
- `team delete` borra en cascada los miembros, proyectos y llaves del equipo.
- El equipo `default` no se puede borrar ni renombrar: recibe lo que envía el token admin y el arranque lo completa desde el `.env`. Sí puedes cambiar su nombre visible y su chat.

## Miembros

Los miembros definen quién puede responder preguntas: los roles `admin` y `aprobador` con cuenta de Telegram vinculada pueden contestar; los `observador` no.

```bash
/atc member list <team>
/atc member add <team> <nombre> [--tg <user_id>] [--role aprobador|admin|observador]   # default aprobador
/atc member update <id> [--name n] [--tg id] [--role r]
/atc member remove <id>
```

- `--tg` es el id de usuario de Telegram; lo obtienes con `whoami`.
- Cambiar el rol no requiere reiniciar el servicio: se consulta en cada respuesta.

## Proyectos

Los proyectos enrutan los avisos a un tema (thread) del grupo. Cuando un agente manda `project: "web"`, el servicio busca el proyecto `web` del equipo y lo manda a su `topic`; si el tema no existe, lo crea.

```bash
/atc project list <team>
/atc project add <team> <nombre> [--topic t]
/atc project remove <id>
```

Sin proyecto o sin tema, el aviso va al tema General.

## Llaves de agente

Cada agente debe tener su propia llave, ligada a un equipo y con permisos (`notify` y/o `ask`). La llave en claro se muestra **una única vez**, al crearla; en la base solo queda su hash.

```bash
/atc key list <team>
/atc key create <team> <nombre> [--scopes notify,ask]
/atc key revoke <id>
```

`key create` imprime el token en su propia línea:

```
asn_abcd1234_9xT…Lw
Guárdala ahora: no se puede volver a mostrar.
```

Guárdala en el gestor de contraseñas y entrégasela al agente (nunca al revés: no regales tu `ATC_API_TOKEN`, que administra toda la instancia).

## Darle una llave a un agente

En la máquina del agente, en lugar de `ATC_API_TOKEN`:

**CLI** (`~/.config/atc/env`, chmod 600):

```
ATC_URL=http://<host>:8787
ATC_API_TOKEN=asn_…
```

**MCP** (Claude Code):

```bash
claude mcp add --transport http --scope user notify http://<host>:8787/mcp \
  --header "Authorization: Bearer asn_…"
```

En opencode y Kiro, la variable o el header es el mismo bearer `asn_…` (ver [agents.md](agents.md)).

Para revocar el acceso de un agente:

```bash
/atc key revoke <id>
```

La llave deja de funcionar al instante (401) y queda listada como revocada.

## Bitácora de auditoría

Toda mutación (por API, CLI o web) queda en la bitácora, junto con los logins
y las respuestas a preguntas. Se consulta por la web (`/ui/audit`), por HTTP
(`GET /v1/admin/audit`) y por la CLI:

```bash
/atc audit                        # últimos 100 eventos
/atc audit --team <team> --action key.create
/atc audit --actor web:123456789 --since 2026-01-01 --limit 500
```

Nunca hay tokens, códigos ni cuerpos de mensajes en la bitácora; el detalle es
un JSON corto con los campos no sensibles. La retención se ajusta con
`ATC_AUDIT_RETENTION_DAYS` (default 180). Más detalles en
[backoffice.md](backoffice.md#bitácora-de-auditoría-issue-25).
