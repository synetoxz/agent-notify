package notify_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"agent-notify/internal/notify"
	"agent-notify/internal/store"
	"agent-notify/internal/telegram"
	"agent-notify/internal/telegram/telegramtest"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func newSvc(t *testing.T, f *telegramtest.Fake, path string) *notify.Service {
	t.Helper()
	st, err := store.Open(path, "")
	if err != nil {
		t.Fatal(err)
	}
	tg := telegram.New(f.URL, telegramtest.Token, quiet,
		telegram.WithSleep(func(context.Context, time.Duration) error { return nil }))
	return notify.NewService(tg, st, "-1001", quiet)
}

func TestNotifyGeneral(t *testing.T) {
	f := telegramtest.New(t)
	svc := newSvc(t, f, filepath.Join(t.TempDir(), "agent-notify.db"))
	for _, topic := range []string{"", "General", "general"} {
		res, err := svc.Notify(context.Background(), "test", notify.Request{Message: "hola", Status: "success", Topic: topic, Silent: true})
		if err != nil || res.MessageID == 0 {
			t.Fatalf("%q: %+v %v", topic, res, err)
		}
	}
	if len(f.Calls("createForumTopic")) != 0 {
		t.Fatal("General no debe crear temas")
	}
	c := f.Calls("sendMessage")[0]
	if _, has := c.Params["message_thread_id"]; has || c.Params["disable_notification"] != true {
		t.Fatalf("params=%v", c.Params)
	}
}

func TestNotifyInvalid(t *testing.T) {
	f := telegramtest.New(t)
	svc := newSvc(t, f, filepath.Join(t.TempDir(), "agent-notify.db"))
	_, err := svc.Notify(context.Background(), "test", notify.Request{})
	if !errors.Is(err, notify.ErrInvalid) || len(f.Calls("")) != 0 {
		t.Fatalf("err=%v calls=%d", err, len(f.Calls("")))
	}
}

func TestTopicCreatedPersistedAndReused(t *testing.T) {
	f := telegramtest.New(t)
	path := filepath.Join(t.TempDir(), "agent-notify.db")
	svc := newSvc(t, f, path)
	ctx := context.Background()

	r1, err := svc.Notify(ctx, "test", notify.Request{Message: "1", Topic: "test-topic"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Notify(ctx, "test", notify.Request{Message: "2", Topic: "test-topic"}); err != nil {
		t.Fatal(err)
	}
	// "Reinicio": servicio nuevo sobre el mismo archivo.
	svc2 := newSvc(t, f, path)
	r3, err := svc2.Notify(ctx, "test", notify.Request{Message: "3", Topic: "test-topic"})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(f.Calls("createForumTopic")); n != 1 {
		t.Fatalf("createForumTopic llamado %d veces, want 1", n)
	}
	if r1.ThreadID == 0 || r3.ThreadID != r1.ThreadID {
		t.Fatalf("thread r1=%d r3=%d", r1.ThreadID, r3.ThreadID)
	}
	for _, c := range f.Calls("sendMessage") {
		if int(c.Params["message_thread_id"].(float64)) != r1.ThreadID {
			t.Fatalf("thread equivocado: %v", c.Params)
		}
	}
}

func TestTopicConcurrentCreatesOnce(t *testing.T) {
	f := telegramtest.New(t)
	svc := newSvc(t, f, filepath.Join(t.TempDir(), "agent-notify.db"))
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := svc.Notify(context.Background(), "test", notify.Request{Message: "x", Topic: "carrera"}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := len(f.Calls("createForumTopic")); n != 1 {
		t.Fatalf("createForumTopic=%d", n)
	}
}

func TestThreadNotFoundRecreates(t *testing.T) {
	f := telegramtest.New(t)
	path := filepath.Join(t.TempDir(), "agent-notify.db")
	svc := newSvc(t, f, path)
	ctx := context.Background()

	r1, err := svc.Notify(ctx, "test", notify.Request{Message: "1", Topic: "t"})
	if err != nil {
		t.Fatal(err)
	}
	f.DeleteThread(r1.ThreadID)

	r2, err := svc.Notify(ctx, "test", notify.Request{Message: "2", Topic: "t"})
	if err != nil {
		t.Fatal(err)
	}
	if r2.ThreadID == r1.ThreadID || len(f.Calls("createForumTopic")) != 2 {
		t.Fatalf("r1=%d r2=%d creates=%d", r1.ThreadID, r2.ThreadID, len(f.Calls("createForumTopic")))
	}
	st, _ := store.Open(path, "")
	if id, _ := st.TopicID("-1001", "t"); id != r2.ThreadID {
		t.Fatalf("store=%d want %d", id, r2.ThreadID)
	}
}

func TestThreadNotFoundRetriesOnlyOnce(t *testing.T) {
	f := telegramtest.New(t)
	svc := newSvc(t, f, filepath.Join(t.TempDir(), "agent-notify.db"))
	notFound := telegramtest.Reply{Status: 400, Body: `{"ok":false,"error_code":400,"description":"Bad Request: message thread not found"}`}
	f.Enqueue("sendMessage", notFound, notFound, notFound)
	_, err := svc.Notify(context.Background(), "test", notify.Request{Message: "x", Topic: "t"})
	if !telegram.IsThreadNotFound(err) {
		t.Fatalf("err=%v", err)
	}
	if s, c := len(f.Calls("sendMessage")), len(f.Calls("createForumTopic")); s != 2 || c != 2 {
		t.Fatalf("sends=%d creates=%d (want 2/2)", s, c)
	}
}
