package httpapi_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"atc/internal/ask"
	"atc/internal/httpapi"
	"atc/internal/mcpserver"
	"atc/internal/notify"
	"atc/internal/store"
	"atc/internal/telegram"
	"atc/internal/telegram/telegramtest"
)

const apiToken = "0123456789abcdef0123456789abcdef" // gitleaks:allow (token de prueba, no es real)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func setup(t *testing.T) (*httptest.Server, *telegramtest.Fake) {
	t.Helper()
	srv, f, _ := setupFull(t)
	return srv, f
}

func setupFull(t *testing.T) (*httptest.Server, *telegramtest.Fake, *ask.Service) {
	t.Helper()
	f := telegramtest.New(t)
	st, err := store.Open(filepath.Join(t.TempDir(), "agent-notify.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	tg := telegram.New(f.URL, telegramtest.Token, quiet,
		telegram.WithSleep(func(context.Context, time.Duration) error { return nil }))
	svc := notify.NewService(tg, st, "-1001", quiet)
	asks := ask.New(tg, svc, st, ask.Config{Allowed: map[int64]bool{42: true}}, quiet)
	srv := httptest.NewServer(httpapi.New(httpapi.Deps{Notify: svc, Ask: asks, APIToken: apiToken,
		MCP: mcpserver.New(svc, asks, "test", quiet), Log: quiet}))
	t.Cleanup(srv.Close)
	return srv, f, asks
}

func post(t *testing.T, url, auth, body string) (*http.Response, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var m map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&m)
	return resp, m
}

func TestHealthzNoAuth(t *testing.T) {
	srv, _ := setup(t)
	resp, err := http.Get(srv.URL + "/healthz")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("%v %v", resp, err)
	}
}

func TestAuth401(t *testing.T) {
	srv, f := setup(t)
	for _, auth := range []string{"", "Bearer nope", "Basic " + apiToken, apiToken, "Bearer " + apiToken + "x"} {
		for _, path := range []string{"/notify", "/mcp", "/questions"} {
			resp, _ := post(t, srv.URL+path, auth, `{"message":"x"}`)
			if resp.StatusCode != 401 {
				t.Errorf("%s auth=%q → %d", path, auth, resp.StatusCode)
			}
		}
	}
	if len(f.Calls("")) != 0 {
		t.Fatal("no debe llegar a Telegram sin auth")
	}
}

func TestNotifyOK(t *testing.T) {
	srv, f := setup(t)
	resp, m := post(t, srv.URL+"/notify", "Bearer "+apiToken, `{"message":"hola","status":"success","agent":"curl"}`)
	if resp.StatusCode != 200 || m["ok"] != true || m["message_id"] == nil {
		t.Fatalf("%d %v", resp.StatusCode, m)
	}
	if !strings.HasPrefix(f.Calls("sendMessage")[0].Params["text"].(string), "✅") {
		t.Fatal("formato inesperado")
	}
}

func TestNotifyBadRequest(t *testing.T) {
	srv, _ := setup(t)
	for _, body := range []string{`{}`, `nope`, `{"message":"x","status":"meh"}`} {
		resp, m := post(t, srv.URL+"/notify", "Bearer "+apiToken, body)
		if resp.StatusCode != 400 || m["ok"] != false {
			t.Errorf("%s → %d %v", body, resp.StatusCode, m)
		}
	}
}

func TestNotifyUpstreamErrorNoTokenLeak(t *testing.T) {
	srv, f := setup(t)
	f.Enqueue("sendMessage", telegramtest.Reply{Status: 403, Body: `{"ok":false,"error_code":403,"description":"Forbidden: bot was kicked"}`})
	resp, m := post(t, srv.URL+"/notify", "Bearer "+apiToken, `{"message":"x"}`)
	if resp.StatusCode != 502 || strings.Contains(m["error"].(string), telegramtest.Token) {
		t.Fatalf("%d %v", resp.StatusCode, m)
	}
}

type bearer struct{ rt http.RoundTripper }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+apiToken)
	return b.rt.RoundTrip(r)
}

func TestMCPToolListedAndCallable(t *testing.T) {
	srv, f := setup(t)
	ctx := context.Background()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	cs, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:   srv.URL + "/mcp",
		HTTPClient: &http.Client{Transport: bearer{http.DefaultTransport}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tl := range tools.Tools {
		names[tl.Name] = true
	}
	for _, n := range []string{"notify", "ask", "get_answer", "ack_answer", "cancel_question", "list_unacked"} {
		if !names[n] {
			t.Fatalf("falta la tool %q: %v", n, names)
		}
	}

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "notify", Arguments: map[string]any{
		"message": "desde mcp", "status": "waiting", "agent": "claude-code", "topic": "mcp-test",
	}})
	if err != nil || res.IsError {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if len(f.Calls("sendMessage")) != 1 || len(f.Calls("createForumTopic")) != 1 {
		t.Fatal("no llegó a Telegram")
	}

	// Error de validación → IsError, no error de protocolo.
	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "notify", Arguments: map[string]any{"message": "x", "status": "meh"}})
	if err != nil || !res.IsError {
		t.Fatalf("esperaba IsError: res=%+v err=%v", res, err)
	}
}

func get(t *testing.T, url string) (*http.Response, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("Authorization", "Bearer "+apiToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var m map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&m)
	return resp, m
}

