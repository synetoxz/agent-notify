// Handlers de administración del backoffice web (issue #23): la lista de
// equipos, la pantalla de un equipo con sus miembros, proyectos y llaves, y
// las mutaciones. Formularios HTML normales, sin JavaScript: POST + redirect
// 303 a GET (patrón PRG). Los mensajes de éxito y error van por query param
// corto (?ok=código / ?err=código) que se mapea a textos fijos; nunca se
// refleja texto arbitrario del query. La lógica y la autorización viven en
// internal/admin; aquí solo está la capa HTTP.
package web

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"atc/internal/admin"
	"atc/internal/identity"
	"atc/internal/store"
)

// Textos fijos de los mensajes PRG. El query solo trae el código; el texto
// vive aquí, así que nada del query llega a la página sin revisar.
var flashOK = map[string]string{
	"team_created":    "Equipo creado.",
	"team_updated":    "Equipo actualizado.",
	"team_deleted":    "Equipo eliminado.",
	"member_added":    "Miembro agregado.",
	"member_updated":  "Miembro actualizado.",
	"member_removed":  "Miembro eliminado.",
	"project_added":   "Proyecto agregado.",
	"project_updated": "Proyecto actualizado.",
	"project_removed": "Proyecto eliminado.",
	"key_revoked":     "Llave revocada.",
	"answer_sent":     "Respuesta registrada.",
	"listening":       "Escuchando 30 s: manda /start@<usuario de tu bot> en el grupo y recarga la página.",
}

var flashErr = map[string]string{
	"invalid":     "Datos inválidos. Revisa los campos.",
	"conflict":    "Ya existe un registro con ese valor.",
	"chatinuse":   "Ese chat de Telegram ya lo usa otro equipo. Elige otro grupo u otro chat_id.",
	"notfound":    "No se encontró el registro (quizá ya no existe).",
	"forbidden":   "No tienes permiso para hacerlo.",
	"default":     "El equipo default no se puede borrar ni renombrar (recibe lo que envía el token admin); cambia su nombre visible o su chat.",
	"lastadmin":   "El equipo necesita al menos un miembro con rol admin; agrega otro admin antes de quitar o degradar a este.",
	"telegram":    "No se reconoció la cuenta de Telegram: escribe un @usuario que el bot haya visto o un id numérico.",
	"scopes":      "La llave necesita al menos un permiso (notify o ask).",
	"not_pending": "La pregunta ya no está pendiente: gana la primera respuesta. Abre la pregunta para ver quién ganó.",
	"internal":    "Ocurrió un error interno. Inténtalo de nuevo.",
}

// flashOf traduce los query params ok/err a textos fijos.
func flashOf(r *http.Request) (ok, flash string) {
	if c := r.URL.Query().Get("ok"); c != "" {
		ok = flashOK[c]
	}
	if c := r.URL.Query().Get("err"); c != "" {
		flash = flashErr[c]
	}
	return ok, flash
}

// errCode mapea un error del servicio admin a un código de flash.
func errCode(err error) string {
	switch {
	case errors.Is(err, admin.ErrDefaultProtected):
		return "default"
	case errors.Is(err, admin.ErrChatInUse):
		return "chatinuse"
	case errors.Is(err, admin.ErrLastAdmin):
		return "lastadmin"
	case errors.Is(err, identity.ErrForbidden):
		return "forbidden"
	case errors.Is(err, store.ErrNotFound):
		return "notfound"
	case errors.Is(err, store.ErrConflict):
		return "conflict"
	case errors.Is(err, store.ErrInvalid):
		return "invalid"
	default:
		return "internal"
	}
}

// prg responde con un redirect 303 a path, con el mensaje fijo en el query.
func prg(w http.ResponseWriter, r *http.Request, path, kind, code string) {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	http.Redirect(w, r, path+sep+kind+"="+code, http.StatusSeeOther)
}

