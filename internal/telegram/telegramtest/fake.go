// Package telegramtest es un mock de la Bot API para tests (vía TELEGRAM_API_BASE).
package telegramtest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

const Token = "123456:TEST-TOKEN-never-leak"

type Call struct {
	Method string
	Params map[string]any
}

// Reply es una respuesta programada: status HTTP y cuerpo JSON.
type Reply struct {
	Status int
	Body   string
}

type Fake struct {
	*httptest.Server
	mu      sync.Mutex
	calls   []Call
	queue   map[string][]Reply
	nextMsg int
	nextTh  int
	// Threads válidos; si un sendMessage usa otro, responde "thread not found".
	threads map[int]bool
	updates []map[string]any
	nextUp  int
}

// PushUpdate encola un update (se le asigna update_id) para getUpdates.
func (f *Fake) PushUpdate(u map[string]any) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextUp++
	u["update_id"] = f.nextUp
	f.updates = append(f.updates, u)
	return f.nextUp
}

func New(t *testing.T) *Fake {
	f := &Fake{queue: map[string][]Reply{}, nextMsg: 100, nextTh: 10, threads: map[int]bool{}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.Close)
	return f
}

// Enqueue programa respuestas para method, consumidas en orden antes del default.
func (f *Fake) Enqueue(method string, r ...Reply) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queue[method] = append(f.queue[method], r...)
}

// DeleteThread simula que alguien borró el tema en Telegram.
func (f *Fake) DeleteThread(id int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.threads, id)
}

func (f *Fake) Calls(method string) []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Call
	for _, c := range f.calls {
		if method == "" || c.Method == method {
			out = append(out, c)
		}
	}
	return out
}

func (f *Fake) handle(w http.ResponseWriter, r *http.Request) {
	prefix := "/bot" + Token + "/"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":404,"description":"Not Found"}`))
		return
	}
	method := strings.TrimPrefix(r.URL.Path, prefix)
	var params map[string]any
	_ = json.NewDecoder(r.Body).Decode(&params)

	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, Call{method, params})

	if q := f.queue[method]; len(q) > 0 {
		f.queue[method] = q[1:]
		w.WriteHeader(q[0].Status)
		_, _ = w.Write([]byte(q[0].Body))
		return
	}

	switch method {
	case "sendMessage":
		if th, ok := params["message_thread_id"].(float64); ok && !f.threads[int(th)] {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: message thread not found"}`))
			return
		}
		f.nextMsg++
		writeOK(w, map[string]any{"message_id": f.nextMsg})
	case "createForumTopic":
		f.nextTh++
		f.threads[f.nextTh] = true
		writeOK(w, map[string]any{"message_thread_id": f.nextTh, "name": params["name"]})
	case "getUpdates":
		off := 0
		if v, ok := params["offset"].(float64); ok {
			off = int(v)
		}
		out := []any{}
		for _, u := range f.updates {
			if u["update_id"].(int) >= off {
				out = append(out, u)
			}
		}
		writeOK(w, out)
	case "editMessageText", "answerCallbackQuery":
		writeOK(w, true)
	case "getMe":
		writeOK(w, map[string]any{"id": 987654, "is_bot": true, "first_name": "Mock", "username": "mock_bot"})
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":404,"description":"Not Found"}`))
	}
}

func writeOK(w http.ResponseWriter, result any) {
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": result})
}