func TestQuestionsHTTPFlow(t *testing.T) {
	srv, _, asks := setupFull(t)
	auth := "Bearer " + apiToken

	resp, m := post(t, srv.URL+"/questions", auth, `{"question":"¿Despliego?","options":["Sí","No"],"agent":"kiro","project":"tbot"}`)
	if resp.StatusCode != 201 || m["status"] != "pending" || m["id"] == "" {
		t.Fatalf("%d %v", resp.StatusCode, m)
	}
	id := m["id"].(string)

	if resp, m = get(t, srv.URL+"/questions/"+id+"?wait=0"); m["status"] != "pending" {
		t.Fatalf("%d %v", resp.StatusCode, m)
	}
	if resp, _ = post(t, srv.URL+"/questions/"+id+"/ack", auth, ``); resp.StatusCode != 400 {
		t.Fatalf("ack de pendiente: %d", resp.StatusCode)
	}

	// El usuario toca "Sí" en Telegram mientras el agente espera con ?wait.
	go func() {
		time.Sleep(100 * time.Millisecond)
		asks.HandleUpdate(context.Background(), telegram.Update{CallbackQuery: &telegram.CallbackQuery{
			ID: "cb", From: telegram.User{ID: 42, FirstName: "Ana"}, Data: "q:" + id + ":0"}})
	}()
	resp, m = get(t, srv.URL+"/questions/"+id+"?wait=10")
	ans, _ := m["answer"].(map[string]any)
	if m["status"] != "answered" || ans["option"] != "Sí" || m["acked"] != false {
		t.Fatalf("%d %v", resp.StatusCode, m)
	}

	_, m = get(t, srv.URL+"/questions?unacked=1&agent=kiro")
	if qs := m["questions"].([]any); len(qs) != 1 {
		t.Fatalf("unacked=%v", m)
	}
	if resp, m = post(t, srv.URL+"/questions/"+id+"/ack", auth, ``); resp.StatusCode != 200 || m["acked"] != true {
		t.Fatalf("%d %v", resp.StatusCode, m)
	}
	_, m = get(t, srv.URL+"/questions?unacked=1")
	if qs := m["questions"].([]any); len(qs) != 0 {
		t.Fatalf("unacked tras ack=%v", m)
	}
	if resp, _ = get(t, srv.URL+"/questions/nope"); resp.StatusCode != 404 {
		t.Fatalf("404 esperado: %d", resp.StatusCode)
	}
	if resp, _ = post(t, srv.URL+"/questions", auth, `{"question":""}`); resp.StatusCode != 400 {
		t.Fatalf("400 esperado: %d", resp.StatusCode)
	}
}

func TestQuestionCancelHTTP(t *testing.T) {
	srv, f, _ := setupFull(t)
	_, m := post(t, srv.URL+"/questions", "Bearer "+apiToken, `{"question":"¿?"}`)
	req, _ := http.NewRequest(http.MethodDelete, srv.URL+"/questions/"+m["id"].(string), nil)
	req.Header.Set("Authorization", "Bearer "+apiToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("%v %v", resp, err)
	}
	if len(f.Calls("editMessageText")) != 1 {
		t.Fatal("cancelar debe editar el mensaje")
	}
}

func TestMCPAskFlow(t *testing.T) {
	srv, _, asks := setupFull(t)
	ctx := context.Background()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	cs, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:   srv.URL + "/mcp",
		HTTPClient: &http.Client{Transport: bearer{http.DefaultTransport}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "ask", Arguments: map[string]any{
		"question": "¿Merge?", "options": []string{"Sí", "No"}, "agent": "claude-code"}})
	if err != nil || res.IsError {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	id := res.StructuredContent.(map[string]any)["id"].(string)

	go func() {
		time.Sleep(100 * time.Millisecond)
		asks.HandleUpdate(ctx, telegram.Update{CallbackQuery: &telegram.CallbackQuery{
			ID: "cb", From: telegram.User{ID: 42}, Data: "q:" + id + ":1"}})
	}()
	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "get_answer", Arguments: map[string]any{"id": id, "wait_seconds": 10}})
	if err != nil || res.IsError {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	sc := res.StructuredContent.(map[string]any)
	if sc["status"] != "answered" || sc["answer"].(map[string]any)["option"] != "No" {
		t.Fatalf("sc=%v", sc)
	}
	res, _ = cs.CallTool(ctx, &mcp.CallToolParams{Name: "list_unacked", Arguments: map[string]any{}})
	if qs := res.StructuredContent.(map[string]any)["questions"].([]any); len(qs) != 1 {
		t.Fatalf("unacked=%v", qs)
	}
	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "ack_answer", Arguments: map[string]any{"id": id}})
	if err != nil || res.IsError || res.StructuredContent.(map[string]any)["acked"] != true {
		t.Fatalf("ack res=%+v err=%v", res, err)
	}
}

func TestSetupModeWithoutChatID(t *testing.T) {
	f := telegramtest.New(t)
	st, err := store.Open(filepath.Join(t.TempDir(), "agent-notify.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	tg := telegram.New(f.URL, telegramtest.Token, quiet)
	svc := notify.NewService(tg, st, "", quiet)
	asks := ask.New(tg, svc, st, ask.Config{Allowed: map[int64]bool{42: true}}, quiet)
	srv := httptest.NewServer(httpapi.New(httpapi.Deps{Notify: svc, Ask: asks, APIToken: apiToken, Log: quiet}))
	defer srv.Close()

	for _, c := range []struct{ path, body string }{{"/notify", `{"message":"x"}`}, {"/questions", `{"question":"x"}`}} {
		resp, m := post(t, srv.URL+c.path, "Bearer "+apiToken, c.body)
		if resp.StatusCode != 503 || !strings.Contains(m["error"].(string), "TELEGRAM_CHAT_ID") {
			t.Errorf("%s → %d %v", c.path, resp.StatusCode, m)
		}
	}
	_, m := get(t, srv.URL+"/healthz")
	if m["configured"] != false {
		t.Fatalf("healthz=%v", m)
	}
	if len(f.Calls("")) != 0 {
		t.Fatal("no debe llamar a Telegram sin chat_id")
	}
}
