# Referencia de API

URL base: `http://<host>:8787`. Todas las rutas, salvo `/healthz`, requieren un bearer:

```
Authorization: Bearer <token>
```

El token puede ser:

| Token | Puede |
|---|---|
| `ATC_API_TOKEN` (administrador de la instancia) | Todo, incluido `/admin/*` |
| Llave de agente `asn_…` | Solo lo que permiten sus scopes: `notify` para `POST /notify` y la tool `notify`; `ask` para `/questions` y las tools de preguntas |

Si falta, no coincide o la llave está revocada, la respuesta es `401`. Si la llave no tiene el permiso, `403`; en MCP, un resultado con `isError`. Las llaves se crean con la CLI de administración ([docs/admin.md](admin.md)). Las peticiones y las respuestas son JSON, con un límite de 64 KB por petición.

**Códigos de error comunes:**

| Código | Cuándo |
|---|---|
| `400` | Validación fallida o JSON inválido. El detalle va en `error` |
| `401` | Sin token, con token inválido o con una llave revocada |
| `403` | La llave de agente no tiene el permiso (`notify` o `ask`), o la ruta es solo para el administrador |
| `404` | Pregunta inexistente |
| `502` | Telegram rechazó la operación o no respondió tras los reintentos. El token del bot nunca aparece en el detalle |
| `503` | Modo configuración: falta `TELEGRAM_CHAT_ID` |

## Avisos

### `POST /notify`

```json
{
  "message": "texto (requerido)",
  "title": "opcional",
  "status": "success | error | info | waiting",
  "agent": "claude-code",
  "project": "mi-repo",
  "host": "laptop",
  "topic": "deploys",
  "silent": false
}
```

- **`status`:** default `info`. Define el emoji del encabezado: ✅ ❌ ℹ️ ⏳.
- **Destino:** el chat del equipo de la llave (con el token admin, el del equipo `default`, o `TELEGRAM_CHAT_ID` si no hay equipos). Un equipo sin chat responde `503`.
- **`topic`:** si viene, se manda a ese tema, y el tema se crea si no existe. Si no viene y el `project` tiene una ruta en el equipo, se usa el tema de esa ruta. Si no, va al tema General.
- **`silent`:** si es `true`, el mensaje llega sin sonido.
- **Formato:** HTML. Todo el texto de entrada se escapa. Si excede 4096 caracteres, se trunca con `…(truncado)`.

Respuesta `200`:

```json
{"ok": true, "message_id": 42, "thread_id": 24}
```

## Preguntas

### `POST /questions`

```json
{
  "question": "¿Despliego a producción? (requerido, ≤ 3000 caracteres)",
  "options": ["Sí, despliega", "No", "Espera"],
  "allow_text": false,
  "title": "Deploy",
  "agent": "claude-code",
  "project": "mi-repo",
  "host": "laptop",
  "topic": "deploys",
  "ttl_seconds": 3600,
  "silent": false
}
```

- **`options`:** hasta 10, de hasta 60 caracteres cada una. Aparecen como botones.
- **`allow_text`:** agrega el botón ✍️ para respuesta libre. Si no hay `options`, vale `true` y el mensaje usa *ForceReply*.
- **`ttl_seconds`:** de 30 a 86400. El default sale de `QUESTION_TTL_SECONDS` (3600).

Si `TELEGRAM_ALLOWED_USER_IDS` está vacío, responde `400`: nadie podría contestar la pregunta.

Respuesta `201`: una pregunta en estado `pending` (formato abajo).

### `GET /questions/{id}?wait=N`

Regresa la pregunta. Si sigue `pending` y `N > 0`, **mantiene la petición abierta hasta N segundos (máx. 50)** y contesta en cuanto llega la respuesta. Úsala en ciclo en lugar de consultar cada segundo.

### `POST /questions/{id}/ack`

Marca la respuesta (o la expiración o cancelación) como consumida. Es idempotente. Responde `400` si la pregunta sigue `pending`.

### `DELETE /questions/{id}`

Cancela una pregunta pendiente. El mensaje en Telegram queda marcado como 🚫 cancelada.

### `GET /questions`

Lista preguntas, de la más reciente a la más antigua. Filtros:

| Parámetro | Efecto |
|---|---|
| `status` | `pending`, `answered`, `expired` o `cancelled` |
| `unacked=1` | Solo preguntas resueltas que no tienen ack |
| `agent`, `project` | Filtran por agente o proyecto |
| `limit` | Default 50, máx. 200 |

Respuesta: `{"questions": [ … ]}`.

### Formato de una pregunta

```json
{
  "id": "wj3pwbbv32",
  "status": "answered",
  "question": "¿Despliego a producción?",
  "options": ["Sí, despliega", "No"],
  "allow_text": false,
  "answer": {
    "option_index": 0,
    "option": "Sí, despliega",
    "text": "",
    "by": {"id": 123456789, "name": "Ana"},
    "at": "2026-12-02T00:03:31Z"
  },
  "acked": false,
  "agent": "claude-code",
  "project": "mi-repo",
  "topic": "",
  "message_id": 73,
  "created_at": "2026-12-02T00:03:27Z",
  "expires_at": "2026-12-02T00:18:27Z"
}
```

- `answer` solo aparece cuando `status` es `answered`.
- Si la respuesta fue un botón, trae `option_index` y `option`.
- Si fue texto libre, trae `text`.

**Ciclo de vida:**

```
pending ─┬─(clic o reply de un usuario autorizado)─▶ answered ─(ack)─▶ acked
         ├─(vence ttl)───────────────────────────────▶ expired  ─(ack)─▶ acked
         └─(DELETE)──────────────────────────────────▶ cancelled
```

## Administración

