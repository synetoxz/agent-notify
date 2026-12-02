package ask_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agent-notify/internal/ask"
	"agent-notify/internal/notify"
	"agent-notify/internal/store"
	"agent-notify/internal/telegram"
	"agent-notify/internal/telegram/telegramtest"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

const (
	me       = int64(42)
	stranger = int64(666)
	chatID   = "-1001"
)

type env struct {
	f    *telegramtest.Fake
	st   *store.Store
	tg   *telegram.Client
	asks *ask.Service
	path string
}

func setup(t *testing.T) *env {
	t.Helper()
	f := telegramtest.New(t)
	path := filepath.Join(t.TempDir(), "agent-notify.db")
	return reopen(t, f, path)
}

func reopen(t *testing.T, f *telegramtest.Fake, path string) *env {
	t.Helper()
	st, err := store.Open(path, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	tg := telegram.New(f.URL, telegramtest.Token, quiet,
		telegram.WithSleep(func(context.Context, time.Duration) error { return nil }))
	svc := notify.NewService(tg, st, chatID, quiet)
	asks := ask.New(tg, svc, st, ask.Config{Allowed: map[int64]bool{me: true}}, quiet)
	return &env{f: f, st: st, tg: tg, asks: asks, path: path}
}

func ptr[T any](v T) *T { return &v }

func click(q *store.Question, from int64, data string) telegram.Update {
	return telegram.Update{CallbackQuery: &telegram.CallbackQuery{
		ID: "cb1", From: telegram.User{ID: from, FirstName: "Ana"}, Data: data,
		Message: &telegram.Message{MessageID: q.MessageID, Chat: &telegram.Chat{ID: -1001}},
	}}
}

func reply(to int, from int64, text string) telegram.Update {
	return telegram.Update{Message: &telegram.Message{
		MessageID: 999, Text: text, From: &telegram.User{ID: from, FirstName: "Ana"},
		Chat:           &telegram.Chat{ID: -1001, Title: "Mi Lab", Type: "supergroup"},
		ReplyToMessage: &telegram.Message{MessageID: to},
	}}
}

func TestAskSendsKeyboard(t *testing.T) {
	e := setup(t)
	q, err := e.asks.Ask(context.Background(), "test", ask.Request{
		Question: "¿Despliego?", Options: []string{"Sí", "No"}, Agent: "claude-code", Project: "tbot", Topic: "deploys"})
	if err != nil {
		t.Fatal(err)
	}
	if q.Status != store.StatusPending || q.MessageID == 0 || q.ThreadID == 0 || q.AllowText {
		t.Fatalf("%+v", q)
	}
	send := e.f.Calls("sendMessage")[0].Params
	kb := send["reply_markup"].(map[string]any)["inline_keyboard"].([]any)
	first := kb[0].([]any)
	if len(first) != 2 || first[0].(map[string]any)["callback_data"] != "q:"+q.ID+":0" {
		t.Fatalf("teclado=%v", kb)
	}
	if !strings.Contains(send["text"].(string), "⏳") || !strings.Contains(send["text"].(string), "expira en 1 h") {
		t.Fatalf("texto=%v", send["text"])
	}
	// Con opciones, allow_text es false por default: no hay botón de texto libre.
	if len(kb) != 1 {
		t.Fatalf("no esperaba botón de texto libre: %v", kb)
	}
}

func TestAskValidation(t *testing.T) {
	e := setup(t)
	long := strings.Repeat("x", 61)
	for _, r := range []ask.Request{
		{},
		{Question: "q", Options: []string{long}},
		{Question: "q", Options: []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k"}},
		{Question: "q", AllowText: ptr(false)},
		{Question: "q", TTLSeconds: 10},
		{Question: "q", TTLSeconds: 90000},
	} {
		if _, err := e.asks.Ask(context.Background(), "test", r); !errors.Is(err, ask.ErrInvalid) {
			t.Errorf("%+v: esperaba ErrInvalid, got %v", r, err)
		}
	}
	if n := len(e.f.Calls("sendMessage")); n != 0 {
		t.Fatalf("no debía enviar nada: %d", n)
	}
}

func TestAskRequiresAllowlist(t *testing.T) {
	f := telegramtest.New(t)
	st, _ := store.Open(filepath.Join(t.TempDir(), "db"), "")
	defer st.Close()
	tg := telegram.New(f.URL, telegramtest.Token, quiet)
	asks := ask.New(tg, notify.NewService(tg, st, chatID, quiet), st, ask.Config{}, quiet)
	if _, err := asks.Ask(context.Background(), "t", ask.Request{Question: "q", Options: []string{"a"}}); !errors.Is(err, ask.ErrInvalid) {
		t.Fatalf("err=%v", err)
	}
}

func TestClickAnswersAndEdits(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	q, _ := e.asks.Ask(ctx, "test", ask.Request{Question: "¿Despliego?", Options: []string{"Sí", "No"}})

	e.asks.HandleUpdate(ctx, click(q, me, "q:"+q.ID+":1"))

	got, _ := e.asks.Get(ctx, "", q.ID, 0)
	v := ask.ToView(got)
	if v.Status != "answered" || v.Answer == nil || v.Answer.Option != "No" || *v.Answer.OptionIndex != 1 ||
		v.Answer.By.ID != me || v.Acked {
		t.Fatalf("view=%+v answer=%+v", v, v.Answer)
	}
	edit := e.f.Calls("editMessageText")
	if len(edit) != 1 || !strings.Contains(edit[0].Params["text"].(string), "✅ <b>Respuesta:</b> No") {
		t.Fatalf("edit=%v", edit)
	}
	if _, has := edit[0].Params["reply_markup"]; has {
		t.Fatal("el edit debe quitar los botones")
	}
	if strings.Contains(edit[0].Params["text"].(string), "Elige una opción") {
		t.Fatal("debe quitar la línea de instrucciones")
	}
	cb := e.f.Calls("answerCallbackQuery")
	if len(cb) != 1 || !strings.Contains(cb[0].Params["text"].(string), "Registrado") {
		t.Fatalf("cb=%v", cb)
	}

	// Segundo clic: ya cerrada, no cambia la respuesta.
	e.asks.HandleUpdate(ctx, click(q, me, "q:"+q.ID+":0"))
	got, _ = e.asks.Get(ctx, "", q.ID, 0)
	if *got.AnswerIndex != 1 || len(e.f.Calls("editMessageText")) != 1 {
		t.Fatal("una pregunta respondida no debe cambiar")
	}
}

func TestStrangerCannotAnswer(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	q, _ := e.asks.Ask(ctx, "test", ask.Request{Question: "¿?", Options: []string{"Sí"}, AllowText: ptr(true)})

	e.asks.HandleUpdate(ctx, click(q, stranger, "q:"+q.ID+":0"))
	e.asks.HandleUpdate(ctx, reply(q.MessageID, stranger, "yo decido"))

	got, _ := e.asks.Get(ctx, "", q.ID, 0)
	if got.Status != store.StatusPending {
		t.Fatalf("status=%s", got.Status)
	}
	cb := e.f.Calls("answerCallbackQuery")
	if len(cb) != 1 || cb[0].Params["show_alert"] != true || !strings.Contains(cb[0].Params["text"].(string), "No estás autorizado") {
		t.Fatalf("cb=%v", cb)
	}
}

func TestFreeTextViaButtonAndReply(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	q, _ := e.asks.Ask(ctx, "test", ask.Request{Question: "¿Qué rama?", Options: []string{"main"}, AllowText: ptr(true)})

	kb := e.f.Calls("sendMessage")[0].Params["reply_markup"].(map[string]any)["inline_keyboard"].([]any)
	last := kb[len(kb)-1].([]any)[0].(map[string]any)
	if last["callback_data"] != "q:"+q.ID+":t" {
		t.Fatalf("falta botón de texto libre: %v", kb)
	}

	e.asks.HandleUpdate(ctx, click(q, me, "q:"+q.ID+":t"))
	sends := e.f.Calls("sendMessage")
	prompt := sends[len(sends)-1].Params
	if prompt["reply_markup"].(map[string]any)["force_reply"] != true {
		t.Fatalf("prompt=%v", prompt)
	}
	stored, _ := e.st.GetQuestion(q.ID)
	if stored.PromptMsgID == 0 {
		t.Fatal("no guardó el id del prompt")
	}

	e.asks.HandleUpdate(ctx, reply(stored.PromptMsgID, me, "  release/2.1  "))
	got, _ := e.asks.Get(ctx, "", q.ID, 0)
	v := ask.ToView(got)
	if v.Status != "answered" || v.Answer.Text != "release/2.1" || v.Answer.OptionIndex != nil {
		t.Fatalf("answer=%+v", v.Answer)
	}
}

func TestTextOnlyQuestionUsesForceReply(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	q, err := e.asks.Ask(ctx, "test", ask.Request{Question: "¿Nombre del release?"})
	if err != nil {
		t.Fatal(err)
	}
	send := e.f.Calls("sendMessage")[0].Params
	if send["reply_markup"].(map[string]any)["force_reply"] != true {
		t.Fatalf("send=%v", send)
	}
	// Reply directo al mensaje de la pregunta.
	e.asks.HandleUpdate(ctx, reply(q.MessageID, me, "v2.1"))
	got, _ := e.asks.Get(ctx, "", q.ID, 0)
	if got.Status != store.StatusAnswered || got.AnswerText != "v2.1" {
		t.Fatalf("%+v", got)
	}
}

func TestRepliesIgnoredWhenTextNotAllowed(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	q, _ := e.asks.Ask(ctx, "test", ask.Request{Question: "¿?", Options: []string{"Sí", "No"}})
	e.asks.HandleUpdate(ctx, reply(q.MessageID, me, "quizá"))
	if got, _ := e.asks.Get(ctx, "", q.ID, 0); got.Status != store.StatusPending {
		t.Fatal("no debía aceptar texto")
	}
}

func TestGetWaitsUntilAnswered(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	q, _ := e.asks.Ask(ctx, "test", ask.Request{Question: "¿?", Options: []string{"Sí"}})

	go func() {
		time.Sleep(100 * time.Millisecond)
		e.asks.HandleUpdate(ctx, click(q, me, "q:"+q.ID+":0"))
	}()
	start := time.Now()
	got, err := e.asks.Get(ctx, "", q.ID, 5*time.Second)
	if err != nil || got.Status != store.StatusAnswered {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	if el := time.Since(start); el > 2*time.Second || el < 50*time.Millisecond {
		t.Fatalf("debió despertar al responder, tardó %s", el)
	}
}

func TestGetWaitTimesOutPending(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	q, _ := e.asks.Ask(ctx, "test", ask.Request{Question: "¿?", Options: []string{"Sí"}})
	start := time.Now()
	got, _ := e.asks.Get(ctx, "", q.ID, 200*time.Millisecond)
	if got.Status != store.StatusPending || time.Since(start) < 200*time.Millisecond {
		t.Fatalf("status=%s el=%s", got.Status, time.Since(start))
	}
}

func TestAckLifecycle(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	q, _ := e.asks.Ask(ctx, "test", ask.Request{Question: "¿?", Options: []string{"Sí"}, Agent: "kiro"})

	if _, err := e.asks.Ack("", q.ID); !errors.Is(err, ask.ErrInvalid) {
		t.Fatalf("ack de pendiente debe fallar: %v", err)
	}
	e.asks.HandleUpdate(ctx, click(q, me, "q:"+q.ID+":0"))

	unacked, _ := e.asks.List(store.Filter{Unacked: true, Agent: "kiro"})
	if len(unacked) != 1 || unacked[0].ID != q.ID {
		t.Fatalf("unacked=%v", unacked)
	}
	// Sin ack, la respuesta sigue entregándose igual en cada lectura.
	for range 2 {
		if got, _ := e.asks.Get(ctx, "", q.ID, 0); got.Status != store.StatusAnswered || !got.AckedAt.IsZero() {
			t.Fatal("debe seguir disponible sin ack")
		}
	}
	got, err := e.asks.Ack("", q.ID)
	if err != nil || got.AckedAt.IsZero() {
		t.Fatalf("ack: %+v %v", got, err)
	}
	first := got.AckedAt
	got, _ = e.asks.Ack("", q.ID) // idempotente
	if !got.AckedAt.Equal(first) {
		t.Fatal("ack debe ser idempotente")
	}
	if unacked, _ = e.asks.List(store.Filter{Unacked: true}); len(unacked) != 0 {
		t.Fatalf("unacked tras ack=%v", unacked)
	}
	if _, err := e.asks.Ack("", "noexiste"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("err=%v", err)
	}
}

func TestExpireAndCancel(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	q1, _ := e.asks.Ask(ctx, "test", ask.Request{Question: "uno", Options: []string{"a"}, TTLSeconds: 30})
	q2, _ := e.asks.Ask(ctx, "test", ask.Request{Question: "dos", Options: []string{"a"}})

	// Simula que pasó el tiempo: vence q1 pero no q2.
	e.asks.SetNow(func() time.Time { return time.Now().Add(31 * time.Second) })
	e.asks.ExpireDue(ctx)

	g1, _ := e.asks.Get(ctx, "", q1.ID, 0)
	g2, _ := e.asks.Get(ctx, "", q2.ID, 0)
	if g1.Status != store.StatusExpired || g2.Status != store.StatusPending {
		t.Fatalf("q1=%s q2=%s", g1.Status, g2.Status)
	}
	c, err := e.asks.Cancel(ctx, "", q2.ID)
	if err != nil || c.Status != store.StatusCancelled {
		t.Fatalf("%+v %v", c, err)
	}
	edits := e.f.Calls("editMessageText")
	if len(edits) != 2 || !strings.Contains(edits[0].Params["text"].(string), "Expiró") ||
		!strings.Contains(edits[1].Params["text"].(string), "Cancelada") {
		t.Fatalf("edits=%v", edits)
	}
	// Un clic tardío sobre una expirada no la revive.
	e.asks.HandleUpdate(ctx, click(q1, me, "q:"+q1.ID+":0"))
	if g, _ := e.asks.Get(ctx, "", q1.ID, 0); g.Status != store.StatusExpired {
		t.Fatal("expirada no debe aceptar respuesta")
	}
}

func TestQuestionsSurviveRestart(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	q, _ := e.asks.Ask(ctx, "test", ask.Request{Question: "¿?", Options: []string{"Sí", "No"}})
	e.st.Close()

	e2 := reopen(t, e.f, e.path)
	e2.asks.HandleUpdate(ctx, click(q, me, "q:"+q.ID+":0"))
	got, err := e2.asks.Get(ctx, "", q.ID, 0)
	if err != nil || got.Status != store.StatusAnswered || got.Options[0] != "Sí" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestPollerOnDemandAndOffset(t *testing.T) {
	e := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	p := ask.NewPoller(e.tg, e.st, e.asks.HandleUpdate, e.asks.Pending,
		ask.PollerConfig{Mode: ask.ModeOnDemand, Wait: 0, Interval: 10 * time.Millisecond}, quiet)
	e.asks.OnCreate = p.Wake
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()

	// Sin preguntas pendientes, on-demand no le pega a Telegram.
	time.Sleep(150 * time.Millisecond)
	if n := len(e.f.Calls("getUpdates")); n != 0 {
		t.Fatalf("on-demand sin pendientes hizo %d getUpdates", n)
	}

	q, _ := e.asks.Ask(ctx, "test", ask.Request{Question: "¿?", Options: []string{"Sí", "No"}})
	e.f.PushUpdate(map[string]any{"callback_query": map[string]any{
		"id": "cb", "data": "q:" + q.ID + ":0", "from": map[string]any{"id": me, "first_name": "Ana"},
		"message": map[string]any{"message_id": q.MessageID, "chat": map[string]any{"id": -1001}},
	}})

	got, _ := e.asks.Get(ctx, "", q.ID, 3*time.Second)
	if got.Status != store.StatusAnswered {
		t.Fatalf("status=%s", got.Status)
	}
	// El offset se confirma justo después de que HandleUpdate termina; Get puede
	// despertar un instante antes, así que se espera a que se confirme.
	var off int
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if off, _ = e.st.UpdateOffset(); off == 2 {
			break
		}
	}
	if off != 2 {
		t.Fatalf("offset=%d, want 2 (confirmado tras procesar)", off)
	}

	// Ya sin pendientes, deja de consultar.
	time.Sleep(150 * time.Millisecond)
	before := len(e.f.Calls("getUpdates"))
	time.Sleep(200 * time.Millisecond)
	if after := len(e.f.Calls("getUpdates")); after != before {
		t.Fatalf("siguió consultando sin pendientes: %d → %d", before, after)
	}
	if st := p.Status(); st.Active || st.Requests == 0 {
		t.Fatalf("status=%+v", st)
	}
	cancel()
	<-done
}

func TestPollerListenAndModes(t *testing.T) {
	e := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls atomic.Int32
	getter := getterFunc(func(ctx context.Context, off int, w time.Duration) ([]telegram.Update, error) {
		calls.Add(1)
		return nil, nil
	})

	off := ask.NewPoller(getter, e.st, e.asks.HandleUpdate, func() bool { return true },
		ask.PollerConfig{Mode: ask.ModeOff}, quiet)
	off.Run(ctx) // regresa de inmediato
	if calls.Load() != 0 {
		t.Fatal("off no debe consultar")
	}

	p := ask.NewPoller(getter, e.st, e.asks.HandleUpdate, func() bool { return false },
		ask.PollerConfig{Mode: ask.ModeOnDemand, Interval: 10 * time.Millisecond}, quiet)
	go p.Run(ctx)
	time.Sleep(50 * time.Millisecond)
	if calls.Load() != 0 {
		t.Fatal("sin pendientes no debe consultar")
	}
	p.Listen(150 * time.Millisecond) // whoami
	time.Sleep(100 * time.Millisecond)
	if calls.Load() == 0 {
		t.Fatal("Listen debe activar la escucha")
	}
}

type getterFunc func(context.Context, int, time.Duration) ([]telegram.Update, error)

func (f getterFunc) GetUpdates(ctx context.Context, off int, w time.Duration) ([]telegram.Update, error) {
	return f(ctx, off, w)
}

func TestSeenRecordsChatsAndUsers(t *testing.T) {
	e := setup(t)
	e.asks.HandleUpdate(context.Background(), reply(1, me, "hola"))
	chats, users, err := e.asks.Seen()
	if err != nil || len(chats) != 1 || chats[0].ID != -1001 || len(users) != 1 || users[0].ID != me {
		t.Fatalf("chats=%v users=%v err=%v", chats, users, err)
	}
}

func TestMigratesLegacyTopicsJSON(t *testing.T) {
	dir := t.TempDir()
	legacy := filepath.Join(dir, "topics.json")
	if err := os.WriteFile(legacy, []byte(`{"claudia-mcp": 24}`), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "agent-notify.db"), legacy)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if id, ok := st.Get("claudia-mcp"); !ok || id != 24 {
		t.Fatalf("id=%d ok=%v", id, ok)
	}
	if _, err := os.Stat(legacy + ".migrated"); err != nil {
		t.Fatal("debe renombrar el JSON migrado")
	}
}
