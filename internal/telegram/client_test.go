package telegram_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"atc/internal/telegram"
	"atc/internal/telegram/telegramtest"
)

type sleeps struct{ d []time.Duration }

func (s *sleeps) fn(_ context.Context, d time.Duration) error { s.d = append(s.d, d); return nil }

func newClient(base string, s *sleeps, logBuf *bytes.Buffer) *telegram.Client {
	if logBuf == nil {
		logBuf = &bytes.Buffer{}
	}
	return telegram.New(base, telegramtest.Token, slog.New(slog.NewTextHandler(logBuf, nil)),
		telegram.WithSleep(s.fn), telegram.WithBackoffBase(100*time.Millisecond))
}

func params() telegram.SendParams {
	return telegram.SendParams{ChatID: "-1001", Text: "hola", ParseMode: "HTML"}
}

func TestSendOK(t *testing.T) {
	f := telegramtest.New(t)
	c := newClient(f.URL, &sleeps{}, nil)
	id, err := c.SendMessage(context.Background(), params())
	if err != nil || id == 0 {
		t.Fatalf("id=%d err=%v", id, err)
	}
	calls := f.Calls("sendMessage")
	if len(calls) != 1 || calls[0].Params["text"] != "hola" || calls[0].Params["parse_mode"] != "HTML" {
		t.Fatalf("calls=%+v", calls)
	}
	if _, has := calls[0].Params["message_thread_id"]; has {
		t.Fatal("General no debe mandar message_thread_id")
	}
}

func TestRetryAfter429(t *testing.T) {
	f := telegramtest.New(t)
	f.Enqueue("sendMessage", telegramtest.Reply{Status: 429,
		Body: `{"ok":false,"error_code":429,"description":"Too Many Requests: retry after 7","parameters":{"retry_after":7}}`})
	s := &sleeps{}
	if _, err := newClient(f.URL, s, nil).SendMessage(context.Background(), params()); err != nil {
		t.Fatal(err)
	}
	if len(f.Calls("sendMessage")) != 2 || len(s.d) != 1 || s.d[0] != 7*time.Second {
		t.Fatalf("calls=%d sleeps=%v", len(f.Calls("sendMessage")), s.d)
	}
}

func TestRetry5xxExponential(t *testing.T) {
	f := telegramtest.New(t)
	bad := telegramtest.Reply{Status: 502, Body: `<html>bad gateway</html>`}
	f.Enqueue("sendMessage", bad, bad)
	s := &sleeps{}
	if _, err := newClient(f.URL, s, nil).SendMessage(context.Background(), params()); err != nil {
		t.Fatal(err)
	}
	want := []time.Duration{100 * time.Millisecond, 200 * time.Millisecond}
	if len(s.d) != 2 || s.d[0] != want[0] || s.d[1] != want[1] {
		t.Fatalf("sleeps=%v want %v", s.d, want)
	}
}

func TestRetry5xxGivesUpAfter3(t *testing.T) {
	f := telegramtest.New(t)
	bad := telegramtest.Reply{Status: 500, Body: `{"ok":false,"error_code":500,"description":"Internal"}`}
	f.Enqueue("sendMessage", bad, bad, bad, bad)
	_, err := newClient(f.URL, &sleeps{}, nil).SendMessage(context.Background(), params())
	if err == nil || len(f.Calls("sendMessage")) != 3 {
		t.Fatalf("err=%v calls=%d", err, len(f.Calls("sendMessage")))
	}
}

func TestMigrateNoRetry(t *testing.T) {
	f := telegramtest.New(t)
	f.Enqueue("sendMessage", telegramtest.Reply{Status: 400,
		Body: `{"ok":false,"error_code":400,"description":"Bad Request: group chat was upgraded to a supergroup chat","parameters":{"migrate_to_chat_id":-1009999}}`})
	var logs bytes.Buffer
	_, err := newClient(f.URL, &sleeps{}, &logs).SendMessage(context.Background(), params())
	var ae *telegram.APIError
	if !errors.As(err, &ae) || ae.MigrateToChatID != -1009999 {
		t.Fatalf("err=%v", err)
	}
	if len(f.Calls("sendMessage")) != 1 {
		t.Fatal("no debe reintentar")
	}
	if !strings.Contains(logs.String(), "-1009999") {
		t.Fatalf("falta warning con el nuevo id: %s", logs.String())
	}
}

func Test400NoRetry(t *testing.T) {
	f := telegramtest.New(t)
	f.Enqueue("sendMessage", telegramtest.Reply{Status: 400,
		Body: `{"ok":false,"error_code":400,"description":"Bad Request: can't parse entities"}`})
	_, err := newClient(f.URL, &sleeps{}, nil).SendMessage(context.Background(), params())
	if err == nil || len(f.Calls("sendMessage")) != 1 {
		t.Fatalf("err=%v calls=%d", err, len(f.Calls("sendMessage")))
	}
}

func TestThreadNotFound(t *testing.T) {
	f := telegramtest.New(t)
	p := params()
	p.MessageThreadID = 999
	_, err := newClient(f.URL, &sleeps{}, nil).SendMessage(context.Background(), p)
	if !telegram.IsThreadNotFound(err) {
		t.Fatalf("err=%v", err)
	}
}

func TestGetMe(t *testing.T) {
	f := telegramtest.New(t)
	c := newClient(f.URL, &sleeps{}, nil)
	u, err := c.GetMe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if u.Username != "mock_bot" || u.ID != 987654 {
		t.Fatalf("u=%+v", u)
	}
}

func TestGetMeError(t *testing.T) {
	f := telegramtest.New(t)
	bad := telegramtest.Reply{Status: 502, Body: "bad gateway"}
	f.Enqueue("getMe", bad, bad, bad, bad)
	_, err := newClient(f.URL, &sleeps{}, nil).GetMe(context.Background())
	if err == nil {
		t.Fatal("esperaba error tras agotar los reintentos")
	}
}

// El token va en la URL y net/http lo mete en *url.Error: nunca debe salir.
func TestNetworkErrorRedactsToken(t *testing.T) {
	f := telegramtest.New(t)
	base := f.URL
	f.Close()
	var logs bytes.Buffer
	_, err := newClient(base, &sleeps{}, &logs).SendMessage(context.Background(), params())
	if err == nil {
		t.Fatal("esperaba error de red")
	}
	if strings.Contains(err.Error(), telegramtest.Token) || strings.Contains(logs.String(), telegramtest.Token) {
		t.Fatalf("token filtrado:\nerr=%v\nlogs=%s", err, logs.String())
	}
	if !strings.Contains(err.Error(), "<redacted>") {
		t.Fatalf("esperaba marca de redacción: %v", err)
	}
}
