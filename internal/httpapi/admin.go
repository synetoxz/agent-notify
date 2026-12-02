// Rutas de administración (/v1/admin): CRUD de equipos, miembros, proyectos y
// llaves de agente. Todas exigen el token admin (NOTIFY_API_TOKEN); una llave
// de agente recibe 403. Los {team} de la ruta aceptan id o slug.
package httpapi

import (
	"errors"
	"log/slog"
	"net/http"
	"time"

	"agent-notify/internal/store"
)

// adminRoutes registra las rutas /v1/admin. Solo se llama si hay Store.
func (s *Server) adminRoutes(mux *http.ServeMux) {
	admin := func(h http.HandlerFunc) http.Handler { return s.auth(s.adminOnly(h)) }
	mux.Handle("GET /v1/admin/teams", admin(s.teamsList))
	mux.Handle("POST /v1/admin/teams", admin(s.teamCreate))
	mux.Handle("GET /v1/admin/teams/{team}", admin(s.teamGet))
	mux.Handle("PATCH /v1/admin/teams/{team}", admin(s.teamUpdate))
	mux.Handle("DELETE /v1/admin/teams/{team}", admin(s.teamDelete))
	mux.Handle("GET /v1/admin/teams/{team}/members", admin(s.membersList))
	mux.Handle("POST /v1/admin/teams/{team}/members", admin(s.memberCreate))
	mux.Handle("PATCH /v1/admin/members/{id}", admin(s.memberUpdate))
	mux.Handle("DELETE /v1/admin/members/{id}", admin(s.memberDelete))
	mux.Handle("GET /v1/admin/teams/{team}/projects", admin(s.projectsList))
	mux.Handle("POST /v1/admin/teams/{team}/projects", admin(s.projectCreate))
	mux.Handle("PATCH /v1/admin/projects/{id}", admin(s.projectUpdate))
	mux.Handle("DELETE /v1/admin/projects/{id}", admin(s.projectDelete))
	mux.Handle("GET /v1/admin/teams/{team}/keys", admin(s.keysList))
	mux.Handle("POST /v1/admin/teams/{team}/keys", admin(s.keyCreate))
	mux.Handle("DELETE /v1/admin/keys/{id}", admin(s.keyDelete))
}

// ---------- vistas JSON ----------

type teamView struct {
	ID        string    `json:"id"`
	Slug      string    `json:"slug"`
	Name      string    `json:"name"`
	ChatID    string    `json:"chat_id"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func toTeamView(t *store.Team) teamView {
	return teamView{t.ID, t.Slug, t.Name, t.ChatID, t.CreatedAt, t.UpdatedAt}
}

type memberView struct {
	ID             string    `json:"id"`
	TeamID         string    `json:"team_id"`
	Name           string    `json:"name"`
	TelegramUserID *int64    `json:"telegram_user_id"`
	Role           string    `json:"role"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

func toMemberView(m *store.Member) memberView {
	return memberView{m.ID, m.TeamID, m.Name, m.TelegramUserID, m.Role, m.CreatedAt, m.UpdatedAt}
}

type projectView struct {
	ID        string    `json:"id"`
	TeamID    string    `json:"team_id"`
	Name      string    `json:"name"`
	Topic     string    `json:"topic"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func toProjectView(p *store.Project) projectView {
	return projectView{p.ID, p.TeamID, p.Name, p.Topic, p.CreatedAt, p.UpdatedAt}
}

// keyView es la vista pública de una llave: nunca incluye el hash ni el token.
type keyView struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Prefix     string     `json:"prefix"`
	Scopes     []string   `json:"scopes"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	RevokedAt  *time.Time `json:"revoked_at"`
}

func toKeyView(k *store.AgentKey) keyView {
	return keyView{k.ID, k.Name, k.Prefix, k.Scopes, k.CreatedAt, k.LastUsedAt, k.RevokedAt}
}

// ---------- helpers ----------

// adminErr mapea los errores del store a la respuesta HTTP.
func adminErr(w http.ResponseWriter, log *slog.Logger, err error) {
	switch {
	case errors.Is(err, store.ErrInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
	case errors.Is(err, store.ErrConflict):
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": err.Error()})
	case errors.Is(err, store.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": err.Error()})
	default:
		log.Error("admin: error interno", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "error interno"})
	}
}

// teamByRef busca {team} por id y, si no existe, por slug.
func (s *Server) teamByRef(ref string) (*store.Team, error) {
	t, err := s.Store.GetTeam(ref)
	if errors.Is(err, store.ErrNotFound) {
		return s.Store.GetTeamBySlug(ref)
	}
	return t, err
}

// El equipo default recibe lo que manda el token admin y lo completa el
// arranque desde el entorno; por eso no se puede borrar ni renombrar.
const defaultSlug = "default"

const errDefaultProtected = "el equipo default no se puede borrar ni renombrar (recibe lo que envía el token admin); cambia su nombre visible o su chat"

// noContent responde 204 sin cuerpo.
func noContent(w http.ResponseWriter) { w.WriteHeader(http.StatusNoContent) }

// ---------- equipos ----------

func (s *Server) teamsList(w http.ResponseWriter, _ *http.Request) {
	ts, err := s.Store.ListTeams()
	if err != nil {
		adminErr(w, s.Log, err)
		return
	}
	out := make([]teamView, 0, len(ts))
	for _, t := range ts {
		out = append(out, toTeamView(t))
	}
	writeJSON(w, http.StatusOK, map[string]any{"teams": out})
}

func (s *Server) teamCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Slug   string `json:"slug"`
		Name   string `json:"name"`
		ChatID string `json:"chat_id"`
	}
	if !decode(w, r, &req) {
		return
	}
	t := &store.Team{Slug: req.Slug, Name: req.Name, ChatID: req.ChatID}
	if err := s.Store.CreateTeam(t, time.Now()); err != nil {
		adminErr(w, s.Log, err)
		return
	}
	writeJSON(w, http.StatusCreated, toTeamView(t))
}

