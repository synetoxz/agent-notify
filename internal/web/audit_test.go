// Tests de la bitácora de auditoría en el backoffice web (issue #25):
// visibilidad por rol en /ui/audit, filtros, logout auditado y el escaneo de
// secretos (ni el token de una llave nueva ni el código de login quedan en la
// bitácora ni en los logs).
package web_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"atc/internal/store"
)

// seedAudit escribe eventos de auditoría directamente en la base.
func seedAudit(t *testing.T, e *env, entries ...store.AuditEntry) {
	t.Helper()
	for _, en := range entries {
		if err := e.st.Audit(en); err != nil {
			t.Fatal(err)
		}
	}
}

// auditRows es un atajo para leer la bitácora completa.
func auditRows(t *testing.T, e *env) []*store.AuditEntry {
	t.Helper()
	evs, err := e.st.ListAudit(store.AuditFilter{Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

func TestUIAuditVisibilidadPorRol(t *testing.T) {
	e, r := setupRoles(t)
	seedAudit(t, e,
		store.AuditEntry{Actor: "admin-token", TeamID: r.team.ID, Action: "key.create", Target: "k1"},
		store.AuditEntry{Actor: "admin-token", TeamID: r.otro.ID, Action: "key.create", Target: "k2"},
		store.AuditEntry{Actor: "web:99", Action: "logout", Target: "99"},
	)
	// login.ok de los 5 logins de setupRoles.

	// Admin de instancia: ve todo, incluidos los logins (eventos sin equipo).
	resp := get(t, e, r.instanceAdmin, "/ui/audit")
	if resp.code != http.StatusOK {
		t.Fatalf("/ui/audit admin = %d: %s", resp.code, resp.body)
	}
	for _, want := range []string{"login.ok", "key.create", "logout", "web:99"} {
		if !strings.Contains(resp.body, want) {
			t.Errorf("a la instancia le falta %q", want)
		}
	}

	// Admin de equipo: solo su equipo; los logins no aparecen.
	resp = get(t, e, r.teamAdmin, "/ui/audit")
	if resp.code != http.StatusOK {
		t.Fatalf("/ui/audit admin de equipo = %d", resp.code)
	}
	if !strings.Contains(resp.body, "key.create") || strings.Contains(resp.body, "login.ok") ||
		strings.Contains(resp.body, "logout") || strings.Contains(resp.body, "web:99") {
		t.Errorf("el admin de equipo ve de más: %s", resp.body)
	}

	// Aprobador y observador: 403.
	for name, j := range map[string]jar{"aprobador": r.aprobador, "observador": r.observador} {
		resp = get(t, e, j, "/ui/audit")
		if resp.code != http.StatusForbidden {
			t.Errorf("/ui/audit %s = %d, quiero 403", name, resp.code)
		}
	}

	// Miembro de otro equipo sin rol admin: 403 aunque tenga equipo.
	resp = get(t, e, r.fuera, "/ui/audit")
	if resp.code != http.StatusForbidden {
		t.Errorf("/ui/audit observador de otro = %d, quiero 403", resp.code)
	}
}

// El enlace a la bitácora en /ui/ solo aparece para quien puede verla.
func TestUIAuditEnlace(t *testing.T) {
	e, r := setupRoles(t)
	for name, j := range map[string]jar{"instancia": r.instanceAdmin, "teamAdmin": r.teamAdmin} {
		resp := get(t, e, j, "/ui/")
		if resp.code != http.StatusOK || !strings.Contains(resp.body, "/ui/audit") {
			t.Errorf("%s sin enlace a la bitácora: %d", name, resp.code)
		}
	}
	for name, j := range map[string]jar{"aprobador": r.aprobador, "observador": r.observador} {
		resp := get(t, e, j, "/ui/")
		if strings.Contains(resp.body, "/ui/audit") {
			t.Errorf("%s ve el enlace a la bitácora", name)
		}
	}
}

// Filtros de la pantalla: equipo, actor, acción y fecha desde.
func TestUIAuditFiltros(t *testing.T) {
	e, r := setupRoles(t)
	seedAudit(t, e,
		store.AuditEntry{Actor: "admin-token", TeamID: r.team.ID, Action: "key.create", Target: "k1"},
		store.AuditEntry{Actor: "web:10", TeamID: r.team.ID, Action: "member.add", Target: "m1"},
		store.AuditEntry{Actor: "admin-token", TeamID: r.otro.ID, Action: "key.create", Target: "k2"},
	)

	// Por acción.
	resp := get(t, e, r.instanceAdmin, "/ui/audit?action=member.add")
	if resp.code != http.StatusOK || !strings.Contains(resp.body, "member.add") ||
		strings.Contains(resp.body, ">key.create<") {
		t.Errorf("filtro por acción: %s", resp.body)
	}
	// Por actor.
	resp = get(t, e, r.instanceAdmin, "/ui/audit?actor=web:10")
	if resp.code != http.StatusOK || !strings.Contains(resp.body, "member.add") ||
		strings.Contains(resp.body, ">key.create<") {
		t.Errorf("filtro por actor: %s", resp.body)
	}
	// Por equipo (admin de instancia, otro equipo: sí puede).
	resp = get(t, e, r.instanceAdmin, "/ui/audit?team=otro")
	if resp.code != http.StatusOK || !strings.Contains(resp.body, "key.create") ||
		strings.Contains(resp.body, "member.add") {
		t.Errorf("filtro por equipo: %s", resp.body)
	}
	// Desde (los logins son a t0; el corte los deja fuera… pero solo hay
	// logins a t0, así que filtra por un evento posterior no hay: solo
	// verificamos que la fecha válida responde 200).
	resp = get(t, e, r.instanceAdmin, "/ui/audit?since=1999-01-01")
	if resp.code != http.StatusOK {
		t.Errorf("since válido = %d", resp.code)
	}
	// Fecha inválida: no filtra (no revienta).
	resp = get(t, e, r.instanceAdmin, "/ui/audit?since=ayer")
	if resp.code != http.StatusOK {
		t.Errorf("since inválido = %d", resp.code)
	}
}

// Un admin de equipo no puede pedir la bitácora de otro equipo (404) ni
// filtrar por uno donde no es admin.
func TestUIAuditFiltroDeEquipoAjeno(t *testing.T) {
	e, r := setupRoles(t)
	seedAudit(t, e, store.AuditEntry{Actor: "admin-token", TeamID: r.otro.ID, Action: "key.create", Target: "k2"})
	resp := get(t, e, r.teamAdmin, "/ui/audit?team=otro")
	if resp.code != http.StatusNotFound {
		t.Fatalf("team ajeno = %d, quiero 404", resp.code)
	}
	if strings.Contains(resp.body, "key.create") {
		t.Error("el equipo ajeno se filtró hacia el admin de equipo")
	}
}

// El logout queda en la bitácora con actor web:<id>.
func TestUIAuditLogout(t *testing.T) {
	e, r := setupRoles(t)
	resp := postEnv(t, e, r.teamAdmin, "/ui/logout", url.Values{}, nil)
	if resp.code != http.StatusSeeOther {
		t.Fatalf("logout = %d", resp.code)
	}
	evs := auditRows(t, e)
	var logout *store.AuditEntry
	for _, ev := range evs {
		if ev.Action == "logout" {
			logout = ev
		}
	}
	if logout == nil || logout.Actor != "web:10" {
		t.Fatalf("logout en la bitácora = %+v", logout)
	}
}

// Escaneo de secretos: ni el token de una llave creada desde la web ni el
// código de un login fallado quedan en audit_log.detail ni en los logs.
func TestUIAuditSinSecretos(t *testing.T) {
	e, r := setupRoles(t)
	base := "/ui/teams/equipo"

	// Crear llave desde la web.
	resp := postEnv(t, e, r.teamAdmin, base+"/keys", url.Values{"name": {"bot"}, "scopes": {"notify", "ask"}}, nil)
	if resp.code != http.StatusOK {
		t.Fatalf("crear llave = %d: %s", resp.code, resp.body)
	}
	m := tokenRe.FindStringSubmatch(resp.body)
	if m == nil {
		t.Fatalf("sin token en la respuesta: %s", resp.body)
	}
	token := m[1]

	// Login fallido: el código va al privado y se rechaza.
	j := jar{}
	e.requestCode(t, j, "20")
	e.submitCode(t, j, "111111")

	// Nada del token ni del código en la bitácora.
	for _, ev := range auditRows(t, e) {
		if strings.Contains(ev.Detail, token) || strings.Contains(ev.Detail, "111111") ||
			strings.Contains(ev.Detail, "asn_") {
			t.Errorf("secreto en audit_log: %+v", ev)
		}
	}
	// Ni en la pantalla de la bitácora ni en los logs.
	resp = get(t, e, r.instanceAdmin, "/ui/audit")
	if strings.Contains(resp.body, token) || strings.Contains(resp.body, "111111") {
		t.Errorf("secreto en /ui/audit: %s", resp.body)
	}
	if strings.Contains(e.logs.String(), token) || strings.Contains(e.logs.String(), "111111") {
		t.Errorf("secreto en los logs: %s", e.logs.String())
	}
	// El evento de la llave sí está, con su detalle inocuo.
	var found bool
	for _, ev := range auditRows(t, e) {
		if ev.Action == "key.create" && strings.Contains(ev.Detail, `"name":"bot"`) {
			found = true
		}
	}
	if !found {
		t.Error("falta el evento key.create de la llave creada por la web")
	}
}
