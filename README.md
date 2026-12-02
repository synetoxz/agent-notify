# ATC

**Notificaciones y decisiones por Telegram para tus agentes de código.**

ATC (*Agent Traffic Control*) es un servicio pequeño en Go que corre en Docker dentro de tu red local. La metáfora: tus agentes son vuelos que reportan su estado y piden autorización; tu equipo humano es la torre de control que decide. Antes se llamaba `agent-notify`; el renombrado mantiene compatibilidad (ver [Configuración](#configuración)).

Tus agentes (Claude Code, opencode, Kiro, scripts…) lo usan para:

- **Avisarte** cuando terminan una tarea, se bloquean o esperan permiso.
- **Preguntarte** con botones (o texto libre) y **leer tu respuesta** para seguir trabajando, aunque no estés frente a la computadora.

```
⏳ ¿Despliego a producción?
claude-code · mi-repo · laptop
Los tests pasaron; la migración 0042 es irreversible.
[ Sí, despliega ] [ No ] [ Espera ]
[ ✍️ Otra respuesta ]
```

Todo el tráfico sale hacia `api.telegram.org`: no hay webhook, ni puertos abiertos a internet, ni servicios de terceros.

## Características

- **Avisos** con formato (estado ✅ ❌ ℹ️ ⏳, título, agente, proyecto y host) y **temas** de grupo que se crean solos.
- **Preguntas** con botones, respuesta libre, expiración y una **lista de usuarios autorizados** para responder.
- **Entrega con ack:** la respuesta se le sigue entregando al agente hasta que confirma que la consumió, así que sobrevive a caídas.
- **Tres formas de usarlo:** HTTP, **MCP** (streamable HTTP) y dos CLIs en bash: `tg-notify` y `tg-ask`.
- **Backoffice web (`/ui`):** login con código de un solo uso que llega por Telegram y sesiones por cookie (ver [docs/backoffice.md](docs/backoffice.md)).
- **Tráfico bajo control:** solo consulta a Telegram mientras hay preguntas abiertas (configurable).
- **Imagen mínima:** distroless, sin root, filesystem de solo lectura, unos 20 MB y estado en SQLite.
- **El token nunca se filtra:** no aparece en logs, errores, la imagen ni el repo (hay tests que lo verifican).

## Cómo funciona

```
 agentes en tu red                      host con Docker                       Telegram
┌──────────────────┐  HTTP + Bearer   ┌──────────────────────────┐  HTTPS   ┌─────────────┐
│ tg-notify/tg-ask │ ───────────────▶ │ atc :8787                │ ───────▶ │ Bot API     │
│ MCP (Claude Code,│ ◀─────────────── │  /notify  /questions /mcp│ ◀─────── │ (long poll) │
│ opencode, Kiro)  │   respuesta      │  SQLite en un volumen    │          └──────┬──────┘
└──────────────────┘                  └──────────────────────────┘                 │
                                                                          tú, en el grupo
```

## Arranque rápido

Necesitas un host con Docker y Docker Compose, y una cuenta de Telegram. El host puede ser tu propia máquina o un servidor de tu red.

**1. Crea el bot y el grupo.** Los detalles están en [docs/telegram-setup.md](docs/telegram-setup.md).
- Habla con [@BotFather](https://t.me/BotFather), usa `/newbot` y guarda el token.
- Crea un grupo, actívale **Topics** y agrega al bot como administrador con el permiso *Manage topics*.

**2. Configura y levanta el servicio** en el host:

```bash
git clone https://github.com/synetoxz/atc.git && cd atc
cp .env.example .env && chmod 600 .env
# en .env pon TELEGRAM_BOT_TOKEN y ATC_API_TOKEN (genéralo con: openssl rand -hex 32)
docker compose up -d --build
```

Mientras falte `TELEGRAM_CHAT_ID`, el servicio arranca en **modo configuración**: los envíos responden 503, pero `whoami` funciona.

**3. Obtén los ids.** Necesitas el del chat y el tuyo, que es el usuario que podrá responder:

```bash
docker compose exec atc /atc whoami 60
# Durante esos 60 s manda en el grupo: /start@<usuario_de_tu_bot>
```

Copia el `CHAT_ID` (empieza con `-100`) a `TELEGRAM_CHAT_ID`, y tu `USER_ID` a `TELEGRAM_ALLOWED_USER_IDS`. Después aplica los cambios con `docker compose up -d`.

**4. Prueba:**

```bash
curl -s -H "Authorization: Bearer $ATC_API_TOKEN" \
  -d '{"message":"hola","status":"success"}' http://localhost:8787/notify
# {"message_id":42,"ok":true}
```

**5. Conecta tus agentes.** Hazlo en cada máquina donde corren:

```bash
./client/install.sh http://<host>:8787      # instala tg-notify, tg-ask, alias atc-notify/atc-ask y el hook de Claude Code
$EDITOR ~/.config/atc/env                     # pon ATC_API_TOKEN
tg-notify -s success -t "Prueba" "desde la CLI"
ans=$(tg-ask -o "Sí" -o "No" "¿Funciona?") && echo "respondiste: $ans"
```

Para registrar el MCP en Claude Code, opencode o Kiro, sigue [docs/agents.md](docs/agents.md).

## Uso

**Desde la CLI:**

```bash
tg-notify -s success -t "Build listo" "main verde en 4m12s"     # avisar
tg-notify -s error -T deploys "falló el deploy de staging"       # en el tema "deploys"
ans=$(tg-ask -o "Sí, despliega" -o "No" -t Deploy "¿Despliego a prod?")   # preguntar y esperar
tg-ask -x "¿Qué nombre le pongo al release?"                      # solo texto libre
```

`tg-ask` imprime la respuesta y sale con **0** si respondiste, **2** si la pregunta expiró o se canceló, y **3** si el servicio no responde.

**Por MCP**, las tools son `notify`, `ask`, `get_answer`, `ack_answer`, `cancel_question` y `list_unacked`. El flujo típico de una pregunta:

```
ask(question, options) → get_answer(id, wait_seconds=50) mientras status == "pending" → actuar → ack_answer(id)
```

**Por HTTP**, todo está en la referencia: [docs/api.md](docs/api.md).

## Configuración

Todo se configura en el `.env` del host. La lista completa está en [.env.example](.env.example).

| Variable | Obligatoria | Default | Para qué |
|---|---|---|---|
| `TELEGRAM_BOT_TOKEN` | sí | — | Token del bot |
| `TELEGRAM_CHAT_ID` | sí | — | Grupo destino (`-100…`) |
| `ATC_API_TOKEN` | sí | — | Bearer compartido con los agentes (mín. 32 caracteres) |
| `TELEGRAM_ALLOWED_USER_IDS` | para preguntas | — | Quién puede responder (ids separados por coma) |
| `ATC_PORT` | no | `8787` | Puerto HTTP |
| `ATC_DATA_VOLUME` | no | `atc_data` | Nombre del volumen de datos (ver abajo) |
| `POLL_MODE` | no | `on-demand` | `on-demand`: solo lee de Telegram con preguntas abiertas. También `always` u `off` |
| `POLL_WAIT_SECONDS` | no | `50` | Cuánto retiene Telegram cada petición de lectura (long polling) |
| `POLL_INTERVAL_SECONDS` | no | `0` | Pausa extra entre lecturas |
| `QUESTION_TTL_SECONDS` | no | `3600` | Vigencia por defecto de una pregunta |
| `TELEGRAM_API_BASE` | no | `https://api.telegram.org` | Para tests con un mock |
| `ATC_UI` | no | `on` | Backoffice web `/ui`: `off` lo desactiva (ver [docs/backoffice.md](docs/backoffice.md)) |
| `ATC_PUBLIC_URL` | no | — | URL pública `https://…` (o `http://…`): pone `Secure` en las cookies y sirve para verificar el `Origin` en los POST de `/ui` |
| `ATC_AUDIT_RETENTION_DAYS` | no | `180` | Días que se conserva la bitácora de auditoría; `0` no la purga (ver [docs/backoffice.md](docs/backoffice.md)) |

**Compatibilidad con agent-notify:** las variables viejas `NOTIFY_API_TOKEN` y `NOTIFY_PORT` siguen valiendo en el servidor (con un warning de obsolescencia en el log); si están `ATC_API_TOKEN`/`ATC_PORT`, ganan. Los clientes bash (`tg-notify`, `tg-ask`) aceptan `ATC_URL`, `ATC_API_TOKEN` y `ATC_AGENT`, y si no están, usan las viejas `NOTIFY_URL`, `NOTIFY_API_TOKEN` y `NOTIFY_AGENT`; la config vive en `~/.config/atc/env` y si no existe se lee `~/.config/agent-notify/env`. En compose, pon `ATC_DATA_VOLUME=agent-notify_data` para conservar los datos de una instalación anterior (ver [docs/deploy.md](docs/deploy.md)).

## Documentación

| Guía | Contenido |
|---|---|
| [docs/telegram-setup.md](docs/telegram-setup.md) | Bot, grupo, temas, permisos, modo privacidad e ids |
| [docs/backoffice.md](docs/backoffice.md) | Backoffice web: login con código de un solo uso, sesiones y seguridad |
| [docs/admin.md](docs/admin.md) | Administración: equipos, miembros, proyectos y llaves de agente |
| [docs/deploy.md](docs/deploy.md) | Despliegue, red y firewall, actualización (incluida la migración desde agent-notify), respaldo, rollback y diagnóstico |
| [docs/agents.md](docs/agents.md) | Integración con Claude Code (MCP, hooks, skill), opencode, Kiro y scripts |
| [docs/api.md](docs/api.md) | Referencia de HTTP, MCP y CLIs |
| [docs/architecture.md](docs/architecture.md) | Diseño interno y por qué se decidió así |
| [docs/security.md](docs/security.md) | Modelo de amenazas, manejo de secretos y recomendaciones |
| [docs/roadmap.md](docs/roadmap.md) | Hacia ATC: equipos, llaves por agente, backoffice y fases |
| [AGENTS.md](AGENTS.md) | Para agentes (y humanos) que modifican este repo |

## Desarrollo

No necesitas Go instalado: todo se compila y se prueba en Docker.

```bash
docker build --target test .        # go vet + go test -race (usa un mock de Telegram)
docker compose up -d --build        # levanta el servicio con tu .env
```

Las convenciones del código están en [AGENTS.md](AGENTS.md).

## Licencia

[MIT](LICENSE) © 2026 Ernesto Jiménez Villaseñor
