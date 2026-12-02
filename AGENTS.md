# AGENTS.md

Guía para agentes de código (y humanos) que **modifican** este repo. Si lo que buscas es **usar** el servicio, ve a [README.md](README.md) y [docs/agents.md](docs/agents.md).

## Qué es

Un servicio HTTP en Go (`cmd/atc`, *Agent Traffic Control*; antes se llamaba `agent-notify`) que manda avisos y preguntas con botones a un grupo de Telegram y entrega las respuestas a los agentes (por HTTP, MCP y las CLIs). El diseño y sus decisiones están en [docs/architecture.md](docs/architecture.md).

## Flujo de trabajo: todo en Docker

No asumas que Go está instalado. Compila y prueba con Docker:

```bash
docker build --target test .          # go vet + go test -race ./...
docker build -t atc:dev .     # imagen final
```

Para iterar rápido con una caché de módulos:

```bash
docker run --rm -v "$PWD":/src -w /src golang:1.27 sh -c 'gofmt -l . ; go vet ./... && go test -race ./...'
```

Antes de proponer un cambio:
1. `gofmt` no reporta archivos.
2. `go vet` está limpio.
3. `go test -race ./...` pasa.
4. `shellcheck` está limpio si tocaste los scripts de `client/` o `scripts/`.

La CI (`.github/workflows/test.yml`) corre lo mismo.

## Reglas del código

- **Telegram solo se toca desde `internal/telegram`.** El resto del código depende de interfaces pequeñas (`notify.Sender`, `ask.TG`, `ask.Getter`) para poder probarse con el mock.
- **`notify.Service.Send` es la única salida de mensajes.** Ahí se resuelven los temas y la recuperación de `thread not found`. No llames `SendMessage` directo desde otros paquetes.
- **HTTP y MCP son capas delgadas** sobre `notify.Service` y `ask.Service`. La lógica nueva va en los servicios, no en los handlers.
- **Nunca expongas el token del bot.** Los errores del cliente pasan por `redact`. Si agregas rutas de error, agrega también el test (ver `TestNetworkErrorRedactsToken`).
- **No loguees el cuerpo de los mensajes ni los tokens.** Una línea JSON por evento (`notify`, `ask`, `answered`, `ack`, `expired`).
- **Escapa todo input con `notify.Escape`**, porque los mensajes van en `parse_mode=HTML`.
- **Cambios de esquema SQLite:** deben ser aditivos (`CREATE … IF NOT EXISTS`, `ALTER TABLE … ADD COLUMN`) y compatibles con bases existentes.
- **Sin dependencias nuevas** salvo que sea imprescindible. La imagen debe seguir compilando con `CGO_ENABLED=0`.
- **Los textos para el usuario van en español**: mensajes de Telegram, errores de la API y descripciones de las tools MCP.

## Tests

- Usa `internal/telegram/telegramtest` (un mock HTTP de la Bot API) vía `TELEGRAM_API_BASE`. **Nunca uses la API real de Telegram en tests.**
- Cada comportamiento nuevo hacia Telegram necesita su caso en el mock y su test, para el camino feliz y para los errores.
- Las esperas y los relojes se pueden inyectar (`telegram.WithSleep`, `ask.Service.SetNow`); no metas `sleep` largos.

## Seguridad y secretos

- `.env` nunca se versiona ni se copia a la imagen. No agregues secretos a `Dockerfile` ni a `compose.yaml`.
- No pongas ids reales de chats o usuarios, tokens ni hostnames de tu red en el código, los tests o la documentación. Usa ejemplos (`-1001234567890`, `123456789`, `<host>`).

## Mapa rápido

| Quiero… | Archivo |
|---|---|
| Cambiar el formato de los mensajes | `internal/notify/format.go` |
| Agregar un campo a las preguntas | `internal/ask/ask.go`, `internal/ask/view.go`, `internal/store/store.go` |
| Agregar una ruta HTTP | `internal/httpapi/httpapi.go` |
| Agregar una tool MCP | `internal/mcpserver/mcpserver.go` |
| Agregar una variable de entorno | `internal/config/config.go`, `.env.example`, README (tabla de configuración). Si la renombras, mantén compatibilidad con el nombre viejo vía `envCompat` (ver `ATC_*` vs `NOTIFY_*`) |
| Cambiar la CLI | `client/tg-notify`, `client/tg-ask` (bash 3.2 compatible: macOS) |
