// Package web implementa el backoffice HTTP (/ui): login con código de un
// solo uso que el bot manda por privado, sesiones por cookie y las pantallas
// mínimas. La lógica de datos vive en store; aquí solo está la capa HTTP,
// el CSRF, los límites por IP y el render.
package web

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"atc/internal/admin"
	"atc/internal/ask"
	"atc/internal/identity"
	"atc/internal/notify"
	"atc/internal/store"
	"atc/internal/telegram"
)

const (
	// codeTTL: vida del código de login (y lo que dice el mensaje).
	codeTTL = 5 * time.Minute
	// loginNonceTTL: vida de la cookie atc_login que liga el código al navegador.
	loginNonceTTL = 10 * time.Minute
	// sessionIdle y sessionMax: la sesión muere tras 12 h sin uso o a la semana.
	sessionIdle = 12 * time.Hour
	sessionMax  = 7 * 24 * time.Hour

	// Límites por IP (ventana deslizante en memoria).
	ipWindow     = 10 * time.Minute
	codeReqPerIP = 10 // pedidos de código cada 10 min
	codeTryPerIP = 20 // intentos de código cada 10 min
)

// Sender es lo que el backoffice necesita para mandar el código por privado.
// Lo implementa *notify.Service con Dest{ChatID: <user id>}.
type Sender interface {
	Send(ctx context.Context, dest notify.Dest, params telegram.SendParams) (msgID, threadID int, err error)
}

// BotInfo regresa los datos del bot (para el enlace "abre @<bot> e Iniciar").
// Lo implementa *telegram.Client con GetMe.
type BotInfo interface {
	GetMe(ctx context.Context) (telegram.User, error)
}

// Listener pone al poller a escuchar updates unos segundos aunque no haya
// preguntas pendientes (issue #31, "Buscar grupos"). Lo implementa
// *ask.Poller con Listen. Se inyecta aparte para poder probar el backoffice
// sin poller.
type Listener interface {
	Listen(d time.Duration)
}

type Deps struct {
	Store     *store.Store
	Sender    Sender         // nil: los códigos no se pueden mandar (el login queda inutilizable)
	Bot       BotInfo        // nil: la ayuda no menciona al @usuario del bot
	Admins    map[int64]bool // admins de instancia (TELEGRAM_ALLOWED_USER_IDS)
	Ask       *ask.Service   // nil (tests): las preguntas se ven pero no se pueden responder desde la web
	Listener  Listener       // nil (tests): el botón "Buscar grupos" no escucha
	PublicURL string         // ATC_PUBLIC_URL (scheme+host) para CSRF y Secure de cookies
	Now       func() time.Time
	Log       *slog.Logger
}

type Service struct {
	Deps
	limCode, limTry *ipLimiter

	// admin: la lógica de administración (issue #23). Usa el mismo reloj
	// inyectado que el resto del servicio.
	admin *admin.Service

	meMu     sync.Mutex
	meCached string

	inflight sync.WaitGroup // envíos de código en segundo plano
}

func New(d Deps) *Service {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Log == nil {
		d.Log = slog.Default()
	}
	if d.Admins == nil {
		d.Admins = map[int64]bool{}
	}
	asvc := admin.New(d.Store)
	asvc.Log = d.Log
	return &Service{Deps: d,
		admin:   asvc,
		limCode: newIPLimiter(codeReqPerIP, ipWindow, d.Now),
		limTry:  newIPLimiter(codeTryPerIP, ipWindow, d.Now),
	}
}

// Cleanup purga el estado interno de los límites por IP. La llama el ciclo
// de purga del servidor (cada hora).
func (s *Service) Cleanup() {
	s.limCode.cleanup()
	s.limTry.cleanup()
}

// Register monta las rutas /ui en el mux del servidor. Todas llevan las
// cabeceras de seguridad; los POST llevan además la verificación de CSRF y
// exigen sesión (los formularios usan el patrón POST + redirect 303 a GET).
func (s *Service) Register(mux *http.ServeMux) {
	mux.Handle("GET /ui/login", s.secure(http.HandlerFunc(s.loginForm)))
	mux.Handle("POST /ui/login", s.secure(s.csrf(http.HandlerFunc(s.loginRequest))))
	mux.Handle("POST /ui/login/code", s.secure(s.csrf(http.HandlerFunc(s.loginCode))))
	mux.Handle("GET /ui/{$}", s.secure(s.uiAuth(http.HandlerFunc(s.home))))
	mux.Handle("POST /ui/logout", s.secure(s.csrf(s.uiAuth(http.HandlerFunc(s.logout)))))
	mux.Handle("GET /ui/assets/style.css", s.secure(http.HandlerFunc(s.style)))

	// Backoffice (issue #23): pantallas y mutaciones de administración.
	post := func(h http.HandlerFunc) http.Handler { return s.secure(s.csrf(s.uiAuth(http.HandlerFunc(h)))) }
	get := func(h http.HandlerFunc) http.Handler { return s.secure(s.uiAuth(http.HandlerFunc(h))) }
	mux.Handle("GET /ui/teams/{team}", get(s.teamScreen))
	mux.Handle("GET /ui/questions", get(s.questionsScreen))
	mux.Handle("GET /ui/questions/{id}", get(s.questionScreen))
	mux.Handle("POST /ui/questions/{id}/answer", post(s.questionAnswerUI))
	mux.Handle("GET /ui/audit", get(s.auditScreen))
	mux.Handle("POST /ui/teams", post(s.teamCreateUI))
	mux.Handle("POST /ui/chats/listen", post(s.chatsListenUI))
	mux.Handle("POST /ui/teams/{team}/settings", post(s.teamSettingsUI))
	mux.Handle("POST /ui/teams/{team}/delete", post(s.teamDeleteUI))
	mux.Handle("POST /ui/teams/{team}/members", post(s.memberAddUI))
	mux.Handle("POST /ui/teams/{team}/projects", post(s.projectAddUI))
	mux.Handle("POST /ui/teams/{team}/keys", post(s.keyCreateUI))
	mux.Handle("POST /ui/members/{id}", post(s.memberEditUI))
	mux.Handle("POST /ui/members/{id}/remove", post(s.memberRemoveUI))
	mux.Handle("POST /ui/projects/{id}", post(s.projectEditUI))
	mux.Handle("POST /ui/projects/{id}/remove", post(s.projectRemoveUI))
	mux.Handle("POST /ui/keys/{id}/revoke", post(s.keyRevokeUI))
}

