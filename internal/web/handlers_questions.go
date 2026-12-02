// Handlers de preguntas del backoffice web (issue #24): el historial
// paginado con filtros, el detalle de una pregunta y responderla desde la
// web. Sin JavaScript: POST + redirect 303 a GET (patrón PRG) con mensajes
// fijos por query param. La autorización de la respuesta vive en
// ask.Service.AnswerWeb (la misma regla canAnswer que Telegram); aquí solo se
// decide qué ve el usuario según su rol y se muestra el formulario.
package web

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"atc/internal/ask"
	"atc/internal/identity"
	"atc/internal/store"
)

const questionsPerPage = 50

// statusLabel: el estado en español para las pantallas.
func statusLabel(st string) string {
	switch st {
	case store.StatusPending:
		return "pendiente"
	case store.StatusAnswered:
		return "respondida"
	case store.StatusExpired:
		return "expirada"
	case store.StatusCancelled:
		return "cancelada"
	}
	return st
}

// viaLabel: el origen de la respuesta para las pantallas. "" = versiones
// anteriores (no se sabe).
func viaLabel(via string) string {
	switch via {
	case ask.ViaTelegram:
		return "Telegram"
	case ask.ViaWeb:
		return "web"
	}
	return ""
}

// statusParam valida el filtro de estado del query; algo desconocido = "".
func statusParam(v string) string {
	switch v {
	case store.StatusPending, store.StatusAnswered, store.StatusExpired, store.StatusCancelled:
		return v
	}
	return ""
}

func trimTo(v string, n int) string {
	v = strings.TrimSpace(v)
	if len(v) > n {
		v = v[:n]
	}
	return v
}

type questionRow struct {
	ID, Question, Options, Team, Project, Agent string
	Status, StatusLabel                         string
	Answer, AnswerBy, AnsweredTxt, AnsweredVia  string
}

type selectOpt struct {
	Value, Label string
	Selected     bool
}

type questionsPage struct {
	TeamOpts         []selectOpt
	Team, Status     string
	Agent, Project   string
	Questions        []questionRow
	PrevURL, NextURL string
}

// questionsScreen (GET /ui/questions): el historial de preguntas de los
// equipos visibles, con filtros por equipo, estado, proyecto y agente y
// paginación por offset. Los filtros son GET params validados; un equipo
// ajeno da 404 (igual que en la pantalla del equipo).
func (s *Service) questionsScreen(w http.ResponseWriter, r *http.Request) {
	id, ok := identity.From(r.Context())
	if !ok || !id.IsWeb() {
		http.Redirect(w, r, "/ui/login", http.StatusSeeOther)
		return
	}
	teams, err := s.admin.ListTeams(id)
	if err != nil {
		s.Log.Error("web: no se pudo listar los equipos", "err", err)
		s.renderError(w, http.StatusInternalServerError, "Error interno.")
		return
	}
	q := r.URL.Query()
	page := &questionsPage{Status: statusParam(q.Get("status")),
		Agent: trimTo(q.Get("agent"), 100), Project: trimTo(q.Get("project"), 100)}

	f := store.Filter{Status: page.Status, Agent: page.Agent, Project: page.Project,
		Limit: questionsPerPage + 1}
	teamRef := trimTo(q.Get("team"), 100)
	if teamRef != "" {
		t, err := s.admin.Team(id, teamRef)
		if err != nil {
			s.renderError(w, http.StatusNotFound, "No tienes acceso a ese equipo o no existe.")
			return
		}
		f.TeamID = t.ID
		page.Team = t.Slug
	} else if !id.Admin {
		// Un usuario web solo ve las preguntas de sus equipos (cualquier rol).
		for _, t := range teams {
			f.Teams = append(f.Teams, t.ID)
		}
	}
	pn, _ := strconv.Atoi(q.Get("page"))
	if pn < 0 {
		pn = 0
	}
	f.Offset = pn * questionsPerPage

	if !id.Admin && len(f.Teams) == 0 && f.TeamID == "" {
		// Sin equipos: nada que listar (el filtro vacío del store vería todo).
		page.Questions = []questionRow{}
	} else {
		qs, err := s.Store.ListQuestions(f)
		if err != nil {
			s.renderError(w, http.StatusInternalServerError, "Error interno.")
			return
		}
		hasMore := len(qs) > questionsPerPage
		if hasMore {
			qs = qs[:questionsPerPage]
		}
		names := map[string]string{}
		for _, t := range teams {
			names[t.ID] = t.Name
		}
		for _, t := range teams {
			page.TeamOpts = append(page.TeamOpts, selectOpt{Value: t.Slug, Label: t.Name, Selected: t.Slug == page.Team})
		}
		for _, x := range qs {
			page.Questions = append(page.Questions, s.questionRow(x, names))
		}
		if pn > 0 {
			page.PrevURL = questionsURL(page, pn-1)
		}
		if hasMore {
			page.NextURL = questionsURL(page, pn+1)
		}
	}
	okMsg, flash := flashOf(r)
	s.renderPage(w, http.StatusOK, "questions", pageData{
		Title: "Preguntas", Ok: okMsg, Flash: flash, Questions: page,
	})
}