// prgErr decide qué hacer con un error de una mutación: los de permiso y
// existencia se re-renderizan con su status 4xx (403 / 404 / 400), el resto
// redirige con un código de mensaje fijo (?err=…); el detalle va al log y la
// página solo muestra el texto fijo, nunca el error crudo.
func (s *Service) prgErr(w http.ResponseWriter, r *http.Request, path string, err error) {
	code := errCode(err)
	switch code {
	case "forbidden":
		s.Log.Warn("web: mutación sin permiso", "path", r.URL.Path, "err", err.Error())
		s.renderError(w, http.StatusForbidden, flashErr[code])
		return
	case "notfound":
		s.Log.Warn("web: mutación sobre algo inexistente", "path", r.URL.Path, "err", err.Error())
		s.renderError(w, http.StatusNotFound, flashErr[code])
		return
	case "default":
		s.Log.Warn("web: equipo default protegido", "path", r.URL.Path)
		s.renderError(w, http.StatusBadRequest, flashErr[code])
		return
	}
	s.Log.Warn("web: mutación rechazada", "path", r.URL.Path, "err", err.Error())
	prg(w, r, path, "err", code)
}

// fmtTime formatea una hora para las pantallas (UTC); "—" si es nil.
func fmtTime(t *time.Time) string {
	if t == nil {
		return "—"
	}
	return t.Format("2006-01-02 15:04")
}

// ---------- pantallas ----------

// listenSecs: cuánto escucha el botón "Buscar grupos" (issue #31), mismo
// espíritu que atc whoami. La respuesta no espera esos 30 s.
const listenSecs = 30 * time.Second

// chatOpt es un grupo conocido (seen_chats de tipo group/supergroup) para el
// select de chats de los formularios de equipo.
type chatOpt struct {
	ID          string
	Title, Type string
	SeenTxt     string
	Used        bool
	UsedBy      string // nombre del equipo que ya usa ese chat
	Current     bool   // es el chat actual del equipo (pantalla de equipo)
}

// loadChats arma las opciones del select de grupos conocidos. Solo el admin
// de instancia las ve (KnownChats lo exige); si el listado falla, la pantalla
// sigue mostrándose con el campo manual del chat_id.
func (s *Service) loadChats(id identity.Identity, current string) []chatOpt {
	chats, used, err := s.admin.KnownChats(id)
	if err != nil {
		s.Log.Warn("web: no se pudo listar los grupos conocidos", "err", err.Error())
		return nil
	}
	opts := make([]chatOpt, 0, len(chats))
	for _, c := range chats {
		opt := chatOpt{ID: strconv.FormatInt(c.ID, 10), Title: c.Title, Type: c.Type,
			SeenTxt: fmtTime(&c.LastSeen)}
		if name := used[opt.ID]; name != "" {
			opt.Used, opt.UsedBy = true, name
		}
		opt.Current = opt.ID == current
		opts = append(opts, opt)
	}
	return opts
}

// uiBack regresa la ruta interna desde la que se mandó el formulario (el
// Referer del mismo host que el CSRF ya verificó) o /ui/ si no se puede
// fiar. Solo se aceptan rutas /ui/…: nunca un destino arbitrario.
func uiBack(r *http.Request) string {
	if u, err := url.Parse(r.Header.Get("Referer")); err == nil &&
		strings.HasPrefix(u.Path, "/ui/") {
		return u.Path
	}
	return "/ui/"
}

// chatsListenUI (POST /ui/chats/listen): pone al poller a escuchar listenSecs
// para detectar un grupo recién creado (manda /start@<bot> en él) y regresa
// enseguida: la respuesta no espera. Solo el admin de instancia.
func (s *Service) chatsListenUI(w http.ResponseWriter, r *http.Request) {
	id, ok := identity.From(r.Context())
	if !ok || !id.IsWeb() {
		http.Redirect(w, r, "/ui/login", http.StatusSeeOther)
		return
	}
	if !id.Admin {
		s.prgErr(w, r, uiBack(r), identity.ErrForbidden)
		return
	}
	if s.Listener != nil {
		s.Listener.Listen(listenSecs)
	}
	prg(w, r, uiBack(r), "ok", "listening")
}

