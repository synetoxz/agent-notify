// Rutas de administración (/v1/admin): CRUD de equipos, miembros, proyectos y
// llaves de agente. Todas exigen el token admin (ATC_API_TOKEN); una llave
// de agente recibe 403. Los {team} de la ruta aceptan id o slug.
//
// Es una capa delgada JSON sobre internal/admin, donde vive la lógica y la
// autorización (el token admin es identity.Identity{Admin: true}, así que el
// admin.Service lo autoriza para todo).
package httpapi

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"atc/internal/admin"
	"atc/internal/identity"
	"atc/internal/store"
)

// adminRoutes registra las rutas /v1/admin. Solo se llama si hay Store.
func (s *Server) adminRoutes(mux *http.ServeMux) {
	s.Admin = admin.New(s.Store)
	s.Admin.Log = s.Log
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
	mux.Handle("GET /v1/admin/audit", admin(s.auditList))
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

// adminErr mapea los errores del servicio admin a la respuesta HTTP.
func adminErr(w http.ResponseWriter, log *slog.Logger, err error) {
	switch {
	case errors.Is(err, admin.ErrDefaultProtected):
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
	case errors.Is(err, store.ErrInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
	case errors.Is(err, admin.ErrChatInUse):
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": err.Error()})
	case errors.Is(err, store.ErrConflict):
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": err.Error()})
	case errors.Is(err, store.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": err.Error()})
	case errors.Is(err, identity.ErrForbidden):
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": err.Error()})
	default:
		log.Error("admin: error interno", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "error interno"})
	}
}

// noContent responde 204 sin cuerpo.
func noContent(w http.ResponseWriter) { w.WriteHeader(http.StatusNoContent) }

// adminID es la identidad del token admin (el middleware adminOnly ya la
// revisó; el servicio admin la vuelve a revisar).
func adminID(r *http.Request) identity.Identity {
	id, _ := identity.From(r.Context())
	return id
}

// ---------- equipos ----------

func (s *Server) teamsList(w http.ResponseWriter, r *http.Request) {
	ts, err := s.Admin.ListTeams(adminID(r))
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
	t, err := s.Admin.CreateTeam(adminID(r), req.Slug, req.Name, req.ChatID)
	if err != nil {
		adminErr(w, s.Log, err)
		return
	}
	writeJSON(w, http.StatusCreated, toTeamView(t))
}

func (s *Server) teamGet(w http.ResponseWriter, r *http.Request) {
	t, err := s.Admin.Team(adminID(r), r.PathValue("team"))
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
	t, err := s.Admin.UpdateTeam(adminID(r), r.PathValue("team"), admin.TeamChanges{
		Slug: req.Slug, Name: req.Name, ChatID: req.ChatID,
	})
	if err != nil {
		adminErr(w, s.Log, err)
		return
	}
	writeJSON(w, http.StatusOK, toTeamView(t))
}

func (s *Server) teamDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.Admin.DeleteTeam(adminID(r), r.PathValue("team")); err != nil {
		adminErr(w, s.Log, err)
		return
	}
	noContent(w)
}

// ---------- miembros ----------

func (s *Server) membersList(w http.ResponseWriter, r *http.Request) {
	_, ms, err := s.Admin.ListMembers(adminID(r), r.PathValue("team"))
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
	m, err := s.Admin.AddMember(adminID(r), r.PathValue("team"), req.Name, req.TelegramUserID, req.Role)
	if err != nil {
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
	// En /v1/admin, telegram_user_id null o ausente = no cambia.
	ch := admin.MemberChanges{Name: req.Name}
	if req.TelegramUserID != nil {
		ch.TelegramUserID = &req.TelegramUserID
	}
	ch.Role = req.Role
	m, err := s.Admin.UpdateMember(adminID(r), r.PathValue("id"), ch)
	if err != nil {
		adminErr(w, s.Log, err)
		return
	}
	writeJSON(w, http.StatusOK, toMemberView(m))
}

func (s *Server) memberDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.Admin.RemoveMember(adminID(r), r.PathValue("id")); err != nil {
		adminErr(w, s.Log, err)
		return
	}
	noContent(w)
}

// ---------- proyectos ----------

func (s *Server) projectsList(w http.ResponseWriter, r *http.Request) {
	_, ps, err := s.Admin.ListProjects(adminID(r), r.PathValue("team"))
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
	p, err := s.Admin.AddProject(adminID(r), r.PathValue("team"), req.Name, req.Topic)
	if err != nil {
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
	p, err := s.Admin.UpdateProject(adminID(r), r.PathValue("id"), admin.ProjectChanges{Name: req.Name, Topic: req.Topic})
	if err != nil {
		adminErr(w, s.Log, err)
		return
	}
	writeJSON(w, http.StatusOK, toProjectView(p))
}

func (s *Server) projectDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.Admin.RemoveProject(adminID(r), r.PathValue("id")); err != nil {
		adminErr(w, s.Log, err)
		return
	}
	noContent(w)
}

// ---------- llaves de agente ----------

func (s *Server) keysList(w http.ResponseWriter, r *http.Request) {
	_, ks, err := s.Admin.ListKeys(adminID(r), r.PathValue("team"))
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
	k, raw, err := s.Admin.CreateKey(adminID(r), r.PathValue("team"), req.Name, req.Scopes)
	if err != nil {
		adminErr(w, s.Log, err)
		return
	}
	// La llave en claro solo se regresa aquí: no se vuelve a mostrar.
	writeJSON(w, http.StatusCreated, map[string]any{"key": toKeyView(k), "token": raw})
}

func (s *Server) keyDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.Admin.RevokeKey(adminID(r), r.PathValue("id")); err != nil {
		adminErr(w, s.Log, err)
		return
	}
	noContent(w)
}

// ---------- bitácora de auditoría ----------

// parseSince acepta RFC3339 o la fecha YYYY-MM-DD (medianoche UTC).
func parseSince(v string) (time.Time, error) {
	if v == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t, nil
	}
	if t, err := time.Parse("2006-01-02", v); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, fmt.Errorf("since debe ser RFC3339 o YYYY-MM-DD (es %q)", v)
}

// auditList (GET /v1/admin/audit): la bitácora con filtros por equipo (id o
// slug), actor, acción, fecha desde y límite. Solo el token admin.
func (s *Server) auditList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := store.AuditFilter{
		Actor:  strings.TrimSpace(q.Get("actor")),
		Action: strings.TrimSpace(q.Get("action")),
	}
	if ref := strings.TrimSpace(q.Get("team")); ref != "" {
		t, err := s.Admin.Team(adminID(r), ref)
		if err != nil {
			adminErr(w, s.Log, err)
			return
		}
		f.TeamID = t.ID
	}
	since, err := parseSince(q.Get("since"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	f.Since = since
	if n, err := strconv.Atoi(q.Get("limit")); err == nil && n > 0 {
		f.Limit = n
	}
	entries, err := s.Store.ListAudit(f)
	if err != nil {
		adminErr(w, s.Log, err)
		return
	}
	type entryView struct {
		ID     int64     `json:"id"`
		At     time.Time `json:"at"`
		Actor  string    `json:"actor"`
		TeamID string    `json:"team_id"`
		Action string    `json:"action"`
		Target string    `json:"target"`
		Detail string    `json:"detail"`
	}
	out := make([]entryView, 0, len(entries))
	for _, e := range entries {
		out = append(out, entryView{e.ID, e.At, e.Actor, e.TeamID, e.Action, e.Target, e.Detail})
	}
	writeJSON(w, http.StatusOK, map[string]any{"audit": out})
}
