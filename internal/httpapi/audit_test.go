// Tests de GET /v1/admin/audit (issue #25): solo el token admin (una llave de
// agente recibe 403), filtros y el escaneo de secretos tras crear una llave
// por el API.
package httpapi_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"atc/internal/store"
)

type auditEntryView struct {
	ID     int64  `json:"id"`
	Actor  string `json:"actor"`
	TeamID string `json:"team_id"`
	Action string `json:"action"`
	Target string `json:"target"`
	Detail string `json:"detail"`
}

func auditEntries(t *testing.T, url, auth string) (int, []auditEntryView) {
	t.Helper()
	resp, m := req(t, http.MethodGet, url, auth, "")
	if m == nil {
		return resp.StatusCode, nil
	}
	var out []auditEntryView
	if b, err := json.Marshal(m["audit"]); err == nil {
		_ = json.Unmarshal(b, &out)
	}
	return resp.StatusCode, out
}

func TestAuditEndpoint(t *testing.T) {
	srv, _, _ := setupAdmin(t)
	auth := "Bearer " + apiToken

	// Flujo que genera eventos: equipo, miembro, proyecto y llave.
	if resp, m := post(t, srv.URL+"/v1/admin/teams", auth, `{"slug":"equipo","name":"Equipo"}`); resp.StatusCode != 201 {
		t.Fatalf("team create: %d %v", resp.StatusCode, m)
	}
	if resp, m := post(t, srv.URL+"/v1/admin/teams/equipo/members", auth, `{"name":"Ana","role":"aprobador"}`); resp.StatusCode != 201 {
		t.Fatalf("member create: %d %v", resp.StatusCode, m)
	}
	if resp, m := post(t, srv.URL+"/v1/admin/teams/equipo/keys", auth, `{"name":"bot","scopes":["notify","ask"]}`); resp.StatusCode != 201 {
		t.Fatalf("key create: %d %v", resp.StatusCode, m)
	}

	// Con el token admin: 200 y los eventos con actor admin-token.
	status, evs := auditEntries(t, srv.URL+"/v1/admin/audit", auth)
	if status != http.StatusOK {
		t.Fatalf("GET /v1/admin/audit = %d", status)
	}
	if len(evs) < 3 {
		t.Fatalf("eventos = %d, quiero >= 3", len(evs))
	}
	actions := map[string]bool{}
	for _, e := range evs {
		actions[e.Action] = true
		if e.Actor != "admin-token" {
			t.Errorf("actor = %q, quiero admin-token", e.Actor)
		}
	}
	for _, a := range []string{"team.create", "member.add", "key.create"} {
		if !actions[a] {
			t.Errorf("falta el evento %s", a)
		}
	}

	// Filtros.
	status, evs = auditEntries(t, srv.URL+"/v1/admin/audit?action=team.create", auth)
	if status != http.StatusOK || len(evs) != 1 || evs[0].Action != "team.create" {
		t.Errorf("filtro por acción = %d, %+v", status, evs)
	}
	status, evs = auditEntries(t, srv.URL+"/v1/admin/audit?actor=web:1", auth)
	if status != http.StatusOK || len(evs) != 0 {
		t.Errorf("filtro por actor sin resultados = %d, %+v", status, evs)
	}
	status, evs = auditEntries(t, srv.URL+"/v1/admin/audit?team=equipo", auth)
	if status != http.StatusOK || len(evs) != 3 {
		t.Errorf("filtro por equipo = %d, %d eventos", status, len(evs))
	}
	status, evs = auditEntries(t, srv.URL+"/v1/admin/audit?limit=1", auth)
	if status != http.StatusOK || len(evs) != 1 {
		t.Errorf("limit = %d, %d eventos", status, len(evs))
	}
	// since con fecha: acepta YYYY-MM-DD y RFC3339.
	for _, q := range []string{"since=2000-01-01", "since=2000-01-01T00:00:00Z"} {
		if status, _ = auditEntries(t, srv.URL+"/v1/admin/audit?"+q, auth); status != http.StatusOK {
			t.Errorf("%s = %d", q, status)
		}
	}
	if status, _ = auditEntries(t, srv.URL+"/v1/admin/audit?since=no", auth); status != http.StatusBadRequest {
		t.Errorf("since inválido = %d, quiero 400", status)
	}
	// Equipo inexistente: 404.
	if status, _ = auditEntries(t, srv.URL+"/v1/admin/audit?team=nope", auth); status != http.StatusNotFound {
		t.Errorf("team inexistente = %d, quiero 404", status)
	}

	// Con una llave de agente: 403.
	resp, m := post(t, srv.URL+"/v1/admin/teams/equipo/keys", auth, `{"name":"agente","scopes":["notify"]}`)
	if resp.StatusCode != 201 {
		t.Fatalf("llave agente: %d %v", resp.StatusCode, m)
	}
	kt := m["token"].(string)
	if status, _ = auditEntries(t, srv.URL+"/v1/admin/audit", "Bearer "+kt); status != http.StatusForbidden {
		t.Errorf("audit con llave = %d, quiero 403", status)
	}
	// Sin auth: 401.
	if status, _ = auditEntries(t, srv.URL+"/v1/admin/audit", ""); status != http.StatusUnauthorized {
		t.Errorf("audit sin auth = %d, quiero 401", status)
	}
}

// Tras crear una llave por el API, su token no queda en la bitácora.
func TestAuditSinSecretosTrasCrearLlave(t *testing.T) {
	srv, st, _ := setupAdmin(t)
	auth := "Bearer " + apiToken
	resp, m := post(t, srv.URL+"/v1/admin/teams", auth, `{"slug":"equipo","name":"Equipo"}`)
	if resp.StatusCode != 201 {
		t.Fatalf("team create: %d %v", resp.StatusCode, m)
	}
	resp, m = post(t, srv.URL+"/v1/admin/teams/equipo/keys", auth, `{"name":"bot","scopes":["notify","ask"]}`)
	if resp.StatusCode != 201 {
		t.Fatalf("key create: %d %v", resp.StatusCode, m)
	}
	token := m["token"].(string)
	if !strings.HasPrefix(token, "asn_") {
		t.Fatalf("token inesperado: %q", token)
	}

	// La respuesta de la consulta no lo trae.
	status, evs := auditEntries(t, srv.URL+"/v1/admin/audit", auth)
	if status != http.StatusOK {
		t.Fatalf("audit = %d", status)
	}
	for _, e := range evs {
		if strings.Contains(e.Detail, token) {
			t.Errorf("el token quedó en audit_log.detail: %+v", e)
		}
	}
	// Ni la base directamente.
	rows, err := st.ListAudit(store.AuditFilter{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range rows {
		if strings.Contains(e.Detail, token) || strings.Contains(e.Detail, "asn_") {
			t.Errorf("el token quedó en audit_log: %+v", e)
		}
	}
	// Y el evento de creación sí existe, con detalle inocuo.
	var found bool
	for _, e := range rows {
		if e.Action == "key.create" && strings.Contains(e.Detail, `"name":"bot"`) {
			found = true
		}
	}
	if !found {
		t.Error("falta el evento key.create")
	}
}
