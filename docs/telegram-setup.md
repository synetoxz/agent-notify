# Configurar Telegram

Esta guía es para hacerla una sola vez. Necesitas un bot, un grupo (de preferencia con temas) y tres ids: el del chat, el de los usuarios que pueden responder y el token del bot.

## 1. Crear el bot

1. Abre [@BotFather](https://t.me/BotFather) y manda `/newbot`.
2. Elige un nombre visible y un usuario que termine en `bot` (por ejemplo, `mi_lab_bot`).
3. BotFather te responde con el **token**, algo como `123456789:AA…`. Ponlo en `TELEGRAM_BOT_TOKEN` del `.env`.

> El token da control total del bot. No lo pegues en chats ni en issues, no lo subas al repo y no lo pongas en el código. Si se filtra, revócalo en BotFather con `/revoke`.

## 2. Crear el grupo

1. Crea un grupo nuevo y agrega al bot.
2. En la configuración del grupo activa **Topics** (Temas). Telegram lo convierte en *supergrupo* y su id pasa a empezar con `-100`.
3. Haz al bot **administrador** con el permiso **Manage topics** (Gestionar temas). Así el servicio puede crear temas cuando un agente manda `topic`. No le des más permisos de los necesarios.

Sin Topics también funciona: todo llega al chat principal, pero `topic` falla, porque no se pueden crear temas.

## 3. Modo privacidad

Por defecto los bots tienen el **modo privacidad activo**: en grupos solo ven comandos (`/start@tu_bot`), menciones y *replies* a sus propios mensajes. **Con eso basta para ATC**:

- los clics en botones siempre le llegan al bot;
- las respuestas de texto libre son *replies* a mensajes del bot;
- `whoami` usa un comando (`/start@tu_bot`).

No hace falta desactivarlo. Mantenerlo activo es más seguro: el bot no lee las conversaciones del grupo.

## 4. Obtener los ids

Con el servicio arriba (aunque sea en modo configuración):

```bash
docker compose exec atc /atc whoami 60
```

Durante esos 60 segundos, manda `/start@<usuario_de_tu_bot>` en el grupo. Cada persona que deba poder responder preguntas también tiene que mandarlo. La salida se ve así:

```
CHAT_ID         TITLE   TYPE        LAST_SEEN
-1001234567890  Mi Lab  supergroup  2026-12-02 00:02:07

USER_ID    NAME  USERNAME  ALLOWED  LAST_SEEN
123456789  Ana   ana       false    2026-12-02 00:02:07
```

En el `.env`:

```bash
TELEGRAM_CHAT_ID=-1001234567890
TELEGRAM_ALLOWED_USER_IDS=123456789          # varios: 123456789,987654321
```

Aplica los cambios con `docker compose up -d`.

## Problemas comunes

| Síntoma | Causa y solución |
|---|---|
| `whoami` no muestra nada | El mensaje no llegó en la ventana de escucha. Repite y manda el comando dirigido al bot (`/start@tu_bot`), no solo `/start` |
| `400 Bad Request: chat not found` | `TELEGRAM_CHAT_ID` equivocado, o el bot ya no es miembro del grupo |
| `400 … group chat was upgraded to a supergroup` | El grupo cambió de id al activar Topics. El log trae el nuevo id (`new_chat_id`); actualiza el `.env` |
| `400 … not enough rights to create a topic` | Al bot le falta el permiso *Manage topics* |
| `409 Conflict` en el log del lector | Otro proceso usa el mismo bot con `getUpdates` o tiene un webhook configurado. Un bot solo admite un lector |
| Al tocar un botón aparece "No estás autorizado" | Tu id no está en `TELEGRAM_ALLOWED_USER_IDS` |
