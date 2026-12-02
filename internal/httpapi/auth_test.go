package httpapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agent-notify/internal/ask"
	"agent-notify/internal/httpapi"
	"agent-notify/internal/mcpserver"
	"agent-notify/internal/notify"
	"agent-notify/internal/store"
	"agent-notify/internal/telegram"
	"agent-notify/internal/telegram/telegramtest"
)

// setupKeys monta el servidor con el store como resolvedor de llaves.
func setupKeys(t *testing.T) (*httptest.Server, *store.Store) {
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
	srv := httptest.NewServer(httpapi.New(httpapi.Deps{Notify: svc, Ask: asks, APIToken: apiToken, Keys: st,
		MCP: mcpserver.New(svc, asks, "test", quiet), Log: quiet}))
	t.Cleanup(srv.Close)
	return srv, st
}

func newKey(t *testing.T, st *store.Store, scopes ...string) (*store.AgentKey, string) {
	t.Helper()
	tm := &store.Team{Slug: "equipo-" + scopes[0], Name: "Equipo", ChatID: "-1001"}
	if err := st.CreateTeam(tm, time.Now()); err != nil {
		t.Fatal(err)
	}
	approver := int64(42)
	if err := st.CreateMember(&store.Member{TeamID: tm.ID, Name: "Ana", TelegramUserID: &approver, Role: store.RoleAprobador}, time.Now()); err != nil {
		t.Fatal(err)
	}
	k, raw, err := st.CreateAgentKey(tm.ID, "bot", scopes, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return k, raw
}

type tokenRT struct {
	rt  http.RoundTripper
	tok string
}

func (b tokenRT) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.tok)
	return b.rt.RoundTrip(r)
}

func mcpSession(t *testing.T, srv *httptest.Server, tok string) (*mcp.ClientSession, error) {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	return client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   srv.URL + "/mcp",
		HTTPClient: &http.Client{Transport: tokenRT{http.DefaultTransport, tok}},
	}, nil)
}

func TestAgentKeyScopesHTTP(t *testing.T) {
	srv, st := setupKeys(t)
	_, notifyOnly := newKey(t, st, store.ScopeNotify)
	_, askOnly := newKey(t, st, store.ScopeAsk)

	cases := []struct {
		name, tok, path, body string
		want                  int
	}{
		{"notify con permiso notify", notifyOnly, "/notify", `{"message":"hola"}`, 200},
		{"notify sin permiso", askOnly, "/notify", `{"message":"hola"}`, 403},
		{"pregunta sin permiso ask", notifyOnly, "/questions", `{"question":"¿Sí?","options":["Sí","No"]}`, 403},
		{"pregunta con permiso ask", askOnly, "/questions", `{"question":"¿Sí?","options":["Sí","No"]}`, 201},
		{"admin sigue pudiendo todo", apiToken, "/notify", `{"message":"hola"}`, 200},
	}
	for _, c := range cases {
		resp, m := post(t, srv.URL+c.path, "Bearer "+c.tok, c.body)
		if resp.StatusCode != c.want {
			t.Errorf("%s: status %d (%v), quiero %d", c.name, resp.StatusCode, m, c.want)
		}
	}

	// /admin/seen es solo para el token admin.
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/admin/seen", nil)
	req.Header.Set("Authorization", "Bearer "+askOnly)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("/admin/seen con llave de agente: %d, quiero 403", resp.StatusCode)
	}
}

func TestAgentKeyRejected(t *testing.T) {
	srv, st := setupKeys(t)
	k, raw := newKey(t, st, store.ScopeNotify, store.ScopeAsk)
	altered := raw[:len(raw)-1] + map[bool]string{true: "B", false: "A"}[raw[len(raw)-1] == 'A']
	if err := st.RevokeAgentKey(k.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	for name, tok := range map[string]string{"revocada": raw, "alterada": altered} {
		for _, path := range []string{"/notify", "/questions", "/mcp"} {
			resp, _ := post(t, srv.URL+path, "Bearer "+tok, `{"message":"x"}`)
			if resp.StatusCode != http.StatusUnauthorized {
				t.Errorf("%s en %s: %d, quiero 401", name, path, resp.StatusCode)
			}
		}
	}
}

func TestAgentKeyScopesMCP(t *testing.T) {
	srv, st := setupKeys(t)
	_, notifyOnly := newKey(t, st, store.ScopeNotify)
	ctx := context.Background()
	cs, err := mcpSession(t, srv, notifyOnly)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "notify", Arguments: map[string]any{"message": "desde llave"}})
	if err != nil || res.IsError {
		t.Fatalf("notify con permiso: res=%+v err=%v", res, err)
	}
	for _, tool := range []struct {
		name string
		args map[string]any
	}{
		{"ask", map[string]any{"question": "¿Sí?", "options": []string{"Sí", "No"}}},
		{"get_answer", map[string]any{"id": "x", "wait_seconds": 1}},
		{"ack_answer", map[string]any{"id": "x"}},
		{"cancel_question", map[string]any{"id": "x"}},
		{"list_unacked", map[string]any{}},
	} {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool.name, Arguments: tool.args})
		if err != nil || !res.IsError {
			t.Errorf("%s sin permiso ask: res=%+v err=%v, quiero IsError", tool.name, res, err)
		}
	}
}

// El handler MCP solo, sin el middleware de httpapi, rechaza todo (falla cerrado).
func TestMCPWithoutIdentityFailsClosed(t *testing.T) {
	f := telegramtest.New(t)
	st, err := store.Open(filepath.Join(t.TempDir(), "x.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	tg := telegram.New(f.URL, telegramtest.Token, quiet)
	svc := notify.NewService(tg, st, "-1001", quiet)
	srv := httptest.NewServer(mcpserver.New(svc, nil, "test", quiet))
	defer srv.Close()
	if _, err := mcpSession(t, srv, apiToken); err == nil {
		t.Fatal("conectó sin identidad; quiero rechazo")
	}
	if len(f.Calls("sendMessage")) != 0 {
		t.Fatal("llegó a Telegram sin identidad")
	}
}
