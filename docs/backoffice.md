# Backoffice web (`/ui`)

El backoffice es la interfaz web del servicio. Entrar con un código de un solo
uso que el bot manda por Telegram (issue #22) y las pantallas de
administración: equipos, miembros, proyectos y llaves (issue #23). Sin
JavaScript: formularios HTML normales con el patrón POST + redirect 303 a GET.

## Cómo entrar

1. Abre `https://<host>/ui/login` y escribe tu **@usuario de Telegram** (o tu
   id numérico).
2. Si tu cuenta tiene acceso, el bot te manda un **código de 6 dígitos por
   mensaje privado**, válido 5 minutos.
3. Escribe el código en la misma página y entras: se crea una sesión por
   cookie que dura **12 h sin uso o 7 días como máximo**. `Salir` la revoca.

### Requisito: haberle hablado al bot

Telegram no le permite a un bot escribir a alguien que nunca inició la
conversación (responde 403). Si no te llega el código, **abre
`@<tu_bot>` en Telegram y presiona Iniciar**; la propia pantalla de `/ui` lo
recuerda. El bot ya te habrá "visto" si mandaste algo en el grupo (por eso
existe `atc whoami`).

### Quién tiene acceso

Puede pedir código quien es:

- **Admin de instancia** (`TELEGRAM_ALLOWED_USER_IDS`), o
- **Miembro de algún equipo** con una cuenta de Telegram vinculada
  (`admin`, `aprobador` u `observador`).

La pantalla de respuesta es siempre la misma exista o no la persona, para no
revelar quién tiene acceso; los logs sí distinguen los casos (sin el código).
Los **permisos se calculan en cada request** desde la tabla de miembros:
quitar a alguien de un equipo surte efecto en su siguiente click.

| Rol | Puede |
|---|---|
| Admin de instancia | Todo |
| `admin` de equipo | Administrar ese equipo |
| `aprobador` | Ver y responder preguntas |
| `observador` | Solo ver |

La sesión web **no** sirve para el API (`/v1/*`, `/notify`, `/questions`,
`/mcp`) y los tokens bearer **no** autentican `/ui`: son mundos separados.

## Pantallas

| Ruta | Qué muestra |
|---|---|
| `/ui/` | Los equipos que puedes ver y, por cada uno, preguntas pendientes, llaves activas y la última vez que se usó una (`last_used_at`). El admin de instancia ve **todos** los equipos y el formulario de crear equipo |
| `/ui/teams/{team}` | El equipo: miembros, proyectos (con el tema al que se enruta) y llaves, con formularios según tu rol |

### Dar de alta un equipo con su grupo desde la web (issue #31)

Antes había que sacar el `chat_id` con `atc whoami` desde la CLI. Ahora, en el
formulario de **crear equipo** (y en **Configuración del equipo** para cambiar
el chat), el admin de instancia ve un `<select>` con los **grupos que el bot
ya vio** (`seen_chats`, solo de tipo `group`/`supergroup`; los privados y los
canales no aparecen), del más reciente al más viejo, con el título, el tipo y
los **ya asignados a otro equipo marcados** con su nombre. Los títulos van
escapados por `html/template`.

El formulario también acepta **escribir el `chat_id` a mano**; si llenas ambos
campos, **gana el texto**.

No puedes asignar a un equipo un grupo que ya es el chat de otro: el servidor
lo valida (`ErrChatInUse`) y responde el mensaje fijo *"Ese chat de Telegram
ya lo usa otro equipo"*. Esta regla también aplica al API (409) y a la CLI
(ver [admin.md](admin.md)).

#### Botón "Buscar grupos"

Si el grupo es recién creado y el bot todavía no lo vio, presiona
**Buscar grupos**: el bot se pone a **escuchar 30 s** (lo mismo que hace
`atc whoami`), y en ese rato le mandas `/start@<usuario de tu bot>` dentro del
grupo nuevo. Recarga la página y el grupo aparece en la lista. El botón no
hace que esperes: responde enseguida con las instrucciones y la escucha corre
en el poller del servicio. Solo el admin de instancia puede usarlo (los demás
reciben 403).

### Permisos (se aplican en el servidor)

Los permisos se revisan en cada request; esconder botones no es la defensa: un
POST directo de quien no puede, recibe **403** (o **404** si ni siquiera es
miembro del equipo, para no delatar que existe). La lógica vive en
`internal/admin`, la misma que usan el API `/v1/admin` y la CLI.

| Acción | Admin de instancia | `admin` de equipo | `aprobador` / `observador` |
|---|---|---|---|
| Ver equipos y su contenido | Todos | Solo el suyo | Solo el suyo |
| Crear / borrar equipos, cambiar su chat o slug | Sí | No | No |
| Ver la lista de grupos conocidos y elegir el chat de un equipo | Sí | No | No |
| `POST /ui/chats/listen` ("Buscar grupos") | Sí (403 para los demás) | No | No |
| Agregar / editar / quitar miembros | Sí | Solo en su equipo | No |
| Agregar / editar / quitar proyectos | Sí | Solo en su equipo | No |
| Crear / revocar llaves | Sí | Solo en su equipo | No |

Extras:

- **Un usuario web solo ve los equipos donde es miembro** (salvo admin de
  instancia): tocar otro equipo responde 404, no 403.
- **El equipo `default` está protegido** también desde la web: no se puede
  borrar ni cambiar su slug (recibe lo que manda el token admin); sí su nombre
  visible y su chat.
- **El último `admin` de un equipo no se puede quitar ni degradar** hasta que
  haya otro admin: así nadie se queda sin a quién pedir cambios.
- **El token de una llave nueva se muestra una sola vez**, en la respuesta del
  formulario que la creó (pantalla con `Cache-Control: no-store`); no va por
  redirect, no queda en la base en claro y no se puede recuperar.

### Mensajes de éxito y error

Los formularios usan el patrón PRG (POST + redirect 303 a GET). El redirect
lleva un código corto en el query (`?ok=member_added`, `?err=conflict`) que el
servidor traduce a **textos fijos en español**: el query nunca se refleja tal
cual en la página. Los errores de permiso y existencia se re-renderizan
directamente con su status (403 / 404 / 400) y el texto fijo, sin códigos
crudos.

## Seguridad

- **Código de un solo uso**, guardado en la base solo como hash (sha256),
  ligado al navegador que lo pidió con una cookie `atc_login` (nonce aleatorio
  de 32 bytes, HttpOnly, SameSite=Strict, 10 min). El código de un navegador
  no lo consume otro, y pedir uno nuevo invalida el anterior.
- **Quemado por intentos:** a los 5 códigos erróneos el código muere.
- **Límites:** la base deja un código por usuario por minuto y 10 por día (sin ese tope, pedir un código por minuto daría a un atacante demasiados intentos en unos meses); además hay
  límites en memoria por IP (10 pedidos de código cada 10 min, 20 intentos de
  código cada 10 min) que responden 429. La IP es la de la conexión
  (`RemoteAddr`); **no se confía en `X-Forwarded-For`** porque un cliente
  puede falsificarlo: detrás de un proxy compartido, todos los usuarios
  compartirían su límite (sube los topes o anota el límite por usuario si te
  afecta).
- **CSRF:** todo `POST /ui/*` exige que `Origin` (o `Referer` si falta
  `Origin`) coincida con el host del request o con `ATC_PUBLIC_URL`; sin
  ninguno de los dos, 403. Las cookies van con `SameSite=Strict`.
- **Cookies:** `atc_session` y `atc_login` son `HttpOnly`, `SameSite=Strict`,
  `Path=/`, y `Secure` cuando `ATC_PUBLIC_URL` es `https://…`. El token de
  sesión solo se ve en la cookie una vez; en la base queda su hash.
- **Cabeceras:** CSP `default-src 'self'; frame-ancestors 'none'`,
  `X-Content-Type-Options: nosniff`, `Referrer-Policy: same-origin`,
  `Cache-Control: no-store`. Sin JavaScript y sin estilos en línea (el CSS va
  en `/ui/assets/style.css`, embebido en el binario).
- **Auditoría:** `login.ok`, `login.fail` y `logout` quedan en la bitácora con
  actor `web:<id>`; nunca se registran el código, el nonce ni tokens (ver
  [Bitácora de auditoría](#bitácora-de-auditoría-issue-25)).
- **Purga:** cada hora se borran códigos vencidos y sesiones cerradas hace
  más de 30 días.

## Configuración

| Variable | Default | Efecto |
|---|---|---|
| `ATC_UI` | `on` | `off` desactiva el backoffice por completo (no hay rutas `/ui`) |
| `ATC_PUBLIC_URL` | — | URL pública del servicio (`https://…`): `Secure` en cookies y verificación de `Origin` |
| `ATC_AUDIT_RETENTION_DAYS` | `180` | Días que se conserva la bitácora de auditoría; `0` no purga |

Nota: si sirves `/ui` por HTTP plano dentro de tu red, no pongas
`ATC_PUBLIC_URL`; las cookies seguirán funcionando sin `Secure`. Ponlo solo si
el tráfico pasa por TLS (proxy o túnel), y con la URL exacta
(scheme + host) que usa el navegador.

`ATC_UI=off` está pensado para quien solo quiere el servicio de notificaciones
como hasta ahora: sin la variable el backoffice queda activo, pero nadie sin
acceso puede entrar.

## Por qué la respuesta no revela quién es miembro

Pedir un código responde siempre la misma pantalla, y el código se manda en segundo plano: si la respuesta esperara a Telegram, tardaría más para las cuentas reales y el tiempo delataría quién es miembro.

## Bitácora de auditoría (issue #25)

Toda acción administrativa queda registrada en la bitácora (tabla `audit_log`):

| Evento | Actor |
|---|---|
| `team.create` / `team.update` / `team.delete` | quien la hizo |
| `member.add` / `member.update` / `member.remove` | idem |
| `project.add` / `project.update` / `project.remove` | idem |
| `key.create` / `key.revoke` | idem |
| `login.ok` / `login.fail` / `logout` | `web:<id>` |
| `question.answer` | `telegram:<id>` o `web:<id>` |

- **Actor:** `admin-token` (API `/v1/admin` y CLI, que la usan), `key:<id>` si
  fuera una llave de agente, o `web:<id de Telegram>` si viene del backoffice.
  Como las mutaciones se registran en `internal/admin` (donde vive la lógica),
  cubren a la API, la CLI y la web por igual.
- **Nunca hay secretos en el detalle:** tokens y hashes de llaves, códigos de
  login, nonces y cuerpos de mensajes jamás se registran. Lo que cambia es lo
  que se anota (`slug`, nombre, rol, scopes, campos cambiados); el chat del
  equipo solo aparece como `"chat_changed": true`.
- **Disponibilidad antes que auditoría estricta:** si la escritura de la
  auditoría falla, la operación **ya se hizo y sigue**; el error solo se
  loguea. Prefiere un sistema usable con un hueco en la bitácora antes que
  bloquear la administración por un fallo de la bitácora.

### Consultar

- **`/ui/audit`** (backoffice): el admin de instancia ve todo, incluidos los
  eventos sin equipo (logins y logouts); un `admin` de equipo ve solo los
  eventos de los equipos donde tiene ese rol; `aprobador` y `observador`
  reciben 403. Filtros GET: equipo, actor, acción, fecha desde (`YYYY-MM-DD`)
  y límite (100). El enlace aparece en `/ui/` solo para quien puede verla.
- **`GET /v1/admin/audit`** (solo token admin): los mismos filtros, con
  `since` en RFC3339 o `YYYY-MM-DD` y `limit` hasta 1000. JSON.
- **`atc audit [--team t] [--actor a] [--action x] [--since f] [--limit n]`**
  (CLI): tabla en texto. Requiere el servicio arriba y `ATC_API_TOKEN`.

### Retención

`ATC_AUDIT_RETENTION_DAYS` (default **180**) define cuántos días se conserva
la bitácora; `0` desactiva la purga. La purga corre una vez al día (y al
arrancar el servicio) con `store.PurgeAudit`.

## Preguntas

- `/ui/questions`: historial de los equipos donde eres miembro (el admin de instancia ve todo), con filtros por equipo, estado, proyecto y agente, de 50 en 50.
- `/ui/questions/{id}`: detalle con quién respondió, cuándo y desde dónde (`telegram` o `web`). Si la pregunta sigue pendiente y puedes responderla, aparecen sus opciones y, si admite texto libre, un campo.
- **Quién responde:** la misma regla que en Telegram: admins y aprobadores del equipo con cuenta de Telegram vinculada. Ser admin de instancia no basta: tienes que ser aprobador o admin del equipo. Un observador ve, pero no responde.
- Responder desde la web edita el mensaje de Telegram igual que un botón y despierta al agente que espera la respuesta.
- **Una sola respuesta gana**, sea de la web o de Telegram. Si llegas tarde, la página muestra quién respondió primero.
- Una pregunta vencida no se puede responder, aunque el barrido de expiración todavía no la haya marcado.
- Cada respuesta queda en la auditoría (`question.answer`, con el origen) sin el texto de la respuesta.
