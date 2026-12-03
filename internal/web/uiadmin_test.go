// Tests de las pantallas de administración web (issue #23): render por rol,
// 403 en mutaciones sin permiso, 404 en equipo ajeno, token de llave solo en
// la respuesta de creación, escape de datos, CSRF en los POST nuevos y la
// protección del equipo default.
package web_test

import (
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"atc/internal/store"
)

// mkTeam crea un equipo con slug dado.
func mkTeam(t *testing.T, e *env, slug, name string) *store.Team {
	t.Helper()
	tm := &store.Team{Slug: slug, Name: name, ChatID: "-1001234567890"}
	if err := e.st.CreateTeam(tm, e.nowT); err != nil {
		t.Fatal(err)
	}
	return tm
}

// addMemberTo agrega un miembro a un equipo existente.
func addMemberTo(t *testing.T, e *env, team *store.Team, tgID int64, name, role string) *store.Member {
	t.Helper()
	if err := e.st.CreateMember(&store.Member{TeamID: team.ID, Name: name,
		TelegramUserID: &tgID, Role: role}, e.nowT); err != nil {
		t.Fatal(err)
	}
	ms, err := e.st.ListMembers(team.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range ms {
		if m.Name == name {
			return m
		}
	}
	t.Fatal("miembro no creado")
	return nil
}

// loginAs entra al backoffice como el usuario de Telegram dado.
func loginAs(t *testing.T, e *env, tgID int64) jar {
	t.Helper()
	j := jar{}
	// requestCode de web_test regresa el PRIMER código del mock; con varios
	// logins en el mismo env hay que leer el código de este pedido.
	n := len(e.fake.Calls("sendMessage"))
	if rr := e.do(t, http.MethodPost, "/ui/login", j, url.Values{"user": {strconv.FormatInt(tgID, 10)}}, nil); rr.Code != http.StatusOK {
		t.Fatalf("POST /ui/login %d = %d", tgID, rr.Code)
	}
	code := ""
	for _, c := range e.fake.Calls("sendMessage")[n:] {
		if m := codeRe.FindStringSubmatch(c.Params["text"].(string)); m != nil {
			code = m[1]
			break
		}
	}
	if code == "" {
		t.Fatalf("sin código para %d", tgID)
	}
	if rr := e.submitCode(t, j, code); rr.Code != http.StatusSeeOther {
		t.Fatalf("login %d = %d", tgID, rr.Code)
	}
	return j
}

// get es un GET autenticado por la sesión del jar.
func get(t *testing.T, e *env, j jar, path string) *response {
	t.Helper()
	rr := e.do(t, http.MethodGet, path, j, nil, nil)
	return &response{code: rr.Code, body: rr.Body.String(), header: rr.Header()}
}

type response struct {
	code   int
	body   string
	header http.Header
}

func (r *response) location() string { return r.header.Get("Location") }

// postEnv hace un POST con formulario contra el mux autenticado por el jar.
func postEnv(t *testing.T, e *env, j jar, path string, form url.Values, hdr map[string]string) *response {
	t.Helper()
	rr := e.do(t, http.MethodPost, path, j, form, hdr)
	return &response{code: rr.Code, body: rr.Body.String(), header: rr.Header()}
}

// escenarios: un equipo propio (el usuario es admin de él) y otro ajeno.
type roles struct {
	instanceAdmin jar // admin de instancia (tg 1)
	teamAdmin     jar // admin del equipo "equipo" (tg 10)
	aprobador     jar // tg 20
	observador    jar // tg 30
	fuera         jar // tg 40: miembro de "otro", no de "equipo"
	team, otro    *store.Team
}

func setupRoles(t *testing.T, opts ...option) (*env, *roles) {
	t.Helper()
	e := newEnv(t, opts...)
	r := &roles{}
	r.team = mkTeam(t, e, "equipo", "Equipo Uno")
	r.otro = mkTeam(t, e, "otro", "Equipo Dos")
	addMemberTo(t, e, r.team, 10, "Admin Uno", store.RoleAdmin)
	addMemberTo(t, e, r.team, 20, "Aprobador Uno", store.RoleAprobador)
	addMemberTo(t, e, r.team, 30, "Observador Uno", store.RoleObservador)
	addMemberTo(t, e, r.otro, 40, "De Otro", store.RoleObservador)
	if err := e.st.SeeUser(55, "Beto", "beto"); err != nil {
		t.Fatal(err)
	}
	r.instanceAdmin = loginAs(t, e, 1)
	r.teamAdmin = loginAs(t, e, 10)
	r.aprobador = loginAs(t, e, 20)
	r.observador = loginAs(t, e, 30)
	r.fuera = loginAs(t, e, 40)
	return e, r
}

func TestUIEquiposPorRol(t *testing.T) {
	e, r := setupRoles(t)

	// Admin de instancia: ve todos los equipos y el formulario de crear.
	resp := get(t, e, r.instanceAdmin, "/ui/")
	if resp.code != http.StatusOK ||
		!strings.Contains(resp.body, "Equipo Uno") || !strings.Contains(resp.body, "Equipo Dos") ||
		!strings.Contains(resp.body, "Crear equipo") ||
		!strings.Contains(resp.body, "administrador de esta instancia") {
		t.Fatalf("home admin = %d: %s", resp.code, resp.body)
	}

	// Admin de equipo: solo ve su equipo y su rol.
	resp = get(t, e, r.teamAdmin, "/ui/")
	if resp.code != http.StatusOK || !strings.Contains(resp.body, "Equipo Uno") ||
		strings.Contains(resp.body, "Equipo Dos") || !strings.Contains(resp.body, "admin") {
		t.Fatalf("home admin de equipo = %d: %s", resp.code, resp.body)
	}
	if strings.Contains(resp.body, "Crear equipo") {
		t.Error("el admin de equipo no debe ver la creación de equipos")
	}

	// Aprobador y observador: ven su equipo.
	for _, j := range []jar{r.aprobador, r.observador} {
		resp = get(t, e, j, "/ui/")
		if resp.code != http.StatusOK || !strings.Contains(resp.body, "aprobador") && !strings.Contains(resp.body, "observador") {
			t.Fatalf("home aprobador/observador = %d: %s", resp.code, resp.body)
		}
		if strings.Contains(resp.body, "Crear equipo") {
			t.Error("rol sin permisos ve el formulario de crear equipo")
		}
	}

	// Miembro de otro equipo: no ve "equipo".
	resp = get(t, e, r.fuera, "/ui/")
	if resp.code != http.StatusOK || strings.Contains(resp.body, "Equipo Uno") {
		t.Fatalf("home ajeno = %d: %s", resp.code, resp.body)
	}
}

func TestUIEquipoPaginaPorRol(t *testing.T) {
	e, r := setupRoles(t)

	// Admin de equipo: ve todo y tiene formularios.
	resp := get(t, e, r.teamAdmin, "/ui/teams/equipo")
	if resp.code != http.StatusOK ||
		!strings.Contains(resp.body, "Agregar miembro") ||
		!strings.Contains(resp.body, "Agregar proyecto") ||
		!strings.Contains(resp.body, "Crear llave") {
		t.Fatalf("página admin de equipo = %d: %s", resp.code, resp.body)
	}

	// Aprobador y observador: ven los datos, sin formularios.
	for name, j := range map[string]jar{"aprobador": r.aprobador, "observador": r.observador} {
		resp = get(t, e, j, "/ui/teams/equipo")
		if resp.code != http.StatusOK || !strings.Contains(resp.body, "Aprobador Uno") {
			t.Fatalf("página %s = %d: %s", name, resp.code, resp.body)
		}
		for _, f := range []string{"Agregar miembro", "Agregar proyecto", "Crear llave", "Guardar"} {
			if strings.Contains(resp.body, f) {
				t.Errorf("%s ve el formulario %q", name, f)
			}
		}
	}

	// Admin de instancia: además ve el chat y la configuración.
	resp = get(t, e, r.instanceAdmin, "/ui/teams/equipo")
	if resp.code != http.StatusOK || !strings.Contains(resp.body, "-1001234567890") ||
		!strings.Contains(resp.body, "Configuración del equipo") {
		t.Fatalf("página admin instancia = %d: %s", resp.code, resp.body)
	}
}

// Un usuario web solo ve los equipos donde es miembro: otro equipo es 404,
// no 403 (en GET y en POST).
func TestUIEquipoAjeno404(t *testing.T) {
	e, r := setupRoles(t)

	if resp := get(t, e, r.teamAdmin, "/ui/teams/otro"); resp.code != http.StatusNotFound {
		t.Fatalf("GET equipo ajeno = %d, quiero 404: %s", resp.code, resp.body)
	}
	resp := postEnv(t, e, r.teamAdmin, "/ui/teams/otro/members",
		url.Values{"name": {"X"}, "role": {"observador"}, "telegram": {""}}, nil)
	if resp.code != http.StatusNotFound {
		t.Fatalf("POST a equipo ajeno = %d, quiero 404", resp.code)
	}
	if resp := get(t, e, r.fuera, "/ui/teams/equipo"); resp.code != http.StatusNotFound {
		t.Fatalf("GET de no miembro = %d, quiero 404", resp.code)
	}
}

// Las mutaciones sin permiso dan 403 aunque el formulario esté escondido.
func TestUI403EnMutaciones(t *testing.T) {
	e, r := setupRoles(t)
	base := "/ui/teams/equipo"
	casos := []struct {
		name string
		jar  jar
		path string
		form url.Values
	}{
		{"observador agrega miembro", r.observador, base + "/members",
			url.Values{"name": {"X"}, "role": {"observador"}, "telegram": {""}}},
		{"observador agrega proyecto", r.observador, base + "/projects",
			url.Values{"name": {"x"}, "topic": {""}}},
		{"observador configura el equipo", r.observador, base + "/settings",
			url.Values{"name": {"Otro"}, "chat_id": {"-1002"}}},
		{"aprobador agrega miembro", r.aprobador, base + "/members",
			url.Values{"name": {"X"}, "role": {"observador"}, "telegram": {""}}},
		{"aprobador crea llave", r.aprobador, base + "/keys",
			url.Values{"name": {"bot"}, "scopes": {"notify"}}},
		{"observador borra el equipo", r.observador, base + "/delete", url.Values{}},
	}
	for _, c := range casos {
		resp := postEnv(t, e, c.jar, c.path, c.form, nil)
		if resp.code != http.StatusForbidden {
			t.Errorf("%s = %d, quiero 403: %s", c.name, resp.code, resp.body)
		}
		if !strings.Contains(resp.body, "No tienes permiso") {
			t.Errorf("%s: falta el texto del error: %s", c.name, resp.body)
		}
	}
	// Quitar un miembro del propio equipo sin rol admin: 403.
	resp := postEnv(t, e, r.observador, "/ui/members/"+memberIDOf(t, e, r.team, "Aprobador Uno")+"/remove",
		url.Values{}, nil)
	if resp.code != http.StatusForbidden {
		t.Errorf("observador quita miembro propio = %d, quiero 403", resp.code)
	}
	// Quitar un miembro de otro equipo: 404 (no delata que existe).
	ajeno := addMemberTo(t, e, r.otro, 41, "Otro Admin", store.RoleAdmin)
	resp = postEnv(t, e, r.teamAdmin, "/ui/members/"+ajeno.ID+"/remove", url.Values{}, nil)
	if resp.code != http.StatusNotFound {
		t.Errorf("quitar miembro ajeno = %d, quiero 404", resp.code)
	}
	// Nada cambió.
	if ms, _ := e.st.ListMembers(r.otro.ID); len(ms) != 2 {
		t.Errorf("el miembro ajeno cambió: %v", ms)
	}
}

// memberIDOf regresa el id del miembro con ese nombre en el equipo.
func memberIDOf(t *testing.T, e *env, team *store.Team, name string) string {
	t.Helper()
	ms, err := e.st.ListMembers(team.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range ms {
		if m.Name == name {
			return m.ID
		}
	}
	t.Fatalf("no está el miembro %q", name)
	return ""
}

// El flujo completo de un admin de equipo: miembros, proyectos y llaves.
func TestUIFlujoDeEquipo(t *testing.T) {
	e, r := setupRoles(t)
	base := "/ui/teams/equipo"

	// Agregar miembro con @usuario.
	resp := postEnv(t, e, r.teamAdmin, base+"/members",
		url.Values{"name": {"Beto"}, "telegram": {"@beto"}, "role": {"aprobador"}}, nil)
	if resp.code != http.StatusSeeOther || !strings.Contains(resp.location(), "ok=member_added") {
		t.Fatalf("agregar miembro = %d %s", resp.code, resp.location())
	}
	resp = get(t, e, r.teamAdmin, base)
	if !strings.Contains(resp.body, "Beto") {
		t.Fatalf("falta Beto: %s", resp.body)
	}
	ms, _ := e.st.ListMembers(r.team.ID)
	var beto *store.Member
	for _, m := range ms {
		if m.Name == "Beto" {
			beto = m
		}
	}
	if beto == nil || beto.TelegramUserID == nil || *beto.TelegramUserID != 55 || beto.Role != "aprobador" {
		t.Fatalf("Beto = %+v", beto)
	}

	// Editar rol y quitar la cuenta de Telegram (campo vacío).
	resp = postEnv(t, e, r.teamAdmin, "/ui/members/"+beto.ID,
		url.Values{"role": {"observador"}, "telegram": {""}}, nil)
	if resp.code != http.StatusSeeOther || !strings.Contains(resp.location(), "ok=member_updated") {
		t.Fatalf("editar miembro = %d %s", resp.code, resp.location())
	}
	if m, err := e.st.GetMember(beto.ID); err != nil || m.Role != "observador" || m.TelegramUserID != nil {
		t.Fatalf("Beto tras editar = %+v, %v", m, err)
	}

	// Proyectos.
	resp = postEnv(t, e, r.teamAdmin, base+"/projects", url.Values{"name": {"Web"}, "topic": {"web"}}, nil)
	if resp.code != http.StatusSeeOther || !strings.Contains(resp.location(), "ok=project_added") {
		t.Fatalf("agregar proyecto = %d %s", resp.code, resp.location())
	}
	ps, _ := e.st.ListProjects(r.team.ID)
	if len(ps) != 1 || ps[0].Name != "web" || ps[0].Topic != "web" {
		t.Fatalf("proyectos = %+v", ps)
	}
	resp = postEnv(t, e, r.teamAdmin, "/ui/projects/"+ps[0].ID, url.Values{"topic": {"tema-nuevo"}}, nil)
	if resp.code != http.StatusSeeOther || !strings.Contains(resp.location(), "ok=project_updated") {
		t.Fatalf("editar proyecto = %d %s", resp.code, resp.location())
	}
	resp = postEnv(t, e, r.teamAdmin, "/ui/projects/"+ps[0].ID+"/remove", url.Values{}, nil)
	if resp.code != http.StatusSeeOther || !strings.Contains(resp.location(), "ok=project_removed") {
		t.Fatalf("quitar proyecto = %d %s", resp.code, resp.location())
	}
	if ps, _ := e.st.ListProjects(r.team.ID); len(ps) != 0 {
		t.Fatalf("proyectos tras quitar = %+v", ps)
	}

	// Llave: creación y revocación (el token se prueba aparte).
	resp = postEnv(t, e, r.teamAdmin, base+"/keys", url.Values{"name": {"bot"}, "scopes": {"notify", "ask"}}, nil)
	if resp.code != http.StatusOK {
		t.Fatalf("crear llave = %d: %s", resp.code, resp.body)
	}
	ks, _ := e.st.ListAgentKeys(r.team.ID)
	if len(ks) != 1 || ks[0].RevokedAt != nil {
		t.Fatalf("llaves = %+v", ks)
	}
	resp = postEnv(t, e, r.teamAdmin, "/ui/keys/"+ks[0].ID+"/revoke", url.Values{}, nil)
	if resp.code != http.StatusSeeOther || !strings.Contains(resp.location(), "ok=key_revoked") {
		t.Fatalf("revocar = %d %s", resp.code, resp.location())
	}
	if k, err := e.st.GetAgentKey(ks[0].ID); err != nil || k.RevokedAt == nil {
		t.Fatalf("llave tras revocar = %+v, %v", k, err)
	}
}

var tokenRe = regexp.MustCompile(`class="token">([^<]+)<`)

// El token de una llave nueva aparece SOLO en la respuesta de creación: no en
// el GET posterior ni en los logs.
func TestUITokenSoloUnaVez(t *testing.T) {
	e, r := setupRoles(t)
	base := "/ui/teams/equipo"

	resp := postEnv(t, e, r.teamAdmin, base+"/keys", url.Values{"name": {"bot"}, "scopes": {"notify"}}, nil)
	if resp.code != http.StatusOK || !strings.Contains(resp.body, "una sola") {
		t.Fatalf("crear llave = %d: %s", resp.code, resp.body)
	}
	m := tokenRe.FindStringSubmatch(resp.body)
	if m == nil || !strings.HasPrefix(m[1], "asn_") {
		t.Fatalf("sin token en la respuesta: %s", resp.body)
	}
	token := m[1]

	// El GET posterior ya no lo muestra (solo el prefijo para identificarla).
	resp = get(t, e, r.teamAdmin, base)
	if strings.Contains(resp.body, token) {
		t.Fatal("el token apareció en el GET posterior")
	}
	if strings.Contains(e.logs.String(), token) {
		t.Fatal("el token se filtró a los logs")
	}
	// La pantalla de la llave no es cacheable.
	if h := resp.header.Get("Cache-Control"); h != "no-store" {
		t.Errorf("Cache-Control = %q", h)
	}
}

// Los nombres con HTML se escapan: nada de <script> crudo en la página.
func TestUIEscapeNombre(t *testing.T) {
	e, r := setupRoles(t)
	base := "/ui/teams/equipo"

	evil := `<script>alert(1)</script>`
	resp := postEnv(t, e, r.teamAdmin, base+"/members",
		url.Values{"name": {evil}, "role": {"observador"}, "telegram": {""}}, nil)
	if resp.code != http.StatusSeeOther {
		t.Fatalf("agregar miembro = %d %s", resp.code, resp.location())
	}
	resp = get(t, e, r.teamAdmin, base)
	if strings.Contains(resp.body, "<script>") {
		t.Fatalf("el nombre salió sin escapar: %s", resp.body)
	}
	if !strings.Contains(resp.body, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Fatalf("falta el nombre escapado: %s", resp.body)
	}

	// Equipo con nombre hostil, creado por el admin de instancia.
	resp = postEnv(t, e, r.instanceAdmin, "/ui/teams",
		url.Values{"slug": {"hostil"}, "name": {evil}, "chat_id": {""}}, nil)
	if resp.code != http.StatusSeeOther {
		t.Fatalf("crear equipo = %d %s", resp.code, resp.location())
	}
	resp = get(t, e, r.instanceAdmin, "/ui/")
	if strings.Contains(resp.body, "<script>") || !strings.Contains(resp.body, "&lt;script&gt;") {
		t.Fatalf("el nombre del equipo salió sin escapar: %s", resp.body)
	}
}

// El CSRF sigue aplicando a todos los POST nuevos.
func TestUICSRFEnPOSTNuevos(t *testing.T) {
	e, r := setupRoles(t)
	mal := map[string]string{"Origin": "https://malicioso.example"}
	resp := postEnv(t, e, r.teamAdmin, "/ui/teams/equipo/members",
		url.Values{"name": {"X"}, "role": {"observador"}, "telegram": {""}}, mal)
	if resp.code != http.StatusForbidden {
		t.Fatalf("origin ajeno = %d, quiero 403", resp.code)
	}
	resp = postEnv(t, e, r.instanceAdmin, "/ui/teams",
		url.Values{"slug": {"x"}, "name": {"X"}, "chat_id": {""}}, mal)
	if resp.code != http.StatusForbidden {
		t.Fatalf("origin ajeno (equipo) = %d, quiero 403", resp.code)
	}
	// Y sin Origin ni Referer también.
	resp = postEnv(t, e, r.teamAdmin, "/ui/teams/equipo/members",
		url.Values{"name": {"X"}, "role": {"observador"}, "telegram": {""}},
		map[string]string{"Origin": ""})
	if resp.code != http.StatusForbidden {
		t.Fatalf("sin origin = %d, quiero 403", resp.code)
	}
}

// El equipo default está protegido también desde la web: no se borra, su slug
// no se puede tomar y solo cambia su nombre visible y su chat.
func TestUIDefaultProtegido(t *testing.T) {
	e, r := setupRoles(t)
	// El bootstrap no crea default si ya hay otros equipos: se crea directo.
	def := &store.Team{Slug: "default", Name: "Default", ChatID: "-1001234567890"}
	if err := e.st.CreateTeam(def, e.nowT); err != nil {
		t.Fatal(err)
	}

	// Borrarlo: 400 con el mensaje fijo (aunque sea el admin de instancia).
	resp := postEnv(t, e, r.instanceAdmin, "/ui/teams/"+def.ID+"/delete", url.Values{}, nil)
	if resp.code != http.StatusBadRequest || !strings.Contains(resp.body, "default no se puede borrar") {
		t.Fatalf("borrar default = %d: %s", resp.code, resp.body)
	}
	// Un admin de equipo ni siquiera lo ve (404).
	resp = postEnv(t, e, r.teamAdmin, "/ui/teams/"+def.ID+"/delete", url.Values{}, nil)
	if resp.code != http.StatusNotFound {
		t.Fatalf("borrar default como admin de equipo = %d, quiero 404", resp.code)
	}
	// Tomar su slug con otro equipo: conflicto.
	resp = postEnv(t, e, r.instanceAdmin, "/ui/teams",
		url.Values{"slug": {"default"}, "name": {"Copia"}, "chat_id": {""}}, nil)
	if resp.code != http.StatusSeeOther || !strings.Contains(resp.location(), "err=conflict") {
		t.Fatalf("crear equipo con slug default = %d %s", resp.code, resp.location())
	}
	// Cambiar nombre visible y chat: sí se puede.
	resp = postEnv(t, e, r.instanceAdmin, "/ui/teams/"+def.ID+"/settings",
		url.Values{"name": {"Laboratorio"}, "chat_id": {"-100999"}}, nil)
	if resp.code != http.StatusSeeOther || !strings.Contains(resp.location(), "ok=team_updated") {
		t.Fatalf("configurar default = %d %s", resp.code, resp.location())
	}
	if tm, err := e.st.GetTeamBySlug("default"); err != nil || tm.Name != "Laboratorio" || tm.ChatID != "-100999" || tm.Slug != "default" {
		t.Fatalf("default = %+v, %v", tm, err)
	}
}

// La web no deja al equipo sin admins (igual que el API y la CLI).
func TestUIUltimoAdminProtegido(t *testing.T) {
	e, r := setupRoles(t)
	ms, _ := e.st.ListMembers(r.team.ID)
	var adminID string
	for _, m := range ms {
		if m.Role == store.RoleAdmin {
			adminID = m.ID
		}
	}

	resp := postEnv(t, e, r.teamAdmin, "/ui/members/"+adminID+"/remove", url.Values{}, nil)
	if resp.code != http.StatusSeeOther || !strings.Contains(resp.location(), "err=lastadmin") {
		t.Fatalf("quitar al último admin = %d %s", resp.code, resp.location())
	}
	resp = postEnv(t, e, r.teamAdmin, "/ui/members/"+adminID,
		url.Values{"role": {"observador"}, "telegram": {""}}, nil)
	if resp.code != http.StatusSeeOther || !strings.Contains(resp.location(), "err=lastadmin") {
		t.Fatalf("degradar al último admin = %d %s", resp.code, resp.location())
	}
	if m, err := e.st.GetMember(adminID); err != nil || m.Role != store.RoleAdmin {
		t.Fatalf("el admin cambió: %+v %v", m, err)
	}
}

// Con dos admins, quitar uno sí funciona.
func TestUIDosAdmins(t *testing.T) {
	e, r := setupRoles(t)
	base := "/ui/teams/equipo"
	resp := postEnv(t, e, r.teamAdmin, base+"/members",
		url.Values{"name": {"Admin Dos"}, "role": {"admin"}, "telegram": {""}}, nil)
	if resp.code != http.StatusSeeOther {
		t.Fatalf("agregar segundo admin = %d", resp.code)
	}
	ms, _ := e.st.ListMembers(r.team.ID)
	for _, m := range ms {
		if m.Name == "Admin Dos" {
			resp = postEnv(t, e, r.teamAdmin, "/ui/members/"+m.ID+"/remove", url.Values{}, nil)
			if resp.code != http.StatusSeeOther || !strings.Contains(resp.location(), "ok=member_removed") {
				t.Fatalf("quitar segundo admin = %d %s", resp.code, resp.location())
			}
		}
	}
	if ms, _ := e.st.ListMembers(r.team.ID); len(ms) != 3 {
		t.Fatalf("miembros = %d", len(ms))
	}
}

// Los mensajes ok/err solo aceptan códigos conocidos: el query arbitrario no
// se refleja en la página.
func TestUIFlashNoRefleja(t *testing.T) {
	e, r := setupRoles(t)
	resp := get(t, e, r.teamAdmin, "/ui/?ok=<script>alert(1)</script>&err=zzz-inventado")
	if resp.code != http.StatusOK {
		t.Fatalf("home = %d", resp.code)
	}
	if strings.Contains(resp.body, "<script>") || strings.Contains(resp.body, "zzz-inventado") {
		t.Fatalf("el query se reflejó: %s", resp.body)
	}
}

// La sesión vencida manda al login incluso en las pantallas nuevas.
func TestUISesionRequerida(t *testing.T) {
	e, _ := setupRoles(t)
	e.setNow(t0.Add(13 * time.Hour)) // vencida por inactividad
	for _, path := range []string{"/ui/", "/ui/teams/equipo"} {
		j := jar{} // sin sesión
		if resp := get(t, e, j, path); resp.code != http.StatusSeeOther || resp.location() != "/ui/login" {
			t.Fatalf("GET %s sin sesión = %d %s", path, resp.code, resp.location())
		}
	}
}
