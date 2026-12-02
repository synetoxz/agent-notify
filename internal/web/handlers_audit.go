// Pantalla de la bitácora de auditoría (GET /ui/audit): el admin de instancia
// ve todo (incluidos los eventos sin equipo, como los logins); un admin de
// equipo ve solo los eventos de los equipos donde tiene ese rol; los demás
// roles reciben 403. Filtros GET validados, sin JavaScript: el detalle se
// muestra como texto (html/template lo escapa).
package web

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"atc/internal/identity"
	"atc/internal/store"
)

// auditLimitDefault y auditLimitMax de la pantalla web.
const (
	auditPageLimitDefault = 100
	auditPageLimitMax     = 100
)

type auditRow struct {
	AtTxt, Actor, Action, Target, Team, Detail string
}

type auditPage struct {
	TeamOpts  []selectOpt
	Team      string // slug elegido (o "")
	Actor     string
	Action    string
	Since     string // YYYY-MM-DD tal cual lo escribió el usuario
	Limit     string // límite elegido (o "100")
	Audits    []auditRow
	IsInst    bool
	NoTeamMsg bool // admin de equipo sin eventos de sus equipos
}

// parseSinceDate acepta YYYY-MM-DD y regresa la medianoche UTC de ese día.
// "" regresa zero; algo inválido también (el filtro no aplica).
func parseSinceDate(v string) (time.Time, string) {
	v = strings.TrimSpace(v)
	if v == "" {
		return time.Time{}, ""
	}
	if t, err := time.Parse("2006-01-02", v); err == nil {
		return t.UTC(), v
	}
	return time.Time{}, ""
}

// adminTeamIDs regresa los ids de los equipos donde la identidad tiene rol
// admin. Para el admin de instancia regresa nil (ve todo).
func adminTeamIDs(id identity.Identity) []string {
	if id.Admin {
		return nil
	}
	out := []string{}
	for teamID, role := range id.Teams {
		if role == store.RoleAdmin {
			out = append(out, teamID)
		}
	}
	return out
}

// auditScreen (GET /ui/audit): la bitácora filtrada según el rol.
func (s *Service) auditScreen(w http.ResponseWriter, r *http.Request) {
	id, ok := identity.From(r.Context())
	if !ok || !id.IsWeb() {
		http.Redirect(w, r, "/ui/login", http.StatusSeeOther)
		return
	}
	page := &auditPage{IsInst: id.Admin}
	teams, err := s.admin.ListTeams(id)
	if err != nil {
		s.Log.Error("web: no se pudo listar los equipos", "err", err)
		s.renderError(w, http.StatusInternalServerError, "Error interno.")
		return
	}
	names := map[string]string{}
	for _, t := range teams {
		names[t.ID] = t.Name
	}

	f := store.AuditFilter{}
	teamIDs := adminTeamIDs(id)
	if !id.Admin && len(teamIDs) == 0 {
		// Ni admin de instancia ni admin de algún equipo: no ve la bitácora.
		s.renderError(w, http.StatusForbidden, flashErr["forbidden"])
		return
	}

	q := r.URL.Query()
	page.Actor = trimTo(q.Get("actor"), 100)
	page.Action = trimTo(q.Get("action"), 100)
	f.Actor, f.Action = page.Actor, page.Action
	if since, shown := parseSinceDate(q.Get("since")); !since.IsZero() {
		f.Since = since
		page.Since = shown
	}
	// Límite: default 100, techo 100.
	page.Limit = "100"
	if n, err := strconv.Atoi(q.Get("limit")); err == nil && n > 0 {
		f.Limit = min(n, auditPageLimitMax)
		page.Limit = strconv.Itoa(f.Limit)
	}

	// Filtro por equipo: un admin de instancia puede pedir cualquiera; un
	// admin de equipo, solo uno de los suyos (otro → 404, igual que el resto).
	teamRef := trimTo(q.Get("team"), 100)
	if teamRef != "" {
		t, err := s.admin.Team(id, teamRef)
		if err != nil {
			s.renderError(w, http.StatusNotFound, "No tienes acceso a ese equipo o no existe.")
			return
		}
		if !id.Admin && id.Role(t.ID) != store.RoleAdmin {
			s.renderError(w, http.StatusForbidden, flashErr["forbidden"])
			return
		}
		f.TeamID = t.ID
		page.Team = t.Slug
	} else if !id.Admin {
		// Sin filtro: solo los equipos donde es admin (los logins quedan fuera
		// porque su team_id es vacío).
		f.Teams = teamIDs
	}

	entries, err := s.Store.ListAudit(f)
	if err != nil {
		s.Log.Error("web: no se pudo listar la auditoría", "err", err)
		s.renderError(w, http.StatusInternalServerError, "Error interno.")
		return
	}
	for _, t := range teams {
		if id.Admin || id.Role(t.ID) == store.RoleAdmin {
			page.TeamOpts = append(page.TeamOpts, selectOpt{Value: t.Slug, Label: t.Name, Selected: t.Slug == page.Team})
		}
	}
	for _, e := range entries {
		team := names[e.TeamID]
		if team == "" {
			team = e.TeamID
		}
		if team == "" {
			team = "—" // logins y logouts no tienen equipo
		}
		page.Audits = append(page.Audits, auditRow{
			AtTxt: fmtTime(&e.At), Actor: e.Actor, Action: e.Action,
			Target: e.Target, Team: team, Detail: e.Detail,
		})
	}
	if !id.Admin && len(page.Audits) == 0 {
		page.NoTeamMsg = true
	}
	s.renderPage(w, http.StatusOK, "audit", pageData{Title: "Bitácora", Audit: page})
}
