package notify_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"agent-notify/internal/notify"
	"agent-notify/internal/store"
	"agent-notify/internal/telegram"
	"agent-notify/internal/telegram/telegramtest"
)

type routeEnv struct {
	f   *telegramtest.Fake
	st  *store.Store
	svc *notify.Service
}

// newRouteEnv: servicio con TELEGRAM_CHAT_ID = envChat y el store expuesto.
func newRouteEnv(t *testing.T, envChat string) *routeEnv {
	t.Helper()
	f := telegramtest.New(t)
	st, err := store.Open(filepath.Join(t.TempDir(), "x.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	tg := telegram.New(f.URL, telegramtest.Token, quiet,
		telegram.WithSleep(func(context.Context, time.Duration) error { return nil }))
	return &routeEnv{f: f, st: st, svc: notify.NewService(tg, st, envChat, quiet)}
}

func (e *routeEnv) team(t *testing.T, slug, chat string) *store.Team {
	t.Helper()
	tm := &store.Team{Slug: slug, Name: slug, ChatID: chat}
	if err := e.st.CreateTeam(tm, time.Now()); err != nil {
		t.Fatal(err)
	}
	return tm
}

// lastSend regresa chat_id y message_thread_id del último sendMessage.
func (e *routeEnv) lastSend(t *testing.T) (string, int) {
	t.Helper()
	calls := e.f.Calls("sendMessage")
	if len(calls) == 0 {
		t.Fatal("no hubo sendMessage")
	}
	p := calls[len(calls)-1].Params
	th, _ := p["message_thread_id"].(float64)
	return fmt.Sprint(p["chat_id"]), int(th)
}

func TestRouteByTeamChat(t *testing.T) {
	e := newRouteEnv(t, "-1001")
	a := e.team(t, "a", "-1002")
	b := e.team(t, "b", "-1003")
	ctx := context.Background()
	for _, c := range []struct {
		team, want string
	}{{a.ID, "-1002"}, {b.ID, "-1003"}} {
		if _, err := e.svc.Notify(ctx, "test", notify.Request{Message: "hola", TeamID: c.team}); err != nil {
			t.Fatal(err)
		}
		if chat, _ := e.lastSend(t); chat != c.want {
			t.Errorf("equipo %s: chat %s, quiero %s", c.team, chat, c.want)
		}
	}
}

func TestRouteDefaultTeam(t *testing.T) {
	ctx := context.Background()

	// Sin equipos: el chat del entorno.
	e := newRouteEnv(t, "-1001")
	if _, err := e.svc.Notify(ctx, "test", notify.Request{Message: "x"}); err != nil {
		t.Fatal(err)
	}
	if chat, _ := e.lastSend(t); chat != "-1001" {
		t.Errorf("sin equipos: chat %s, quiero -1001", chat)
	}

	// default con chat propio gana sobre el entorno.
	e.team(t, "default", "-1009")
	if _, err := e.svc.Notify(ctx, "test", notify.Request{Message: "x"}); err != nil {
		t.Fatal(err)
	}
	if chat, _ := e.lastSend(t); chat != "-1009" {
		t.Errorf("default con chat: %s, quiero -1009", chat)
	}

	// default sin chat: respaldo del entorno; sin entorno, no configurado.
	e2 := newRouteEnv(t, "-1001")
	e2.team(t, "default", "")
	if !e2.svc.Configured() {
		t.Error("default sin chat con entorno: quiero configurado")
	}
	e3 := newRouteEnv(t, "")
	e3.team(t, "default", "")
	if e3.svc.Configured() {
		t.Error("sin chat en ningún lado: quiero no configurado")
	}
	if _, err := e3.svc.Notify(ctx, "test", notify.Request{Message: "x"}); !errors.Is(err, notify.ErrNotConfigured) {
		t.Errorf("err = %v, quiero ErrNotConfigured", err)
	}
}

func TestRouteTeamWithoutChat(t *testing.T) {
	e := newRouteEnv(t, "-1001")
	tm := e.team(t, "sin-chat", "")
	_, err := e.svc.Notify(context.Background(), "test", notify.Request{Message: "x", TeamID: tm.ID})
	if !errors.Is(err, notify.ErrNotConfigured) {
		t.Fatalf("err = %v, quiero ErrNotConfigured", err)
	}
	if len(e.f.Calls("sendMessage")) != 0 {
		t.Error("un equipo sin chat no debe caer al chat del entorno")
	}
}

func TestRouteProjectTopic(t *testing.T) {
	e := newRouteEnv(t, "-1001")
	a := e.team(t, "a", "-1002")
	if err := e.st.CreateProject(&store.Project{TeamID: a.ID, Name: "Mi-Repo", Topic: "deploys"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	r1, err := e.svc.Notify(ctx, "test", notify.Request{Message: "x", Project: "mi-repo", TeamID: a.ID})
	if err != nil {
		t.Fatal(err)
	}
	creates := e.f.Calls("createForumTopic")
	if len(creates) != 1 || creates[0].Params["name"] != "deploys" || fmt.Sprint(creates[0].Params["chat_id"]) != "-1002" {
		t.Fatalf("ruta del proyecto: creates=%v", creates)
	}
	// Un tema explícito gana sobre la ruta.
	r2, err := e.svc.Notify(ctx, "test", notify.Request{Message: "x", Project: "mi-repo", Topic: "otro", TeamID: a.ID})
	if err != nil {
		t.Fatal(err)
	}
	if r1.ThreadID == r2.ThreadID || e.f.Calls("createForumTopic")[1].Params["name"] != "otro" {
		t.Errorf("tema explícito: r1=%d r2=%d", r1.ThreadID, r2.ThreadID)
	}
	// Proyecto sin ruta: General.
	if _, err := e.svc.Notify(ctx, "test", notify.Request{Message: "x", Project: "otro-repo", TeamID: a.ID}); err != nil {
		t.Fatal(err)
	}
	if _, th := e.lastSend(t); th != 0 {
		t.Errorf("proyecto sin ruta: thread %d, quiero General", th)
	}
}

// El mismo nombre de tema en dos chats son dos temas distintos.
func TestTopicsPerChat(t *testing.T) {
	e := newRouteEnv(t, "-1001")
	a := e.team(t, "a", "-1002")
	b := e.team(t, "b", "-1003")
	ctx := context.Background()
	for _, tm := range []*store.Team{a, b, a} {
		if _, err := e.svc.Notify(ctx, "test", notify.Request{Message: "x", Topic: "ci", TeamID: tm.ID}); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(e.f.Calls("createForumTopic")); n != 2 {
		t.Fatalf("createForumTopic = %d, quiero 2 (uno por chat, reutilizado después)", n)
	}
	ta, _ := e.st.TopicID("-1002", "ci")
	tb, _ := e.st.TopicID("-1003", "ci")
	if ta == 0 || tb == 0 || ta == tb {
		t.Errorf("threads: a=%d b=%d, quiero distintos", ta, tb)
	}
}