// questionRow arma la fila de la lista. El nombre del equipo sale del mapa de
// equipos visibles; si no está (equipo ajeno borrado…), el id.
func (s *Service) questionRow(x *store.Question, teamNames map[string]string) questionRow {
	row := questionRow{
		ID: x.ID, Question: x.Question, Options: strings.Join(x.Options, " · "),
		Team: teamNames[x.TeamID], Project: x.Project, Agent: x.Agent,
		Status: x.Status, StatusLabel: statusLabel(x.Status),
	}
	if row.Team == "" {
		row.Team = x.TeamID
	}
	if x.Status == store.StatusAnswered {
		row.Answer = shortAns(x)
		row.AnswerBy = x.AnsweredByN
		row.AnsweredTxt = fmtTime(&x.AnsweredAt)
		row.AnsweredVia = viaLabel(x.AnswerVia)
	}
	return row
}

// shortAns: el texto de la respuesta para las pantallas (la opción si la hubo,
// el texto libre si no; recortado).
func shortAns(x *store.Question) string {
	if x.AnswerIndex != nil && *x.AnswerIndex < len(x.Options) {
		return x.Options[*x.AnswerIndex]
	}
	return trimTo(x.AnswerText, 300)
}

// questionsURL arma el enlace de paginación conservando los filtros.
func questionsURL(p *questionsPage, n int) string {
	v := url.Values{}
	v.Set("page", strconv.Itoa(n))
	if p.Team != "" {
		v.Set("team", p.Team)
	}
	if p.Status != "" {
		v.Set("status", p.Status)
	}
	if p.Agent != "" {
		v.Set("agent", p.Agent)
	}
	if p.Project != "" {
		v.Set("project", p.Project)
	}
	return "/ui/questions?" + v.Encode()
}

type optionRow struct {
	Idx  int
	Text string
}

type questionPage struct {
	Row       questionRow
	Options   []optionRow
	AllowText bool
	Pending   bool
	CanAnswer bool
	// Del propio questionRow no salen las horas de creación y expiración.
	CreatedTxt, ExpiresTxt string
}

// questionScreen (GET /ui/questions/{id}): el detalle. Un usuario web ve solo
// las preguntas de sus equipos (cualquier rol); otro equipo → 404. El
// formulario de respuesta solo se muestra a quien canAnswer permite
// (aprobador o admin del equipo, o el respaldo para preguntas sin equipo).
func (s *Service) questionScreen(w http.ResponseWriter, r *http.Request) {
	id, ok := identity.From(r.Context())
	if !ok || !id.IsWeb() {
		http.Redirect(w, r, "/ui/login", http.StatusSeeOther)
		return
	}
	x, err := s.Store.GetQuestion(r.PathValue("id"))
	if err != nil {
		s.renderError(w, http.StatusNotFound, "No se encontró la pregunta.")
		return
	}
	if !canSeeQuestion(id, x) {
		s.renderError(w, http.StatusNotFound, "No tienes acceso a esa pregunta o no existe.")
		return
	}
	teamNames := map[string]string{}
	if teams, err := s.admin.ListTeams(id); err == nil {
		for _, t := range teams {
			teamNames[t.ID] = t.Name
		}
	}
	page := &questionPage{Row: s.questionRow(x, teamNames),
		AllowText: x.AllowText, Pending: x.Status == store.StatusPending,
		CreatedTxt: fmtTime(&x.CreatedAt), ExpiresTxt: fmtTime(&x.ExpiresAt)}
	for i, o := range x.Options {
		page.Options = append(page.Options, optionRow{Idx: i, Text: o})
	}
	page.CanAnswer = page.Pending && s.Ask != nil && s.Ask.CanAnswer(x.TeamID, id.WebUserID)
	okMsg, flash := flashOf(r)
	s.renderPage(w, http.StatusOK, "question", pageData{
		Title: "Pregunta " + x.ID, Ok: okMsg, Flash: flash, Question: page,
	})
}