func (s *Server) teamGet(w http.ResponseWriter, r *http.Request) {
	t, err := s.teamByRef(r.PathValue("team"))
	if err != nil {
		adminErr(w, s.Log, err)
		return
	}
	writeJSON(w, http.StatusOK, toTeamView(t))
}

func (s *Server) teamUpdate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Slug   *string `json:"slug"`
		Name   *string `json:"name"`
		ChatID *string `json:"chat_id"`
	}
	if !decode(w, r, &req) {
		return
	}
	t, err := s.teamByRef(r.PathValue("team"))
	if err != nil {
		adminErr(w, s.Log, err)
		return
	}
	if req.Slug != nil {
		if t.Slug == defaultSlug && *req.Slug != defaultSlug {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": errDefaultProtected})
			return
		}
		t.Slug = *req.Slug
	}
	if req.Name != nil {
		t.Name = *req.Name
	}
	if req.ChatID != nil {
		t.ChatID = *req.ChatID
	}
	if err := s.Store.UpdateTeam(t, time.Now()); err != nil {
		adminErr(w, s.Log, err)
		return
	}
	writeJSON(w, http.StatusOK, toTeamView(t))
}

func (s *Server) teamDelete(w http.ResponseWriter, r *http.Request) {
	t, err := s.teamByRef(r.PathValue("team"))
	if err != nil {
		adminErr(w, s.Log, err)
		return
	}
	if t.Slug == defaultSlug {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": errDefaultProtected})
		return
	}
	if err := s.Store.DeleteTeam(t.ID); err != nil {
		adminErr(w, s.Log, err)
		return
	}
	noContent(w)
}

// ---------- miembros ----------

func (s *Server) membersList(w http.ResponseWriter, r *http.Request) {
	t, err := s.teamByRef(r.PathValue("team"))
	if err != nil {
		adminErr(w, s.Log, err)
		return
	}
	ms, err := s.Store.ListMembers(t.ID)
	if err != nil {
		adminErr(w, s.Log, err)
		return
	}
	out := make([]memberView, 0, len(ms))
	for _, m := range ms {
		out = append(out, toMemberView(m))
	}
	writeJSON(w, http.StatusOK, map[string]any{"members": out})
}

func (s *Server) memberCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name           string `json:"name"`
		TelegramUserID *int64 `json:"telegram_user_id"`
		Role           string `json:"role"`
	}
	if !decode(w, r, &req) {
		return
	}
	t, err := s.teamByRef(r.PathValue("team"))
	if err != nil {
		adminErr(w, s.Log, err)
		return
	}
	m := &store.Member{TeamID: t.ID, Name: req.Name, TelegramUserID: req.TelegramUserID, Role: req.Role}
	if err := s.Store.CreateMember(m, time.Now()); err != nil {
		adminErr(w, s.Log, err)
		return
	}
	writeJSON(w, http.StatusCreated, toMemberView(m))
}

