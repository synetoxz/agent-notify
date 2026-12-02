// Package httpapi expone /healthz, /notify, /questions, /admin/seen y monta el handler MCP.
package httpapi

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"atc/internal/admin"
	"atc/internal/ask"
	"atc/internal/identity"
	"atc/internal/notify"
	"atc/internal/store"
	"atc/internal/web"
)

const maxBody = 64 << 10

// KeyLookup resuelve una llave de agente (lo implementa *store.Store).
type KeyLookup interface {
	LookupAgentKey(raw string, now time.Time) (*store.AgentKey, error)
}

type Deps struct {
	Notify   *notify.Service
	Ask      *ask.Service
	Poller   *ask.Poller
	APIToken string
	Keys     KeyLookup    // puede ser nil: solo se acepta el token admin
	Store    *store.Store // puede ser nil (tests): sin Store no se registran /v1/admin
	MCP      http.Handler // puede ser nil (tests)
	Web      *web.Service // puede ser nil (ATC_UI=off): no se registran /ui
	Log      *slog.Logger
}

type Server struct {
	Deps
	apiToken []byte
	Admin    *admin.Service // solo si hay Store (la crea adminRoutes)
}

func New(d Deps) http.Handler {
	if d.Log == nil {
		d.Log = slog.Default()
	}
	s := &Server{Deps: d, apiToken: []byte(d.APIToken)}
	notifyScope := func(h http.HandlerFunc) http.Handler { return s.auth(s.scope(identity.ScopeNotify, h)) }
	askScope := func(h http.HandlerFunc) http.Handler { return s.auth(s.scope(identity.ScopeAsk, h)) }
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.Handle("POST /notify", notifyScope(s.notify))
	mux.Handle("POST /questions", askScope(s.createQuestion))
	mux.Handle("GET /questions", askScope(s.listQuestions))
	mux.Handle("GET /questions/{id}", askScope(s.getQuestion))
	mux.Handle("POST /questions/{id}/ack", askScope(s.ackQuestion))
	mux.Handle("DELETE /questions/{id}", askScope(s.cancelQuestion))
	mux.Handle("GET /admin/seen", s.auth(s.adminOnly(s.seen)))
	if d.Store != nil {
		s.adminRoutes(mux)
	}
	if d.Web != nil {
		// El backoffice web: rutas /ui con sus propias cookies y middlewares.
		// Las sesiones web no autentican /v1, /notify, /questions ni /mcp:
		// esos siguen exigiendo el bearer; y el bearer no autentica /ui.
		d.Web.Register(mux)
	}
	if d.MCP != nil {
		// Los permisos de cada tool se revisan dentro del handler MCP.
		mux.Handle("/mcp", s.auth(d.MCP))
	}
	return mux
}

// auth resuelve el bearer: primero el token admin (comparación en tiempo
// constante) y luego las llaves de agente. Guarda la identidad en el contexto.
func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok, err := s.resolve(r)
		if err != nil {
			s.Log.Error("auth: error al buscar la llave", "path", r.URL.Path, "err", err)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "error interno"})
			return
		}
		if !ok {
			s.Log.Warn("auth rechazada", "path", r.URL.Path, "remote", r.RemoteAddr)
			w.Header().Set("WWW-Authenticate", `Bearer realm="atc"`)
			writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
			return
		}
		next.ServeHTTP(w, r.WithContext(identity.With(r.Context(), id)))
	})
}

func (s *Server) resolve(r *http.Request) (identity.Identity, bool, error) {
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return identity.Identity{}, false, nil
	}
	got = strings.TrimSpace(got)
	if subtle.ConstantTimeCompare([]byte(got), s.apiToken) == 1 {
		return identity.Identity{Admin: true}, true, nil
	}
	if s.Keys == nil {
		return identity.Identity{}, false, nil
	}
	k, err := s.Keys.LookupAgentKey(got, time.Now())
	if errors.Is(err, store.ErrNotFound) {
		return identity.Identity{}, false, nil
	}
	if err != nil {
		return identity.Identity{}, false, err
	}
	return identity.Identity{KeyID: k.ID, KeyName: k.Name, TeamID: k.TeamID, Scopes: k.Scopes}, true, nil
}

// scope exige un permiso a la identidad ya autenticada.
func (s *Server) scope(scope string, next http.HandlerFunc) http.Handler {
	return s.guard(func(id identity.Identity) error { return id.Require(scope) }, next)
}

// adminOnly exige el token admin.
func (s *Server) adminOnly(next http.HandlerFunc) http.Handler {
	return s.guard(identity.Identity.RequireAdmin, next)
}

