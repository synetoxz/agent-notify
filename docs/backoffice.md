# Backoffice web (`/ui`)

El backoffice es la interfaz web del servicio (issue #22). Hoy tiene lo mínimo:
entrar con un código de un solo uso que el bot manda por Telegram y una página
de inicio; las pantallas de administración (equipos, miembros, auditoría)
llegan con el issue #23.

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
  `Cache-Control: no-store`. Sin JavaScript.
- **Auditoría:** `login.ok` y `login.fail` quedan en la bitácora con actor
  `web:<id>`; nunca se registran el código, el nonce ni tokens.
- **Purga:** cada hora se borran códigos vencidos y sesiones cerradas hace
  más de 30 días.

## Configuración

| Variable | Default | Efecto |
|---|---|---|
| `ATC_UI` | `on` | `off` desactiva el backoffice por completo (no hay rutas `/ui`) |
| `ATC_PUBLIC_URL` | — | URL pública del servicio (`https://…`): `Secure` en cookies y verificación de `Origin` |

Nota: si sirves `/ui` por HTTP plano dentro de tu red, no pongas
`ATC_PUBLIC_URL`; las cookies seguirán funcionando sin `Secure`. Ponlo solo si
el tráfico pasa por TLS (proxy o túnel), y con la URL exacta
(scheme + host) que usa el navegador.

`ATC_UI=off` está pensado para quien solo quiere el servicio de notificaciones
como hasta ahora: sin la variable el backoffice queda activo, pero nadie sin
acceso puede entrar.

## Por qué la respuesta no revela quién es miembro

Pedir un código responde siempre la misma pantalla, y el código se manda en segundo plano: si la respuesta esperara a Telegram, tardaría más para las cuentas reales y el tiempo delataría quién es miembro.