// canSeeQuestion: la visibilidad del detalle. El admin de instancia ve todo;
// un usuario web, solo las preguntas de sus equipos (las preguntas sin equipo
// de versiones anteriores quedan para el admin).
func canSeeQuestion(id identity.Identity, x *store.Question) bool {
	if id.Admin {
		return true
	}
	return x.TeamID != "" && id.Role(x.TeamID) != ""
}

// questionAnswerUI (POST /ui/questions/{id}/answer): responde desde la web.
// La autorización y las reglas (opción válida, texto libre, carreras) viven
// en ask.Service.AnswerWeb; aquí solo se mapean sus errores a 4xx y flashes.
func (s *Service) questionAnswerUI(w http.ResponseWriter, r *http.Request) {
	id, ok := identity.From(r.Context())
	if !ok || !id.IsWeb() {
		http.Redirect(w, r, "/ui/login", http.StatusSeeOther)
		return
	}
	qid := r.PathValue("id")
	if s.Ask == nil {
		s.Log.Error("web: respuesta sin servicio de preguntas")
		s.renderError(w, http.StatusInternalServerError, "Error interno.")
		return
	}
	x, err := s.Store.GetQuestion(qid)
	if err != nil {
		s.renderError(w, http.StatusNotFound, "No se encontró la pregunta.")
		return
	}
	if !canSeeQuestion(id, x) {
		s.renderError(w, http.StatusNotFound, "No tienes acceso a esa pregunta o no existe.")
		return
	}
	var idx *int
	if v := strings.TrimSpace(r.FormValue("option")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			prg(w, r, "/ui/questions/"+qid, "err", "invalid")
			return
		}
		idx = &n
	}
	text := strings.TrimSpace(r.FormValue("text"))
	_, err = s.Ask.AnswerWeb(r.Context(), x.TeamID, qid, id.WebUserID, s.webUserName(id.WebUserID), idx, text)
	switch {
	case err == nil:
		prg(w, r, "/ui/questions/"+qid, "ok", "answer_sent")
	case errors.Is(err, identity.ErrForbidden):
		s.Log.Warn("web: respuesta sin permiso", "id", qid, "user", id.WebUserID, "err", err.Error())
		s.renderError(w, http.StatusForbidden, flashErr["forbidden"])
	case errors.Is(err, store.ErrNotFound):
		s.renderError(w, http.StatusNotFound, "No tienes acceso a esa pregunta o no existe.")
	case errors.Is(err, store.ErrConflict):
		// Perdió la carrera: la pregunta ya tiene otra respuesta.
		prg(w, r, "/ui/questions/"+qid, "err", "not_pending")
	case errors.Is(err, ask.ErrInvalid):
		prg(w, r, "/ui/questions/"+qid, "err", "invalid")
	default:
		s.Log.Error("web: respuesta rechazada", "id", qid, "err", err.Error())
		prg(w, r, "/ui/questions/"+qid, "err", "internal")
	}
}

// webUserName: el nombre visible del usuario web (el que el bot vio; si no,
// "usuario <id>", igual que en el inicio).
func (s *Service) webUserName(tgID int64) string {
	if n, err := s.Store.SeenUserName(tgID); err == nil && strings.TrimSpace(n) != "" {
		return n
	}
	return "usuario " + strconv.FormatInt(tgID, 10)
}