func (s *Server) guard(check func(identity.Identity) error, next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, _ := identity.From(r.Context())
		if err := check(id); err != nil {
			s.Log.Warn("permiso denegado", "path", r.URL.Path, "key_id", id.KeyID)
			writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		next(w, r)
	})
}

// team es el equipo al que se limita la petición: el de la llave, o "" (todos)
// para el administrador.
func team(r *http.Request) string {
	id, _ := identity.From(r.Context())
	return id.TeamID
}

// source es la etiqueta de origen para los logs de los servicios.
func source(r *http.Request) string {
	id, _ := identity.From(r.Context())
	return id.Source("http")
}

func (s *Server) healthz(w http.ResponseWriter, _ *http.Request) {
	out := map[string]any{"ok": true, "configured": s.Notify.Configured()}
	if s.Poller != nil {
		out["poller"] = s.Poller.Status()
	}
	writeJSON(w, http.StatusOK, out)
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(v); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "JSON inválido: " + err.Error()})
		return false
	}
	return true
}

func (s *Server) notify(w http.ResponseWriter, r *http.Request) {
	var req notify.Request
	if !decode(w, r, &req) {
		return
	}
	res, err := s.Notify.Notify(r.Context(), source(r), req)
	switch {
	case errors.Is(err, notify.ErrInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
	case errors.Is(err, notify.ErrNotConfigured):
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": err.Error()})
	case err != nil:
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
	default:
		out := map[string]any{"ok": true, "message_id": res.MessageID}
		if res.ThreadID != 0 {
			out["thread_id"] = res.ThreadID
		}
		writeJSON(w, http.StatusOK, out)
	}
}

func (s *Server) askErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ask.ErrInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
	case errors.Is(err, notify.ErrNotConfigured):
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": err.Error()})
	case errors.Is(err, store.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "pregunta no encontrada"})
	default:
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
	}
}

func (s *Server) createQuestion(w http.ResponseWriter, r *http.Request) {
	var req ask.Request
	if !decode(w, r, &req) {
		return
	}
	req.TeamID = team(r)
	q, err := s.Ask.Ask(r.Context(), source(r), req)
	if err != nil {
		s.askErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, ask.ToView(q))
}

// GET /questions/{id}?wait=N : si está pendiente, espera hasta N s (máx. 50) a que se resuelva.
func (s *Server) getQuestion(w http.ResponseWriter, r *http.Request) {
	wait := 0
	if v := r.URL.Query().Get("wait"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "wait debe ser segundos (0-50)"})
			return
		}
		wait = n
	}
	q, err := s.Ask.Get(r.Context(), team(r), r.PathValue("id"), time.Duration(wait)*time.Second)
	if err != nil {
		s.askErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ask.ToView(q))
}

// GET /questions?status=answered&unacked=1&agent=…&project=…&limit=…
func (s *Server) listQuestions(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	unacked := q.Get("unacked") == "1" || q.Get("unacked") == "true"
	qs, err := s.Ask.List(store.Filter{TeamID: team(r), Status: q.Get("status"), Unacked: unacked,
		Agent: q.Get("agent"), Project: q.Get("project"), Limit: limit})
	if err != nil {
		s.askErr(w, err)
		return
	}
	out := make([]ask.View, 0, len(qs))
	for _, x := range qs {
		out = append(out, ask.ToView(x))
	}
	writeJSON(w, http.StatusOK, map[string]any{"questions": out})
}

func (s *Server) ackQuestion(w http.ResponseWriter, r *http.Request) {
	q, err := s.Ask.Ack(team(r), r.PathValue("id"))
	if err != nil {
		s.askErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ask.ToView(q))
}

func (s *Server) cancelQuestion(w http.ResponseWriter, r *http.Request) {
	q, err := s.Ask.Cancel(r.Context(), team(r), r.PathValue("id"))
	if err != nil {
		s.askErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ask.ToView(q))
}

// GET /admin/seen?listen=N : escucha N s (máx. 80) y lista chats y usuarios vistos.
// Sirve para obtener TELEGRAM_CHAT_ID y los ids de TELEGRAM_ALLOWED_USER_IDS.
func (s *Server) seen(w http.ResponseWriter, r *http.Request) {
	if n, _ := strconv.Atoi(r.URL.Query().Get("listen")); n > 0 && s.Poller != nil {
		d := time.Duration(min(n, 80)) * time.Second
		s.Poller.Listen(d)
		select {
		case <-time.After(d):
		case <-r.Context().Done():
			return
		}
	}
	chats, users, err := s.Ask.Seen()
	if err != nil {
		s.askErr(w, err)
		return
	}
	if chats == nil {
		chats = []store.SeenChat{}
	}
	if users == nil {
		users = []store.SeenUser{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"chats": chats, "users": users})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