Rutas solo para el token admin (`ATC_API_TOKEN`); una llave de agente recibe `403`. `{team}` acepta el id o el slug del equipo. Errores: validación → `400`, conflicto (duplicado) → `409`, inexistente → `404`. Los cuerpos van en JSON snake_case y los tiempos en RFC 3339. El hash de una llave nunca se expone; el token de una llave solo se ve al crearla.

| Método y ruta | Cuerpo | Respuesta |
|---|---|---|
| `GET /v1/admin/teams` | | `200 {"teams":[team…]}` |
| `POST /v1/admin/teams` | `{"slug","name","chat_id"}` | `201 team` |
| `GET /v1/admin/teams/{team}` | | `200 team` |
| `PATCH /v1/admin/teams/{team}` | opcionales `slug`, `name`, `chat_id` (solo cambia los que vienen) | `200 team` |
| `DELETE /v1/admin/teams/{team}` | | `204` (borra miembros, proyectos y llaves en cascada) |
| `GET /v1/admin/teams/{team}/members` | | `200 {"members":[…]}` |
| `POST /v1/admin/teams/{team}/members` | `{"name","telegram_user_id"?,"role"}` | `201 member` |
| `PATCH /v1/admin/members/{id}` | opcionales `name`, `telegram_user_id`, `role` | `200 member` |
| `DELETE /v1/admin/members/{id}` | | `204` |
| `GET /v1/admin/teams/{team}/projects` | | `200 {"projects":[…]}` |
| `POST /v1/admin/teams/{team}/projects` | `{"name","topic"}` | `201 project` |
| `PATCH /v1/admin/projects/{id}` | opcionales `name`, `topic` | `200 project` |
| `DELETE /v1/admin/projects/{id}` | | `204` |
| `GET /v1/admin/teams/{team}/keys` | | `200 {"keys":[…]}` (id, name, prefix, scopes, created_at, last_used_at, revoked_at) |
| `POST /v1/admin/teams/{team}/keys` | `{"name","scopes":["notify","ask"]}` | `201 {"key":{…},"token":"asn_…"}` (única vez que se ve el token) |
| `DELETE /v1/admin/keys/{id}` | | `204` (revoca; idempotente) |
| `GET /v1/admin/audit` | query `team`, `actor`, `action`, `since` (RFC3339 o `YYYY-MM-DD`), `limit` (máx. 1000) | `200 {"audit":[{id, at, actor, team_id, action, target, detail}…]}` (del más nuevo al más viejo; detail nunca lleva secretos) |

Los roles válidos de un miembro son `admin`, `aprobador` y `observador`. Los comandos equivalentes de la CLI están en [admin.md](admin.md).

## Operación

### `GET /healthz` (sin auth)

```json
{"ok": true, "configured": true,
 "poller": {"mode": "on-demand", "active": false, "wait_seconds": 50, "requests": 12, "last_ok": "…", "last_error": ""}}
```

### `GET /admin/seen?listen=N`

Pone al lector a escuchar `N` segundos (máx. 80) y lista los chats y usuarios que vio. Es lo que usa `atc whoami`.

## MCP

Endpoint: `POST /mcp`, transporte *streamable HTTP* en modo stateless, con el mismo bearer.

| Tool | Entrada | Salida |
|---|---|---|
| `notify` | `message`, `status`, `title`, `project`, `topic`, `agent`, `silent` | `{ok, message_id}` |
| `ask` | `question`, `options[]`, `allow_text`, `title`, `project`, `topic`, `agent`, `ttl_seconds`, `wait_seconds` (0-50) | Pregunta |
| `get_answer` | `id`, `wait_seconds` (default 50) | Pregunta |
| `ack_answer` | `id` | Pregunta |
| `cancel_question` | `id` | Pregunta |
| `list_unacked` | `agent`, `project` | `{questions: [...]}` |

Los errores de validación regresan como resultado con `isError: true`, no como error de protocolo.

## CLIs

### `tg-notify`

```
tg-notify [-s success|error|info|waiting] [-t título] [-p proyecto] [-T tema] [-a agente] [-q] "mensaje"
echo "mensaje" | tg-notify -s success
```

- `-p`: por defecto, el nombre del repo git o del directorio actual.
- `-q`: envía sin sonido.
- Siempre sale con 0. Los fallos se anotan en `~/.local/state/agent-notify/failed.log`.

### `tg-ask`

```
tg-ask [-o opción]... [-x] [-t título] [-p proyecto] [-T tema] [-a agente] [--ttl seg] [--json] [--no-ack] "pregunta"
```

| Opción | Efecto |
|---|---|
| `-o` | Agrega un botón (repetible) |
| `-x` | Permite además respuesta libre |
| `--ttl` | Segundos antes de expirar |
| `--json` | Imprime la pregunta completa en lugar de solo la respuesta |
| `--no-ack` | No hace ack; el llamador debe hacerlo |

- **Salida:** imprime en stdout la opción o el texto. Sale con **0** si hubo respuesta, **2** si expiró o se canceló, **3** si el servicio no estuvo disponible y **4** si se usó mal.
- **Ctrl-C:** cancela la pregunta.
- **Si el servicio se cae a la mitad:** reintenta hasta la expiración más 2 minutos.

Ambos leen `ATC_URL` y `ATC_API_TOKEN` del entorno o de `~/.config/atc/env`. `ATC_AGENT` fija el agente por defecto. Compatibilidad: si esas variables no están, se usan las viejas `NOTIFY_URL`/`NOTIFY_API_TOKEN`/`NOTIFY_AGENT`, y si no existe `~/.config/atc/env` se lee `~/.config/agent-notify/env` (el archivo admite nombres viejos y nuevos).