type teamCard struct {
	Slug, Name, Role string
	Pending          int
	ActiveKeys       int
	LastUsed         *time.Time
	LastUsedTxt      string
}

type memberRow struct {
	ID    string
	Name  string
	Role  string
	TG    string // id de Telegram o "—"
	HasTG bool
}

type projectRow struct {
	ID    string
	Name  string
	Topic string
}

type keyRow struct {
	ID         string
	Name       string
	Prefix     string
	Scopes     string
	CreatedTxt string
	UsedTxt    string
	Revoked    bool
	RevokedTxt string
}

type teamPage struct {
	ID, Slug, Name string
	Role           string
	CanEdit        bool // administra miembros, proyectos y llaves
	IsInstance     bool // admin de instancia (además ve el chat y puede borrar)
	IsDefault      bool
	ChatID         string
	Chats          []chatOpt // grupos conocidos para el select (solo instancia)
	Members        []memberRow
	Projects       []projectRow
	Keys           []keyRow
}

// teamScreen (GET /ui/teams/{team}): miembros, proyectos y llaves del equipo,
// con formularios según el rol. Un no miembro recibe 404 (no 403).
func (s *Service) teamScreen(w http.ResponseWriter, r *http.Request) {
	id, ok := identity.From(r.Context())
	if !ok || !id.IsWeb() {
		http.Redirect(w, r, "/ui/login", http.StatusSeeOther)
		return
	}
	t, err := s.admin.Team(id, r.PathValue("team"))
	if err != nil {
		s.renderError(w, http.StatusNotFound, "No tienes acceso a ese equipo o no existe.")
		return
	}
	page := teamPage{
		ID: t.ID, Slug: t.Slug, Name: t.Name, ChatID: t.ChatID,
		IsDefault: t.Slug == admin.DefaultSlug,
	}
	page.Role = id.Role(t.ID)
	if id.Admin {
		page.Role = "admin de instancia"
		page.IsInstance = true
	}
	page.CanEdit = id.Admin || page.Role == store.RoleAdmin
	if page.IsInstance {
		page.Chats = s.loadChats(id, t.ChatID)
	}

	ms, err := s.Store.ListMembers(t.ID)
	if err != nil {
		s.renderError(w, http.StatusInternalServerError, "Error interno.")
		return
	}
	for _, m := range ms {
		row := memberRow{ID: m.ID, Name: m.Name, Role: m.Role}
		if m.TelegramUserID != nil {
			row.TG = strconv.FormatInt(*m.TelegramUserID, 10)
			row.HasTG = true
		}
		page.Members = append(page.Members, row)
	}
	slices.SortFunc(page.Members, func(a, b memberRow) int { return strings.Compare(a.Name, b.Name) })

	ps, err := s.Store.ListProjects(t.ID)
	if err != nil {
		s.renderError(w, http.StatusInternalServerError, "Error interno.")
		return
	}
	for _, p := range ps {
		page.Projects = append(page.Projects, projectRow{ID: p.ID, Name: p.Name, Topic: p.Topic})
	}

	ks, err := s.Store.ListAgentKeys(t.ID)
	if err != nil {
		s.renderError(w, http.StatusInternalServerError, "Error interno.")
		return
	}
	for _, k := range ks {
		page.Keys = append(page.Keys, keyRow{
			ID: k.ID, Name: k.Name, Prefix: k.Prefix,
			Scopes:     strings.Join(k.Scopes, ", "),
			CreatedTxt: fmtTime(&k.CreatedAt),
			UsedTxt:    fmtTime(k.LastUsedAt),
			Revoked:    k.RevokedAt != nil,
			RevokedTxt: fmtTime(k.RevokedAt),
		})
	}

	okMsg, flash := flashOf(r)
	s.renderPage(w, http.StatusOK, "team", pageData{
		Title: t.Name, BotUser: s.botUsername(r.Context()),
		Ok: okMsg, Flash: flash, Team: &page,
	})
}

