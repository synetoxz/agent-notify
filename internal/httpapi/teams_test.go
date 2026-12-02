package httpapi_test

import (
	"context"
	"encoding/json"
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

type teamEnv struct {
	srv          *httptest.Server
	st           *store.Store
	asks         *ask.Service
	keyA, keyB   string
	teamA, teamB string
}

// Dos equipos: A (aprobador 100) y B (aprobador 200), cada uno con su llave.
func setupTeams(t *testing.T) *teamEnv {
	t.Helper()
	f := telegramtest.New(t)
	st, err := store.Open(filepath.Join(t.TempDir(), "agent-notify.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	now := time.Now()
	e := &teamEnv{st: st}
	for i, tg := range []int64{100, 200} {
		tm := &store.Team{Slug: []string{"a", "b"}[i], Name: "Equipo", ChatID: []string{"-1002", "-1003"}[i]}
		if err := st.CreateTeam(tm, now); err != nil {
			t.Fatal(err)
		}
		if err := st.CreateMember(&store.Member{TeamID: tm.ID, Name: "Aprobador", TelegramUserID: &tg, Role: store.RoleAprobador}, now); err != nil {
			t.Fatal(err)
		}
		_, raw, err := st.CreateAgentKey(tm.ID, "bot", []string{store.ScopeAsk}, now)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			e.teamA, e.keyA = tm.ID, raw
		} else {
			e.teamB, e.keyB = tm.ID, raw
		}
	}
	tg := telegram.New(f.URL, telegramtest.Token, quiet,
		telegram.WithSleep(func(context.Context, time.Duration) error { return nil }))
	svc := notify.NewService(tg, st, "-1001", quiet)
	e.asks = ask.New(tg, svc, st, ask.Config{Allowed: map[int64]bool{42: true}}, quiet)
	e.srv = httptest.NewServer(httpapi.New(httpapi.Deps{Notify: svc, Ask: e.asks, APIToken: apiToken, Keys: st,
		MCP: mcpserver.New(svc, e.asks, "test", quiet), Log: quiet}))
	t.Cleanup(e.srv.Close)
	return e
}

func do(t *testing.T, method, url, tok string) int {
	t.Helper()
	req, _ := http.NewRequest(method, url, nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestTeamIsolationHTTP(t *testing.T) {
	e := setupTeams(t)
	resp, m := post(t, e.srv.URL+"/questions", "Bearer "+e.keyA, `{"question":"¿Sí?","options":["Sí","No"]}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("crear con llave A: %d %v", resp.StatusCode, m)
	}
	id := m["id"].(string)
	if q, _ := e.st.GetQuestion(id); q.TeamID != e.teamA {
		t.Fatalf("team_id = %q, quiero el equipo A", q.TeamID)
	}

	// B no la ve: 404 (no 403, para no revelar que existe).
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/questions/" + id},
		{http.MethodPost, "/questions/" + id + "/ack"},
		{http.MethodDelete, "/questions/" + id},
	} {
		if got := do(t, c.method, e.srv.URL+c.path, e.keyB); got != http.StatusNotFound {
			t.Errorf("llave B %s %s: %d, quiero 404", c.method, c.path, got)
		}
	}
	if q, _ := e.st.GetQuestion(id); q.Status != store.StatusPending {
		t.Fatalf("B logró cambiar la pregunta de A: %s", q.Status)
	}

	// Listados: A la ve, B no, el admin sí.
	count := func(tok string) int {
		req, _ := http.NewRequest(http.MethodGet, e.srv.URL+"/questions", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out struct{ Questions []map[string]any }
		_ = decodeJSON(resp, &out)
		return len(out.Questions)
	}
	if a, b, admin := count(e.keyA), count(e.keyB), count(apiToken); a != 1 || b != 0 || admin != 1 {
		t.Errorf("listados A=%d B=%d admin=%d, quiero 1, 0, 1", a, b, admin)
	}

	// A sí puede leerla y cancelarla.
	if got := do(t, http.MethodGet, e.srv.URL+"/questions/"+id, e.keyA); got != http.StatusOK {
		t.Errorf("llave A GET: %d", got)
	}
	if got := do(t, http.MethodDelete, e.srv.URL+"/questions/"+id, e.keyA); got != http.StatusOK {
		t.Errorf("llave A DELETE: %d", got)
	}
}

func TestTeamIsolationMCP(t *testing.T) {
	e := setupTeams(t)
	ctx := context.Background()
	csA, err := mcpSession(t, e.srv, e.keyA)
	if err != nil {
		t.Fatal(err)
	}
	defer csA.Close()
	res, err := csA.CallTool(ctx, &mcp.CallToolParams{Name: "ask", Arguments: map[string]any{
		"question": "¿Sí?", "options": []string{"Sí", "No"}}})
	if err != nil || res.IsError {
		t.Fatalf("ask con A: %+v %v", res, err)
	}
	id := res.StructuredContent.(map[string]any)["id"].(string)

	csB, err := mcpSession(t, e.srv, e.keyB)
	if err != nil {
		t.Fatal(err)
	}
	defer csB.Close()
	for _, tool := range []string{"get_answer", "ack_answer", "cancel_question"} {
		res, err := csB.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: map[string]any{"id": id, "wait_seconds": 1}})
		if err != nil || !res.IsError {
			t.Errorf("%s con B sobre la pregunta de A: %+v %v, quiero IsError", tool, res, err)
		}
	}
	if q, _ := e.st.GetQuestion(id); q.Status != store.StatusPending {
		t.Fatalf("B logró cambiar la pregunta de A: %s", q.Status)
	}
}

// Solo los aprobadores del equipo de la pregunta pueden responderla.
func TestTeamApproversInTelegram(t *testing.T) {
	e := setupTeams(t)
	ctx := context.Background()
	q, err := e.asks.Ask(ctx, "test", ask.Request{Question: "¿Sí?", Options: []string{"Sí", "No"}, TeamID: e.teamA})
	if err != nil {
		t.Fatal(err)
	}
	click := func(user int64) {
		e.asks.HandleUpdate(ctx, telegram.Update{CallbackQuery: &telegram.CallbackQuery{
			ID: "cb", From: telegram.User{ID: user}, Data: "q:" + q.ID + ":0"}})
	}
	click(200) // aprobador de B
	click(42)  // allowlist del entorno: ya no aplica a preguntas con equipo
	if got, _ := e.st.GetQuestion(q.ID); got.Status != store.StatusPending {
		t.Fatalf("respondió alguien que no es aprobador de A: %s por %d", got.Status, got.AnsweredBy)
	}
	click(100) // aprobador de A
	if got, _ := e.st.GetQuestion(q.ID); got.Status != store.StatusAnswered || got.AnsweredBy != 100 {
		t.Fatalf("status=%s by=%d, quiero answered por 100", got.Status, got.AnsweredBy)
	}
}

// Un equipo sin aprobadores no puede preguntar: nadie podría responder.
func TestAskTeamWithoutApprovers(t *testing.T) {
	e := setupTeams(t)
	tm := &store.Team{Slug: "vacio", Name: "Vacío", ChatID: "-1004"}
	if err := e.st.CreateTeam(tm, time.Now()); err != nil {
		t.Fatal(err)
	}
	_, raw, err := e.st.CreateAgentKey(tm.ID, "bot", []string{store.ScopeAsk}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	resp, m := post(t, e.srv.URL+"/questions", "Bearer "+raw, `{"question":"¿Sí?","options":["Sí","No"]}`)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("equipo sin aprobadores: %d %v, quiero 400", resp.StatusCode, m)
	}
}

func decodeJSON(resp *http.Response, v any) error { return json.NewDecoder(resp.Body).Decode(v) }

// La pregunta sale al chat del equipo de la llave y la respuesta libre
// (reply en ese chat) la encuentra ahí.
func TestQuestionRoutedToTeamChat(t *testing.T) {
	e := setupTeams(t)
	resp, m := post(t, e.srv.URL+"/questions", "Bearer "+e.keyB, `{"question":"¿Nombre?"}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("crear: %d %v", resp.StatusCode, m)
	}
	q, _ := e.st.GetQuestion(m["id"].(string))
	if q.ChatID != "-1003" {
		t.Fatalf("chat de la pregunta = %s, quiero -1003 (equipo B)", q.ChatID)
	}
	ctx := context.Background()
	e.asks.HandleUpdate(ctx, telegram.Update{Message: &telegram.Message{
		MessageID: 999, From: &telegram.User{ID: 200}, Chat: &telegram.Chat{ID: -1003}, Text: "Ana",
		ReplyToMessage: &telegram.Message{MessageID: q.MessageID}}})
	if got, _ := e.st.GetQuestion(q.ID); got.Status != store.StatusAnswered || got.AnswerText != "Ana" {
		t.Fatalf("status=%s text=%q, quiero respondida con texto", got.Status, got.AnswerText)
	}
}
