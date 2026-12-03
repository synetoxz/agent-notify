package httpapi_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"atc/internal/ask"
	"atc/internal/httpapi"
	"atc/internal/notify"
	"atc/internal/store"
	"atc/internal/telegram"
	"atc/internal/telegram/telegramtest"
)

// setupAdmin monta el servicio con el store (rutas /v1/admin incluidas) y el
// mock de Telegram.
func setupAdmin(t *testing.T) (*httptest.Server, *store.Store, *telegramtest.Fake) {
	t.Helper()
	f := telegramtest.New(t)
	st, err := store.Open(filepath.Join(t.TempDir(), "agent-notify.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	tg := telegram.New(f.URL, telegramtest.Token, quiet,
		telegram.WithSleep(func(context.Context, time.Duration) error { return nil }))
	svc := notify.NewService(tg, st, "-1001", quiet)
	asks := ask.New(tg, svc, st, ask.Config{Allowed: map[int64]bool{42: true}}, quiet)
	srv := httptest.NewServer(httpapi.New(httpapi.Deps{Notify: svc, Ask: asks, APIToken: apiToken,
		Keys: st, Store: st, Log: quiet}))
	t.Cleanup(srv.Close)
	return srv, st, f
}

// req hace una petición con auth opcional y cuerpo opcional.
func req(t *testing.T, method, url, auth, body string) (*http.Response, map[string]any) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	r, _ := http.NewRequest(method, url, rd)
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if auth != "" {
		r.Header.Set("Authorization", auth)
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var m map[string]any
	if resp.StatusCode != http.StatusNoContent {
		_ = json.NewDecoder(resp.Body).Decode(&m)
	}
	return resp, m
}

func TestAdminFullFlow(t *testing.T) {
	srv, _, f := setupAdmin(t)
	auth := "Bearer " + apiToken

	// Equipo.
	resp, m := post(t, srv.URL+"/v1/admin/teams", auth,
		`{"slug":"equipo","name":"Equipo Uno","chat_id":"-1001234567890"}`)
	if resp.StatusCode != 201 {
		t.Fatalf("team create: %d %v", resp.StatusCode, m)
	}
	teamID := m["id"].(string)

	// Miembro.
	resp, m = post(t, srv.URL+"/v1/admin/teams/equipo/members", auth,
		`{"name":"Ana","telegram_user_id":42,"role":"aprobador"}`)
	if resp.StatusCode != 201 || m["id"] == "" || m["team_id"] != teamID {
		t.Fatalf("member create: %d %v", resp.StatusCode, m)
	}
	if v, ok := m["telegram_user_id"].(float64); !ok || int64(v) != 42 {
		t.Fatalf("member telegram_user_id: %v", m["telegram_user_id"])
	}

	// Proyecto.
	resp, m = post(t, srv.URL+"/v1/admin/teams/equipo/projects", auth, `{"name":"Web","topic":"web"}`)
	if resp.StatusCode != 201 || m["id"] == "" || m["name"] != "web" {
		t.Fatalf("project create: %d %v", resp.StatusCode, m)
	}

	// Llave.
	resp, m = post(t, srv.URL+"/v1/admin/teams/equipo/keys", auth,
		`{"name":"bot","scopes":["notify","ask"]}`)
	if resp.StatusCode != 201 {
		t.Fatalf("key create: %d %v", resp.StatusCode, m)
	}
	token, _ := m["token"].(string)
	kv, _ := m["key"].(map[string]any)
	if token == "" || !strings.HasPrefix(token, "asn_") || kv["id"] == "" {
		t.Fatalf("key create: token=%q key=%v", token, kv)
	}
	keyID := kv["id"].(string)

	// La llave sirve para /notify, y Telegram recibió el envío.
	resp, m = post(t, srv.URL+"/notify", "Bearer "+token, `{"message":"hola"}`)
	if resp.StatusCode != 200 || m["ok"] != true {
		t.Fatalf("notify con llave: %d %v", resp.StatusCode, m)
	}
	if len(f.Calls("sendMessage")) != 1 {
		t.Fatal("no llegó a Telegram")
	}

	// Revocar (idempotente) y la llave deja de funcionar.
	for i := 0; i < 2; i++ {
		resp, m = req(t, http.MethodDelete, srv.URL+"/v1/admin/keys/"+keyID, auth, "")
		if resp.StatusCode != 204 {
			t.Fatalf("revoke %d: %d %v", i, resp.StatusCode, m)
		}
	}
	resp, m = post(t, srv.URL+"/notify", "Bearer "+token, `{"message":"hola"}`)
	if resp.StatusCode != 401 {
		t.Fatalf("notify con llave revocada: %d %v", resp.StatusCode, m)
	}
}

func TestAdminTeamByRef(t *testing.T) {
	srv, _, _ := setupAdmin(t)
	auth := "Bearer " + apiToken

	resp, m := post(t, srv.URL+"/v1/admin/teams", auth, `{"slug":"por-slug","name":"Equipo"}`)
	if resp.StatusCode != 201 {
		t.Fatalf("create: %d %v", resp.StatusCode, m)
	}
	id := m["id"].(string)

	for _, ref := range []string{id, "por-slug"} {
		resp, m = req(t, http.MethodGet, srv.URL+"/v1/admin/teams/"+ref, auth, "")
		if resp.StatusCode != 200 || m["id"] != id || m["slug"] != "por-slug" {
			t.Fatalf("get %q: %d %v", ref, resp.StatusCode, m)
		}
	}
}

func TestAdminPatchTeamPartial(t *testing.T) {
	srv, _, _ := setupAdmin(t)
	auth := "Bearer " + apiToken

	resp, m := post(t, srv.URL+"/v1/admin/teams", auth, `{"slug":"parche","name":"Equipo","chat_id":"-1001"}`)
	if resp.StatusCode != 201 {
		t.Fatalf("create: %d %v", resp.StatusCode, m)
	}
	id := m["id"].(string)

	resp, m = req(t, http.MethodPatch, srv.URL+"/v1/admin/teams/"+id, auth, `{"name":"Nuevo"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("patch: %d %v", resp.StatusCode, m)
	}
	if m["name"] != "Nuevo" || m["slug"] != "parche" || m["chat_id"] != "-1001" {
		t.Fatalf("patch parcial perdió campos: %v", m)
	}
}

func TestAdminErrors(t *testing.T) {
	srv, _, _ := setupAdmin(t)
	auth := "Bearer " + apiToken

	resp, m := post(t, srv.URL+"/v1/admin/teams", auth, `{"slug":"dup","name":"Uno"}`)
	if resp.StatusCode != 201 {
		t.Fatalf("create: %d %v", resp.StatusCode, m)
	}
	resp, m = post(t, srv.URL+"/v1/admin/teams", auth, `{"slug":"dup","name":"Dos"}`)
	if resp.StatusCode != 409 {
		t.Fatalf("slug duplicado: %d %v", resp.StatusCode, m)
	}

	resp, m = post(t, srv.URL+"/v1/admin/teams/dup/members", auth, `{"name":"Ana","role":"jefe"}`)
	if resp.StatusCode != 400 {
		t.Fatalf("rol inválido: %d %v", resp.StatusCode, m)
	}
	resp, m = post(t, srv.URL+"/v1/admin/teams/este/members", auth, `{"name":"Ana","role":"aprobador"}`)
	if resp.StatusCode != 404 {
		t.Fatalf("equipo inexistente: %d %v", resp.StatusCode, m)
	}

	resp, m = req(t, http.MethodPatch, srv.URL+"/v1/admin/members/nope", auth, `{"name":"X"}`)
	if resp.StatusCode != 404 {
		t.Fatalf("miembro inexistente: %d %v", resp.StatusCode, m)
	}
}

func TestAdminAgentKeyForbidden(t *testing.T) {
	srv, st, _ := setupAdmin(t)
	tm := &store.Team{Slug: "llaves", Name: "Equipo"}
	if err := st.CreateTeam(tm, time.Now()); err != nil {
		t.Fatal(err)
	}
	_, raw, err := st.CreateAgentKey(tm.ID, "bot", []string{store.ScopeNotify}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	resp, m := req(t, http.MethodGet, srv.URL+"/v1/admin/teams", "Bearer "+raw, "")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("llave de agente en /v1/admin: %d %v", resp.StatusCode, m)
	}
}

func TestAdminKeyListHasNoSecrets(t *testing.T) {
	srv, st, _ := setupAdmin(t)
	auth := "Bearer " + apiToken
	tm := &store.Team{Slug: "secreto", Name: "Equipo"}
	if err := st.CreateTeam(tm, time.Now()); err != nil {
		t.Fatal(err)
	}
	_, raw, err := st.CreateAgentKey(tm.ID, "bot", []string{store.ScopeNotify}, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	resp, err := http.NewRequest(http.MethodGet, srv.URL+"/v1/admin/teams/secreto/keys", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Header.Set("Authorization", auth)
	out, err := http.DefaultClient.Do(resp)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Body.Close()
	body, _ := io.ReadAll(out.Body)
	if out.StatusCode != 200 {
		t.Fatalf("keys list: %d %s", out.StatusCode, body)
	}
	if strings.Contains(string(body), raw) || strings.Contains(string(body), "token") ||
		strings.Contains(string(body), "hash") {
		t.Fatalf("la lista de llaves filtra secretos: %s", body)
	}
}

// El chat de un equipo es exclusivo (issue #31): crear otro equipo con el
// mismo chat o asignarlo por PATCH responde 409.
func TestAdminChatInUse409(t *testing.T) {
	srv, st, _ := setupAdmin(t)
	auth := "Bearer " + apiToken

	resp, m := post(t, srv.URL+"/v1/admin/teams", auth,
		`{"slug":"uno","name":"Uno","chat_id":"-1001234567890"}`)
	if resp.StatusCode != 201 {
		t.Fatalf("create uno: %d %v", resp.StatusCode, m)
	}
	resp, m = post(t, srv.URL+"/v1/admin/teams", auth,
		`{"slug":"dos","name":"Dos","chat_id":"-1001234567890"}`)
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("create dos con chat ajeno: %d %v, quiero 409", resp.StatusCode, m)
	}
	// Dos existe sin chat (el create con chat fue rechazado).
	resp, m = post(t, srv.URL+"/v1/admin/teams", auth, `{"slug":"dos","name":"Dos"}`)
	if resp.StatusCode != 201 {
		t.Fatalf("create dos sin chat: %d %v", resp.StatusCode, m)
	}
	resp, m = req(t, http.MethodPatch, srv.URL+"/v1/admin/teams/dos", auth,
		`{"chat_id":"-1001234567890"}`)
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("patch dos a chat ajeno: %d %v, quiero 409", resp.StatusCode, m)
	}
	resp, m = req(t, http.MethodPatch, srv.URL+"/v1/admin/teams/dos", auth,
		`{"chat_id":"-100999"}`)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("patch dos a chat libre: %d %v, quiero 200", resp.StatusCode, m)
	}
	// Reparar el chat de uno a su mismo valor sigue funcionando.
	resp, m = req(t, http.MethodPatch, srv.URL+"/v1/admin/teams/uno", auth,
		`{"chat_id":"-1001234567890"}`)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("patch uno a su propio chat: %d %v, quiero 200", resp.StatusCode, m)
	}
	// Liberar el chat de uno habilita a dos a tomarlo.
	resp, m = req(t, http.MethodPatch, srv.URL+"/v1/admin/teams/uno", auth, `{"chat_id":""}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("limpiar chat de uno: %d %v", resp.StatusCode, m)
	}
	resp, m = req(t, http.MethodPatch, srv.URL+"/v1/admin/teams/dos", auth,
		`{"chat_id":"-1001234567890"}`)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("dos toma el chat liberado: %d %v, quiero 200", resp.StatusCode, m)
	}
	if tm, err := st.GetTeamBySlug("dos"); err != nil || tm.ChatID != "-1001234567890" {
		t.Fatalf("dos = %+v, %v", tm, err)
	}
}

// El equipo default no se puede borrar ni renombrar; sí cambiar nombre y chat.
func TestAdminDefaultTeamProtected(t *testing.T) {
	srv, st, _ := setupAdmin(t)
	if _, err := st.BootstrapDefault("-1001", nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	auth := "Bearer " + apiToken
	if resp, m := req(t, http.MethodDelete, srv.URL+"/v1/admin/teams/default", auth, ""); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("borrar default: %d %v, quiero 400", resp.StatusCode, m)
	}
	if resp, m := req(t, http.MethodPatch, srv.URL+"/v1/admin/teams/default", auth, `{"slug":"otro"}`); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("renombrar default: %d %v, quiero 400", resp.StatusCode, m)
	}
	if resp, m := req(t, http.MethodPatch, srv.URL+"/v1/admin/teams/default", auth, `{"name":"Lab","chat_id":"-1002"}`); resp.StatusCode != http.StatusOK {
		t.Errorf("cambiar nombre y chat de default: %d %v, quiero 200", resp.StatusCode, m)
	}
	if tm, err := st.GetTeamBySlug("default"); err != nil || tm.ChatID != "-1002" || tm.Name != "Lab" {
		t.Errorf("default = %+v %v", tm, err)
	}
}
