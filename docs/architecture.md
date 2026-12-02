# Arquitectura

## Paquetes

```
cmd/agent-notify/        main: subcomandos serve | whoami | healthcheck | version
internal/config/         lee y valida el entorno
internal/telegram/       cliente mínimo de la Bot API (sin librerías de bots)
  telegramtest/          mock HTTP de la Bot API para tests
internal/store/          SQLite: temas, preguntas, offset, chats y usuarios vistos
internal/notify/         formato HTML, truncado, temas; Service.Send es la salida única a Telegram
internal/ask/            preguntas (ask.go), vista pública (view.go), lector de Telegram (poller.go)
internal/httpapi/        rutas HTTP y auth Bearer
internal/mcpserver/      tools MCP sobre los mismos servicios
client/                  tg-notify, tg-ask, hook de Claude Code, instalador
```

**Dependencias de terceros:**
- [`modelcontextprotocol/go-sdk`](https://github.com/modelcontextprotocol/go-sdk): el SDK oficial de MCP.
- [`modernc.org/sqlite`](https://gitlab.com/cznic/sqlite): SQLite en Go puro, así que no se necesita cgo.

Todo lo demás es la biblioteca estándar.

## Flujo de un aviso

```
POST /notify ─▶ httpapi ─▶ notify.Service.Notify ─▶ Format (HTML) ─▶ Send(topic)
                                                                      ├─ resuelve o crea el tema (store)
                                                                      └─ telegram.SendMessage (reintentos)
```

## Flujo de una pregunta

```
POST /questions ─▶ ask.Ask ─▶ store.Insert(pending) ─▶ notify.Send(botones) ─▶ store.MarkSent
                                     │
                                     └─▶ Poller.Wake()            (empieza a leer de Telegram)

Telegram ─(getUpdates)─▶ Poller ─▶ ask.HandleUpdate ─┬─ callback_query: allowlist → store.Answer → editar mensaje
                                                     └─ reply de texto: allowlist → store.Answer → editar mensaje
                                                              │
GET /questions/{id}?wait=50  ◀── broadcast (despierta al que espera)
POST /questions/{id}/ack     ─▶ store.Ack
```

## Decisiones de diseño

### Long polling bajo demanda, no webhook

Para *recibir* de Telegram solo hay dos opciones:
- **webhook:** Telegram llama a una URL HTTPS pública;
- **`getUpdates`:** el servicio consulta a Telegram.

Un webhook obliga a exponer el servicio a internet, así que se descartó.

`getUpdates` se usa con **long polling**: cada petición queda abierta hasta `POLL_WAIT_SECONDS` (50 s) y Telegram contesta en cuanto llega algo. Así se consigue latencia casi inmediata con ~1 petición cada 50 s. Además, en el modo `on-demand` (el default), el lector **solo corre mientras hay preguntas pendientes**, y en reposo no hay ninguna petición.

El lector confirma cada update a Telegram (vía `offset`) solo **después** de procesarlo y guardarlo. Telegram retiene durante 24 h los updates que no se confirmaron, por eso el TTL máximo de una pregunta es 24 h.

### Ack explícito del agente

Telegram confirma la entrega al servicio (offset). El agente confirma el consumo con `ack`. Hasta ese ack, la respuesta se le sigue entregando en cada lectura y aparece en `?unacked=1`. Así no se pierde una decisión si el agente se cae entre leerla y actuar.

### Espera del lado del servidor

`GET /questions/{id}?wait=N` mantiene la petición abierta y la despierta un canal en memoria cuando llega la respuesta. Es la misma idea que el long polling, aplicada entre el agente y el servicio: el agente no consulta cada segundo y la respuesta le llega al instante.

### MCP stateless

El handler MCP corre en modo stateless: cada POST es independiente. Si el contenedor se reinicia, los clientes conectados no pierden la sesión. El tope de 50 s en las esperas evita chocar con los timeouts de herramientas de los clientes MCP.

### SQLite en Go puro

Las preguntas, el offset y los temas tienen que sobrevivir a un reinicio. `modernc.org/sqlite` permite compilar con `CGO_ENABLED=0`, así que la imagen sigue siendo estática y distroless. Se usa una sola conexión con WAL, lo que evita `SQLITE_BUSY`.

### Quién puede responder

Una respuesta guía acciones de un agente, así que **solo los aprobadores del equipo de la pregunta** (miembros con rol `admin` o `aprobador` y cuenta de Telegram vinculada) pueden responder. Un clic de otra persona recibe una alerta de "No estás autorizado" y se registra en el log. Al arrancar, el equipo `default` se completa con `TELEGRAM_ALLOWED_USER_IDS` (ver `internal/store/bootstrap.go`). Las preguntas sin equipo usan esa variable directamente.

### Redacción del token

El token del bot va en la URL (`/bot<TOKEN>/método`), y `net/http` incluye la URL en sus errores (`*url.Error`). Por eso todo error del cliente pasa por `redact` antes de salir. Un test simula un error de red y verifica que el token no aparezca.

### Formato y truncado

El límite de Telegram (4096) se mide en unidades UTF-16 del **texto visible**. El texto crudo se recorta *antes* de escaparlo; así nunca se parte una entidad HTML como `&amp;`.

### Temas

Los temas se guardan por `(chat, nombre)` en `chat_topics`, porque cada equipo puede tener su propio grupo. Los temas de versiones anteriores (tabla `topics`) se copian al chat de `default` al arrancar, sin borrar la tabla original.

Hay un mutex que serializa la creación de temas, para no crear duplicados cuando llegan mensajes concurrentes. Si Telegram responde `message thread not found` (porque alguien borró el tema), el servicio lo recrea y reintenta una sola vez.

### Reintentos hacia Telegram

- **429:** se espera lo que indica `retry_after`.
- **5xx o error de red:** backoff exponencial (0.5 s, 1 s).
- Máximo 3 intentos.
- **400 con `migrate_to_chat_id`:** se registra un warning con el nuevo id y no se reintenta.

## Extender

- **Otro canal (Slack, ntfy…):** `notify.Service` y `ask.Service` dependen de interfaces pequeñas (`Sender`, `TG`, `Getter`). Un canal nuevo implementa esas interfaces.
- **Nueva tool MCP:** se agrega en `internal/mcpserver` reutilizando los servicios existentes. No dupliques lógica en los handlers.
- **Bandeja de mensajes libres** (que el agente lea mensajes escritos en un tema sin pregunta previa): el poller ya recibe `message`. Faltaría guardarlos por tema y exponerlos con su propio ack.