func (s *Server) memberUpdate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name           *string `json:"name"`
		TelegramUserID *int64  `json:"telegram_user_id"`
		Role           *string `json:"role"`
	}
	if !decode(w, r, &req) {
		return
	}
	m, err := s.Store.GetMember(r.PathValue("id"))
	if err != nil {
		adminErr(w, s.Log, err)
		return
	}
	if req.Name != nil {
		m.Name = *req.Name
	}
	if req.TelegramUserID != nil {
		m.TelegramUserID = req.TelegramUserID
	}
	if req.Role != nil {
		m.Role = *req.Role
	}
	if err := s.Store.UpdateMember(m, time.Now()); err != nil {
		adminErr(w, s.Log, err)
		return
	}
	writeJSON(w, http.StatusOK, toMemberView(m))
}

func (s *Server) memberDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.DeleteMember(r.PathValue("id")); err != nil {
		adminErr(w, s.Log, err)
		return
	}
	noContent(w)
}

// ---------- proyectos ----------

func (s *Server) projectsList(w http.ResponseWriter, r *http.Request) {
	t, err := s.teamByRef(r.PathValue("team"))
	if err != nil {
		adminErr(w, s.Log, err)
		return
	}
	ps, err := s.Store.ListProjects(t.ID)
	if err != nil {
		adminErr(w, s.Log, err)
		return
	}
	out := make([]projectView, 0, len(ps))
	for _, p := range ps {
		out = append(out, toProjectView(p))
	}
	writeJSON(w, http.StatusOK, map[string]any{"projects": out})
}

func (s *Server) projectCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name  string `json:"name"`
		Topic string `json:"topic"`
	}
	if !decode(w, r, &req) {
		return
	}
	t, err := s.teamByRef(r.PathValue("team"))
	if err != nil {
		adminErr(w, s.Log, err)
		return
	}
	p := &store.Project{TeamID: t.ID, Name: req.Name, Topic: req.Topic}
	if err := s.Store.CreateProject(p, time.Now()); err != nil {
		adminErr(w, s.Log, err)
		return
	}
	writeJSON(w, http.StatusCreated, toProjectView(p))
}

func (s *Server) projectUpdate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name  *string `json:"name"`
		Topic *string `json:"topic"`
	}
	if !decode(w, r, &req) {
		return
	}
	p, err := s.Store.GetProject(r.PathValue("id"))
	if err != nil {
		adminErr(w, s.Log, err)
		return
	}
	if req.Name != nil {
		p.Name = *req.Name
	}
	if req.Topic != nil {
		p.Topic = *req.Topic
	}
	if err := s.Store.UpdateProject(p, time.Now()); err != nil {
		adminErr(w, s.Log, err)
		return
	}
	writeJSON(w, http.StatusOK, toProjectView(p))
}

func (s *Server) projectDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.DeleteProject(r.PathValue("id")); err != nil {
		adminErr(w, s.Log, err)
		return
	}
	noContent(w)
}

// ---------- llaves de agente ----------

func (s *Server) keysList(w http.ResponseWriter, r *http.Request) {
	t, err := s.teamByRef(r.PathValue("team"))
	if err != nil {
		adminErr(w, s.Log, err)
		return
	}
	ks, err := s.Store.ListAgentKeys(t.ID)
	if err != nil {
		adminErr(w, s.Log, err)
		return
	}
	out := make([]keyView, 0, len(ks))
	for _, k := range ks {
		out = append(out, toKeyView(k))
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": out})
}

func (s *Server) keyCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name   string   `json:"name"`
		Scopes []string `json:"scopes"`
	}
	if !decode(w, r, &req) {
		return
	}
	t, err := s.teamByRef(r.PathValue("team"))
	if err != nil {
		adminErr(w, s.Log, err)
		return
	}
	k, raw, err := s.Store.CreateAgentKey(t.ID, req.Name, req.Scopes, time.Now())
	if err != nil {
		adminErr(w, s.Log, err)
		return
	}
	// La llave en claro solo se regresa aquí: no se vuelve a mostrar.
	writeJSON(w, http.StatusCreated, map[string]any{"key": toKeyView(k), "token": raw})
}

func (s *Server) keyDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.RevokeAgentKey(r.PathValue("id"), time.Now()); err != nil {
		adminErr(w, s.Log, err)
		return
	}
	noContent(w)
}