// keyScreen (respuesta directa del POST que crea una llave): muestra el token
// una única vez, con Cache-Control no-store ya puesto por secure().
type newKeyPage struct {
	TeamSlug, TeamName string
	Name, Token        string
	Scopes             string
}

// ---------- mutaciones ----------

// chatOf resuelve el chat de un formulario de equipo (issue #31): gana el
// chat_id escrito a mano y, si viene vacío, el grupo elegido en el select.
func chatOf(r *http.Request) string {
	if v := strings.TrimSpace(r.FormValue("chat_id")); v != "" {
		return v
	}
	return strings.TrimSpace(r.FormValue("chat_select"))
}

// teamCreateUI (POST /ui/teams): crear equipo; solo el admin de instancia.
func (s *Service) teamCreateUI(w http.ResponseWriter, r *http.Request) {
	id, ok := identity.From(r.Context())
	if !ok || !id.IsWeb() {
		http.Redirect(w, r, "/ui/login", http.StatusSeeOther)
		return
	}
	t, err := s.admin.CreateTeam(id, r.FormValue("slug"), r.FormValue("name"), chatOf(r))
	if err != nil {
		s.prgErr(w, r, "/ui/", err)
		return
	}
	prg(w, r, "/ui/teams/"+t.Slug, "ok", "team_created")
}

// teamSettingsUI (POST /ui/teams/{team}/settings): nombre y chat del equipo;
// solo el admin de instancia.
func (s *Service) teamSettingsUI(w http.ResponseWriter, r *http.Request) {
	id, _ := identity.From(r.Context())
	t, err := s.admin.Team(id, r.PathValue("team"))
	if err != nil {
		s.renderError(w, http.StatusNotFound, "No tienes acceso a ese equipo o no existe.")
		return
	}
	_, err = s.admin.UpdateTeam(id, t.ID, admin.TeamChanges{
		Name:   strPtr(r.FormValue("name")),
		ChatID: strPtr(chatOf(r)),
	})
	if err != nil {
		s.prgErr(w, r, "/ui/teams/"+t.Slug, err)
		return
	}
	prg(w, r, "/ui/teams/"+t.Slug, "ok", "team_updated")
}

// teamDeleteUI (POST /ui/teams/{team}/delete): borrar equipo; solo el admin
// de instancia. El default está protegido.
func (s *Service) teamDeleteUI(w http.ResponseWriter, r *http.Request) {
	id, _ := identity.From(r.Context())
	ref := r.PathValue("team")
	t, err := s.admin.Team(id, ref)
	if err != nil {
		s.renderError(w, http.StatusNotFound, "No tienes acceso a ese equipo o no existe.")
		return
	}
	if err := s.admin.DeleteTeam(id, ref); err != nil {
		s.prgErr(w, r, "/ui/teams/"+t.Slug, err)
		return
	}
	prg(w, r, "/ui/", "ok", "team_deleted")
}

// memberAddUI (POST /ui/teams/{team}/members).
func (s *Service) memberAddUI(w http.ResponseWriter, r *http.Request) {
	id, _ := identity.From(r.Context())
	t, err := s.admin.Team(id, r.PathValue("team"))
	if err != nil {
		s.renderError(w, http.StatusNotFound, "No tienes acceso a ese equipo o no existe.")
		return
	}
	tgID, ok := s.telegramOf(r.FormValue("telegram"))
	if !ok {
		prg(w, r, "/ui/teams/"+t.Slug, "err", "telegram")
		return
	}
	_, err = s.admin.AddMember(id, t.ID, r.FormValue("name"), tgID, r.FormValue("role"))
	if err != nil {
		s.prgErr(w, r, "/ui/teams/"+t.Slug, err)
		return
	}
	prg(w, r, "/ui/teams/"+t.Slug, "ok", "member_added")
}