func (s *Service) now() time.Time { return s.Now().UTC() }

// ---------- middlewares ----------

// secure pone las cabeceras de seguridad de todas las páginas de /ui.
func (s *Service) secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

// csrf exige, en todo método que no sea GET, que Origin (o Referer si falta
// Origin) coincida con el host del request o con el scheme+host de
// ATC_PUBLIC_URL. Junto con SameSite=Strict en las cookies basta: si faltan
// ambos encabezados la petición no puede venir de un navegador normal.
func (s *Service) csrf(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin == "" {
			origin = r.Header.Get("Referer")
		}
		if origin == "" {
			s.Log.Warn("csrf: sin Origin ni Referer", "path", r.URL.Path, "remote", ipOf(r))
			s.renderError(w, http.StatusForbidden, "Petición rechazada.")
			return
		}
		u, err := parseOrigin(origin)
		if err != nil || u.Host == "" {
			s.Log.Warn("csrf: encabezado ilegible", "path", r.URL.Path, "remote", ipOf(r))
			s.renderError(w, http.StatusForbidden, "Petición rechazada.")
			return
		}
		// El scheme del request no es visible detrás de un proxy; el host es lo
		// que distingue a un sitio ajeno. Con ATC_PUBLIC_URL se exige además
		// que el scheme coincida con el suyo.
		hostOK := u.Host == r.Host
		if !hostOK && s.PublicURL != "" {
			if pu, err := parseOrigin(s.PublicURL); err == nil {
				hostOK = u.Scheme == pu.Scheme && u.Host == pu.Host
			}
		}
		if !hostOK {
			s.Log.Warn("csrf: origen ajeno", "path", r.URL.Path, "remote", ipOf(r))
			s.renderError(w, http.StatusForbidden, "Petición rechazada.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func parseOrigin(raw string) (*url.URL, error) {
	return url.Parse(strings.TrimSpace(raw))
}

// uiAuth carga la sesión web y pone la identidad en el contexto. Sin sesión
// válida manda al login (303). Los permisos se calculan aquí, en cada request,
// desde members: quitar a alguien de un equipo surte efecto al momento.
func (s *Service) uiAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(cookieSession)
		if err == nil {
			if ws, err := s.Store.LookupWebSession(c.Value, s.now(), sessionIdle); err == nil {
				id := identity.Identity{
					Admin:     s.Admins[ws.TelegramUserID],
					WebUserID: ws.TelegramUserID,
					Teams:     s.teamsFor(ws.TelegramUserID),
				}
				next.ServeHTTP(w, r.WithContext(identity.With(r.Context(), id)))
				return
			}
		}
		http.Redirect(w, r, "/ui/login", http.StatusSeeOther)
	})
}

// teamsFor calcula el mapa team->rol del usuario (nunca falla la página por
// un error de lectura; solo se loguea y se responde con lo que se pudo leer).
func (s *Service) teamsFor(tgID int64) map[string]string {
	ms, err := s.Store.MembershipsFor(tgID)
	if err != nil {
		s.Log.Error("web: no se pudo leer las membresías", "err", err)
		return map[string]string{}
	}
	teams := map[string]string{}
	for _, m := range ms {
		teams[m.TeamID] = m.Role
	}
	return teams
}

// ---------- helpers ----------

// ipOf: la IP de la conexión (r.RemoteAddr). No se confía en X-Forwarded-For:
// detrás de un proxy todos los visitantes compartirían la IP del proxy y un
// atacante puede falsificar ese encabezado. Ver docs/backoffice.md.
func ipOf(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// resolveUser interpreta lo que escribió la persona: "@usuario" (resuelto con
// seen_users, case-insensitive) o id numérico directo. Devuelve el id de
// Telegram y si existe una cuenta con ese dato.
func (s *Service) resolveUser(user string) (int64, bool) {
	user = strings.TrimSpace(user)
	if user == "" {
		return 0, false
	}
	if name, ok := strings.CutPrefix(user, "@"); ok {
		id, err := s.Store.LookupSeenUsername(name)
		return id, err == nil
	}
	id, err := strconv.ParseInt(user, 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// eligible indica quién puede entrar: admin de instancia o miembro con esa
// cuenta de Telegram en algún equipo.
func (s *Service) eligible(tgID int64) bool {
	if s.Admins[tgID] {
		return true
	}
	ok, err := s.Store.IsMember(tgID)
	if err != nil {
		s.Log.Error("web: no se pudo revisar la membresía", "err", err)
		return false
	}
	return ok
}

// botUsername regresa el @usuario del bot (con caché). "" si no se sabe.
func (s *Service) botUsername(ctx context.Context) string {
	s.meMu.Lock()
	defer s.meMu.Unlock()
	if s.meCached != "" {
		return s.meCached
	}
	if s.Bot == nil {
		return ""
	}
	u, err := s.Bot.GetMe(ctx)
	if err != nil {
		s.Log.Warn("web: no se pudo leer el usuario del bot", "error", err.Error())
		return ""
	}
	s.meCached = u.Username
	return s.meCached
}