// memberEditUI (POST /ui/members/{id}): rol y cuenta de Telegram. Un campo
// de Telegram vacío quita la cuenta vinculada.
func (s *Service) memberEditUI(w http.ResponseWriter, r *http.Request) {
	id, _ := identity.From(r.Context())
	m, err := s.Store.GetMember(r.PathValue("id"))
	if err != nil {
		s.renderError(w, http.StatusNotFound, "No se encontró el miembro.")
		return
	}
	t, err := s.admin.Team(id, m.TeamID)
	if err != nil {
		s.renderError(w, http.StatusNotFound, "No tienes acceso a ese equipo o no existe.")
		return
	}
	raw := strings.TrimSpace(r.FormValue("telegram"))
	ch := admin.MemberChanges{Role: strPtr(r.FormValue("role"))}
	if raw == "" {
		none := (*int64)(nil)
		ch.TelegramUserID = &none
	} else {
		tgID, ok := s.telegramOf(raw)
		if !ok {
			prg(w, r, "/ui/teams/"+t.Slug, "err", "telegram")
			return
		}
		ch.TelegramUserID = &tgID
	}
	if _, err := s.admin.UpdateMember(id, m.ID, ch); err != nil {
		s.prgErr(w, r, "/ui/teams/"+t.Slug, err)
		return
	}
	prg(w, r, "/ui/teams/"+t.Slug, "ok", "member_updated")
}

// memberRemoveUI (POST /ui/members/{id}/remove).
func (s *Service) memberRemoveUI(w http.ResponseWriter, r *http.Request) {
	id, _ := identity.From(r.Context())
	m, err := s.Store.GetMember(r.PathValue("id"))
	if err != nil {
		s.renderError(w, http.StatusNotFound, "No se encontró el miembro.")
		return
	}
	t, err := s.admin.Team(id, m.TeamID)
	if err != nil {
		s.renderError(w, http.StatusNotFound, "No tienes acceso a ese equipo o no existe.")
		return
	}
	if err := s.admin.RemoveMember(id, m.ID); err != nil {
		s.prgErr(w, r, "/ui/teams/"+t.Slug, err)
		return
	}
	prg(w, r, "/ui/teams/"+t.Slug, "ok", "member_removed")
}

// projectAddUI (POST /ui/teams/{team}/projects).
func (s *Service) projectAddUI(w http.ResponseWriter, r *http.Request) {
	id, _ := identity.From(r.Context())
	t, err := s.admin.Team(id, r.PathValue("team"))
	if err != nil {
		s.renderError(w, http.StatusNotFound, "No tienes acceso a ese equipo o no existe.")
		return
	}
	_, err = s.admin.AddProject(id, t.ID, r.FormValue("name"), r.FormValue("topic"))
	if err != nil {
		s.prgErr(w, r, "/ui/teams/"+t.Slug, err)
		return
	}
	prg(w, r, "/ui/teams/"+t.Slug, "ok", "project_added")
}

// projectEditUI (POST /ui/projects/{id}): cambia el tema al que se enruta.
func (s *Service) projectEditUI(w http.ResponseWriter, r *http.Request) {
	id, _ := identity.From(r.Context())
	p, err := s.Store.GetProject(r.PathValue("id"))
	if err != nil {
		s.renderError(w, http.StatusNotFound, "No se encontró el proyecto.")
		return
	}
	t, err := s.admin.Team(id, p.TeamID)
	if err != nil {
		s.renderError(w, http.StatusNotFound, "No tienes acceso a ese equipo o no existe.")
		return
	}
	_, err = s.admin.UpdateProject(id, p.ID, admin.ProjectChanges{Topic: strPtr(r.FormValue("topic"))})
	if err != nil {
		s.prgErr(w, r, "/ui/teams/"+t.Slug, err)
		return
	}
	prg(w, r, "/ui/teams/"+t.Slug, "ok", "project_updated")
}

// projectRemoveUI (POST /ui/projects/{id}/remove).
func (s *Service) projectRemoveUI(w http.ResponseWriter, r *http.Request) {
	id, _ := identity.From(r.Context())
	p, err := s.Store.GetProject(r.PathValue("id"))
	if err != nil {
		s.renderError(w, http.StatusNotFound, "No se encontró el proyecto.")
		return
	}
	t, err := s.admin.Team(id, p.TeamID)
	if err != nil {
		s.renderError(w, http.StatusNotFound, "No tienes acceso a ese equipo o no existe.")
		return
	}
	if err := s.admin.RemoveProject(id, p.ID); err != nil {
		s.prgErr(w, r, "/ui/teams/"+t.Slug, err)
		return
	}
	prg(w, r, "/ui/teams/"+t.Slug, "ok", "project_removed")
}

// keyCreateUI (POST /ui/teams/{team}/keys): crea la llave y responde con la
// pantalla que muestra el token UNA sola vez (render directo, status 200; no
// va por redirect ni query param ni queda guardado).
func (s *Service) keyCreateUI(w http.ResponseWriter, r *http.Request) {
	id, _ := identity.From(r.Context())
	t, err := s.admin.Team(id, r.PathValue("team"))
	if err != nil {
		s.renderError(w, http.StatusNotFound, "No tienes acceso a ese equipo o no existe.")
		return
	}
	if err := r.ParseForm(); err != nil {
		s.prgErr(w, r, "/ui/teams/"+t.Slug, err)
		return
	}
	scopes := r.Form["scopes"]
	if len(scopes) == 0 {
		prg(w, r, "/ui/teams/"+t.Slug, "err", "scopes")
		return
	}
	k, raw, err := s.admin.CreateKey(id, t.ID, r.FormValue("name"), scopes)
	if err != nil {
		s.prgErr(w, r, "/ui/teams/"+t.Slug, err)
		return
	}
	s.renderPage(w, http.StatusOK, "key_created", pageData{
		Title: "Llave creada", NewKey: &newKeyPage{
			TeamSlug: t.Slug, TeamName: t.Name,
			Name: k.Name, Token: raw, Scopes: strings.Join(k.Scopes, ", "),
		},
	})
}

// keyRevokeUI (POST /ui/keys/{id}/revoke).
func (s *Service) keyRevokeUI(w http.ResponseWriter, r *http.Request) {
	id, _ := identity.From(r.Context())
	k, err := s.Store.GetAgentKey(r.PathValue("id"))
	if err != nil {
		s.renderError(w, http.StatusNotFound, "No se encontró la llave.")
		return
	}
	t, err := s.admin.Team(id, k.TeamID)
	if err != nil {
		s.renderError(w, http.StatusNotFound, "No tienes acceso a ese equipo o no existe.")
		return
	}
	if err := s.admin.RevokeKey(id, k.ID); err != nil {
		s.prgErr(w, r, "/ui/teams/"+t.Slug, err)
		return
	}
	prg(w, r, "/ui/teams/"+t.Slug, "ok", "key_revoked")
}

// telegramOf interpreta lo que escribió la persona en el formulario de
// miembros: "@usuario" (resuelto con seen_users) o id numérico. "" = sin
// cuenta (nil). ok = false: no se reconoció.
func (s *Service) telegramOf(raw string) (*int64, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, true
	}
	tgID, ok := s.resolveUser(raw)
	if !ok {
		return nil, false
	}
	return &tgID, true
}

// strPtr: el valor del formulario siempre está presente, así que siempre
// cambia ("" borra el campo si aplica).
func strPtr(v string) *string { return &v }
