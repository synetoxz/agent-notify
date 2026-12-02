package web_test

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"atc/internal/ask"
	"atc/internal/httpapi"
	"atc/internal/notify"
	"atc/internal/store"
	"atc/internal/telegram"
	"atc/internal/telegram/telegramtest"
	"atc/internal/web"
)

// t0 es la hora fija de todos los tests (el reloj del servicio es inyectable).
var t0 = time.Unix(1_800_000_000, 0)

type env struct {
	mux  *http.ServeMux
	svc  *web.Service
	st   *store.Store
	fake *telegramtest.Fake
	logs *bytes.Buffer
	nowT time.Time
	team *store.Team
	asks *ask.Service // el servicio de preguntas que usa el backoffice (issue #24)
}

type option func(*web.Deps)

func withPublicURL(u string) option { return func(d *web.Deps) { d.PublicURL = u } }

func newEnv(t *testing.T, opts ...option) *env {
	t.Helper()
	e := &env{nowT: t0}
	e.st, _ = store.Open(filepath.Join(t.TempDir(), "test.db"), "")
	t.Cleanup(func() { e.st.Close() })
	e.fake = telegramtest.New(t)
	tg := telegram.New(e.fake.URL, telegramtest.Token, quiet(t),
		telegram.WithSleep(func(context.Context, time.Duration) error { return nil }))
	svc := notify.NewService(tg, e.st, "-1001234567890", quiet(t))
	e.asks = ask.New(tg, svc, e.st, ask.Config{Allowed: map[int64]bool{1: true}}, quiet(t))
	e.logs = &bytes.Buffer{}
	log := slog.New(slog.NewTextHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	d := web.Deps{Store: e.st, Sender: svc, Bot: tg,
		Admins: map[int64]bool{1: true},
		Ask:    e.asks,
		Now:    func() time.Time { return e.nowT },
		Log:    log}
	for _, o := range opts {
		o(&d)
	}
	e.svc = web.New(d)
	e.mux = http.NewServeMux()
	e.svc.Register(e.mux)
	return e
}

func quiet(t *testing.T) *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func (e *env) setNow(ts time.Time) { e.nowT = ts }

// mkMember crea el equipo (una vez) y un miembro con cuenta de Telegram.
func (e *env) mkMember(t *testing.T, tgID int64, role string) {
	t.Helper()
	if e.team == nil {
		e.team = &store.Team{Slug: "equipo", Name: "Equipo", ChatID: "-1001234567890"}
		if err := e.st.CreateTeam(e.team, e.nowT); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.st.CreateMember(&store.Member{TeamID: e.team.ID, Name: "Ana",
		TelegramUserID: &tgID, Role: role}, e.nowT); err != nil {
		t.Fatal(err)
	}
}

// jar guarda las cookies de un navegador entre peticiones (ignora los valores
// de borrado, MaxAge < 0).
type jar map[string]string

func (j jar) update(rr *httptest.ResponseRecorder) {
	for _, c := range rr.Result().Cookies() {
		if c.MaxAge < 0 {
			delete(j, c.Name)
		} else if c.Value != "" {
			j[c.Name] = c.Value
		}
	}
}

func (j jar) header() string {
	parts := make([]string, 0, len(j))
	for k, v := range j {
		parts = append(parts, k+"="+v)
	}
	return strings.Join(parts, "; ")
}

// do lanza una petición contra el mux. Para POST pone por defecto un Origin
// del mismo host (el navegador normal); se puede anular con hdr.
func (e *env) do(t *testing.T, method, target string, j jar, form url.Values, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := e.newReq(t, method, target, form, hdr)
	if j != nil && len(j) > 0 {
		req.Header.Set("Cookie", j.header())
	}
	rr := e.send(req)
	if j != nil {
		j.update(rr)
	}
	return rr
}

// doIP igual que do, pero fijando la IP de conexión (para los límites por IP).
func (e *env) doIP(t *testing.T, ip, method, target string, j jar, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	req := e.newReq(t, method, target, form, nil)
	req.RemoteAddr = ip + ":4444"
	if j != nil && len(j) > 0 {
		req.Header.Set("Cookie", j.header())
	}
	rr := e.send(req)
	if j != nil {
		j.update(rr)
	}
	return rr
}

func (e *env) newReq(t *testing.T, method, target string, form url.Values, hdr map[string]string) *http.Request {
	t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, target, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if method != http.MethodGet && method != http.MethodHead {
		if _, ok := hdr["Origin"]; !ok {
			if _, ok := hdr["Referer"]; !ok {
				req.Header.Set("Origin", "http://example.com")
			}
		}
	}
	for k, v := range hdr {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	return req
}

func (e *env) send(req *http.Request) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	e.mux.ServeHTTP(rr, req)
	e.svc.Wait() // el código se manda en segundo plano
	return rr
}

var codeRe = regexp.MustCompile(`es (\d{6})\.`)

// requestCode hace POST /ui/login y regresa la pantalla y el código que salió
// por sendMessage (leído del mock, nunca de los logs).
func (e *env) requestCode(t *testing.T, j jar, user string) (string, string) {
	t.Helper()
	rr := e.do(t, http.MethodPost, "/ui/login", j, url.Values{"user": {user}}, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("POST /ui/login = %d", rr.Code)
	}
	for _, c := range e.fake.Calls("sendMessage") {
		if m := codeRe.FindStringSubmatch(c.Params["text"].(string)); m != nil {
			return rr.Body.String(), m[1]
		}
	}
	return rr.Body.String(), ""
}

func (e *env) submitCode(t *testing.T, j jar, code string) *httptest.ResponseRecorder {
	t.Helper()
	return e.do(t, http.MethodPost, "/ui/login/code", j, url.Values{"code": {code}}, nil)
}

func sessionOf(rr *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range rr.Result().Cookies() {
		if c.Name == "atc_session" {
			return c
		}
	}
	return nil
}

// ---------- tests ----------

func TestLoginCompleto(t *testing.T) {
	e := newEnv(t)
	tg := int64(42)
	e.mkMember(t, tg, store.RoleAprobador)
	if err := e.st.SeeUser(tg, "Ana Pérez", "anaperez"); err != nil {
		t.Fatal(err)
	}

	j := jar{}
	body, code := e.requestCode(t, j, "@AnaPerez") // case-insensitive
	if code == "" {
		t.Fatal("no salió el código por sendMessage")
	}
	if !strings.Contains(body, "Revisa tu Telegram") || !strings.Contains(body, "código") {
		t.Errorf("pantalla inesperada: %s", body)
	}
	// El mensaje fue al privado del usuario y nunca quedó en los logs.
	calls := e.fake.Calls("sendMessage")
	if len(calls) != 1 || calls[0].Params["chat_id"].(string) != "42" {
		t.Fatalf("calls=%+v", calls)
	}
	if strings.Contains(e.logs.String(), code) {
		t.Fatal("el código se filtró a los logs")
	}
	// Cookie atc_login con sus flags.
	if c := rrCookie(t, e, "POST /ui/login", j, url.Values{"user": {""}}); c == nil {
		t.Fatal("falta atc_login")
	}

	rr := e.submitCode(t, j, code)
	if rr.Code != http.StatusSeeOther || rr.Header().Get("Location") != "/ui/" {
		t.Fatalf("POST código = %d %s", rr.Code, rr.Header().Get("Location"))
	}
	sess := sessionOf(rr)
	if sess == nil || !sess.HttpOnly || sess.SameSite != http.SameSiteStrictMode ||
		sess.Path != "/" || sess.MaxAge != int((7*24*time.Hour).Seconds()) || sess.Secure {
		t.Fatalf("cookie de sesión: %+v", sess)
	}

	rr = e.do(t, http.MethodGet, "/ui/", j, nil, nil)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "Hola, Ana Pérez") {
		t.Fatalf("GET /ui/ = %d: %s", rr.Code, rr.Body.String())
	}
	if strings.Contains(e.logs.String(), sess.Value) {
		t.Fatal("el token de sesión se filtró a los logs")
	}
	// Auditoría login.ok con actor web:<id>.
	entries, err := e.st.ListAudit(store.AuditFilter{Action: "login.ok"})
	if err != nil || len(entries) != 1 || entries[0].Actor != "web:42" {
		t.Fatalf("auditoría = %v, %v", entries, err)
	}
}

// rrCookie re-lanza un POST /ui/login para inspeccionar la cookie atc_login.
func rrCookie(t *testing.T, e *env, _ string, _ jar, form url.Values) *http.Cookie {
	t.Helper()
	rr := e.do(t, http.MethodPost, "/ui/login", nil, form, nil)
	for _, c := range rr.Result().Cookies() {
		if c.Name == "atc_login" {
			if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" ||
				c.MaxAge != int((10*time.Minute).Seconds()) || c.Secure {
				t.Fatalf("flags de atc_login: %+v", c)
			}
			return c
		}
	}
	return nil
}

func TestCodigoDeOtroNavegadorNoSirve(t *testing.T) {
	e := newEnv(t)
	tg := int64(42)
	e.mkMember(t, tg, store.RoleAprobador)
	if err := e.st.SeeUser(tg, "Ana", "ana"); err != nil {
		t.Fatal(err)
	}

	a, b := jar{}, jar{}
	_, codeA := e.requestCode(t, a, "42")
	if codeA == "" {
		t.Fatal("sin código")
	}
	// El navegador B pide el mismo usuario: el límite de la base le da la
	// pantalla normal (el código de A sigue siendo el único vivo).
	rr := e.do(t, http.MethodPost, "/ui/login", b, url.Values{"user": {"42"}}, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("POST B = %d", rr.Code)
	}
	// B intenta el código de A: rechazo genérico y sin sesión.
	rr = e.submitCode(t, b, codeA)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "Código incorrecto o vencido") {
		t.Fatalf("código ajeno = %d: %s", rr.Code, rr.Body.String())
	}
	if sessionOf(rr) != nil {
		t.Fatal("no debe crearse sesión con el código de otro navegador")
	}
	// A sí entra con su código.
	if rr := e.submitCode(t, a, codeA); rr.Code != http.StatusSeeOther {
		t.Fatalf("A con su código = %d", rr.Code)
	}
}

func TestCodigoVencidoYQuemado(t *testing.T) {
	e := newEnv(t)
	tg := int64(42)
	e.mkMember(t, tg, store.RoleAprobador)
	j := jar{}
	_, code := e.requestCode(t, j, "42")

	e.setNow(t0.Add(6 * time.Minute))
	if rr := e.submitCode(t, j, code); !strings.Contains(rr.Body.String(), "Código incorrecto o vencido") {
		t.Fatalf("vencido: %s", rr.Body.String())
	}

	// Nuevo código (ya pasó más de un minuto del límite de la base).
	e.setNow(t0.Add(7 * time.Minute))
	_, code = e.requestCode(t, j, "42")
	if code == "" {
		t.Fatal("sin código nuevo")
	}
	// Cinco intentos mal queman el código; el correcto ya no sirve.
	for i := 1; i <= 5; i++ {
		if rr := e.submitCode(t, j, "000000"); rr.Code != http.StatusOK {
			t.Fatalf("intento %d = %d", i, rr.Code)
		}
	}
	if rr := e.submitCode(t, j, code); !strings.Contains(rr.Body.String(), "Código incorrecto o vencido") {
		t.Fatalf("quemado: %s", rr.Body.String())
	}
	if sessionOf(e.submitCode(t, j, code)) != nil {
		t.Fatal("el código quemado no debe crear sesión")
	}
}

// La respuesta de POST /ui/login es idéntica (status, cuerpo y cookies salvo
// el valor aleatorio del nonce) para usuario con acceso, inexistente o con el
// límite de la base activo.
func TestRespuestaIdentica(t *testing.T) {
	e := newEnv(t)
	tg := int64(42)
	e.mkMember(t, tg, store.RoleAprobador)
	if err := e.st.SeeUser(tg, "Ana", "ana"); err != nil {
		t.Fatal(err)
	}
	user := e.do(t, http.MethodPost, "/ui/login", jar{}, url.Values{"user": {"ana"}}, nil)
	ghost := e.do(t, http.MethodPost, "/ui/login", jar{}, url.Values{"user": {"nadie"}}, nil)
	limit := e.do(t, http.MethodPost, "/ui/login", jar{}, url.Values{"user": {"ana"}}, nil)

	for name, rr := range map[string]*httptest.ResponseRecorder{"inexistente": ghost, "rate-limit": limit} {
		if rr.Code != user.Code {
			t.Errorf("%s: status %d != %d", name, rr.Code, user.Code)
		}
		if rr.Body.String() != user.Body.String() {
			t.Errorf("%s: cuerpo distinto\n%s\n---\n%s", name, user.Body.String(), rr.Body.String())
		}
		if !sameCookieFlags(rr.Result().Cookies(), user.Result().Cookies()) {
			t.Errorf("%s: cookies distintas", name)
		}
	}
}

// sameCookieFlags compara cookies por nombre y flags, ignorando el valor.
func sameCookieFlags(a, b []*http.Cookie) bool {
	f := func(cs []*http.Cookie) map[string]string {
		out := map[string]string{}
		for _, c := range cs {
			out[c.Name] = strconv.Itoa(c.MaxAge) + "/" +
				strconv.FormatBool(c.HttpOnly) + "/" +
				strconv.Itoa(int(c.SameSite)) + "/" + c.Path + "/" +
				strconv.FormatBool(c.Secure)
		}
		return out
	}
	if len(a) != len(b) {
		return false
	}
	fa, fb := f(a), f(b)
	for k, v := range fa {
		if fb[k] != v {
			return false
		}
	}
	return true
}

func Test403DelBotAlMandarElCodigo(t *testing.T) {
	e := newEnv(t)
	tg := int64(42)
	e.mkMember(t, tg, store.RoleAprobador)
	// Pantalla de referencia (feliz): primero sin fallo… no, la referencia
	// debe salir del mismo flujo; usamos otro usuario real para comparar.
	e.mkMember(t, 43, store.RoleObservador)
	if err := e.st.SeeUser(43, "Beto", "beto"); err != nil {
		t.Fatal(err)
	}
	okBody, _ := e.requestCode(t, jar{}, "43") // rate limit por usuario: cada uno pide una vez

	e.fake.Enqueue("sendMessage", telegramtest.Reply{Status: 403,
		Body: `{"ok":false,"error_code":403,"description":"Forbidden: bot was blocked by the user"}`})
	j := jar{}
	rr := e.do(t, http.MethodPost, "/ui/login", j, url.Values{"user": {"42"}}, nil)
	if rr.Code != http.StatusOK || rr.Body.String() != okBody {
		t.Fatalf("respuesta con 403 distinta a la normal: %d\n%s", rr.Code, rr.Body.String())
	}
	// La pantalla dice en general cómo habilitar el privado (con @bot del mock).
	if !strings.Contains(rr.Body.String(), "mock_bot") {
		t.Errorf("falta la ayuda con @bot: %s", rr.Body.String())
	}
	if !strings.Contains(e.logs.String(), "no salió") {
		t.Errorf("el log no distingue el fallo de envío: %s", e.logs.String())
	}
	if code := codeRe.FindString(rr.Body.String()); code != "" {
		t.Errorf("el código apareció en la pantalla: %s", code)
	}
}

func TestCSRF(t *testing.T) {
	e := newEnv(t)
	tg := int64(42)
	e.mkMember(t, tg, store.RoleAprobador)

	// Origin ajeno: 403.
	rr := e.do(t, http.MethodPost, "/ui/login", jar{}, url.Values{"user": {"42"}},
		map[string]string{"Origin": "https://malicioso.example"})
	if rr.Code != http.StatusForbidden {
		t.Fatalf("origin ajeno = %d", rr.Code)
	}
	// Sin Origin ni Referer: 403.
	rr = e.do(t, http.MethodPost, "/ui/login", jar{}, url.Values{"user": {"42"}},
		map[string]string{"Origin": ""})
	if rr.Code != http.StatusForbidden {
		t.Fatalf("sin origin = %d", rr.Code)
	}
	// Con solo Referer del mismo host: pasa.
	rr = e.do(t, http.MethodPost, "/ui/login", jar{}, url.Values{"user": {"42"}},
		map[string]string{"Origin": "", "Referer": "http://example.com/ui/login"})
	if rr.Code != http.StatusOK {
		t.Fatalf("referer propio = %d", rr.Code)
	}
	// Origin con el host de ATC_PUBLIC_URL también pasa (otra instancia).
	e2 := newEnv(t, withPublicURL("https://atc.example.com"))
	e2.mkMember(t, tg, store.RoleAprobador)
	rr = e2.do(t, http.MethodPost, "/ui/login", jar{}, url.Values{"user": {"42"}},
		map[string]string{"Origin": "https://atc.example.com"})
	if rr.Code != http.StatusOK {
		t.Fatalf("origin de PublicURL = %d", rr.Code)
	}
	// …pero el mismo host con scheme distinto no.
	rr = e2.do(t, http.MethodPost, "/ui/login", jar{}, url.Values{"user": {"42"}},
		map[string]string{"Origin": "http://atc.example.com"})
	if rr.Code != http.StatusForbidden {
		t.Fatalf("origin con scheme distinto = %d", rr.Code)
	}
}

func TestLimitesPorIP(t *testing.T) {
	e := newEnv(t)
	// 10 pedidos de código pasan; el 11 da 429.
	for i := 0; i < 10; i++ {
		if rr := e.doIP(t, "203.0.113.7", http.MethodPost, "/ui/login", jar{}, url.Values{"user": {"nadie"}}); rr.Code != http.StatusOK {
			t.Fatalf("pedido %d = %d", i+1, rr.Code)
		}
	}
	rr := e.doIP(t, "203.0.113.7", http.MethodPost, "/ui/login", jar{}, url.Values{"user": {"nadie"}})
	if rr.Code != http.StatusTooManyRequests || !strings.Contains(rr.Body.String(), "Demasiadas solicitudes") {
		t.Fatalf("11.º pedido = %d: %s", rr.Code, rr.Body.String())
	}
	// Otra IP no hereda el límite.
	if rr := e.doIP(t, "203.0.113.8", http.MethodPost, "/ui/login", jar{}, url.Values{"user": {"nadie"}}); rr.Code != http.StatusOK {
		t.Fatalf("otra IP = %d", rr.Code)
	}

	// 20 intentos de código pasan (con error de código); el 21 da 429.
	e2 := newEnv(t)
	j := jar{}
	if _, code := e2.requestCode(t, j, "nadie"); code != "" {
		t.Fatal("nadie no debe recibir código")
	}
	for i := 0; i < 20; i++ {
		if rr := e2.doIP(t, "203.0.113.7", http.MethodPost, "/ui/login/code", j, url.Values{"code": {"000000"}}); rr.Code != http.StatusOK {
			t.Fatalf("intento %d = %d", i+1, rr.Code)
		}
	}
	rr = e2.doIP(t, "203.0.113.7", http.MethodPost, "/ui/login/code", j, url.Values{"code": {"000000"}})
	if rr.Code != http.StatusTooManyRequests || !strings.Contains(rr.Body.String(), "Demasiados intentos") {
		t.Fatalf("21.º intento = %d: %s", rr.Code, rr.Body.String())
	}
}

func TestSesionRevocadaOVencida(t *testing.T) {
	e := newEnv(t)
	tg := int64(42)
	e.mkMember(t, tg, store.RoleAprobador)
	j := jar{}
	_, code := e.requestCode(t, j, "42")
	if rr := e.submitCode(t, j, code); rr.Code != http.StatusSeeOther {
		t.Fatal(rr.Code)
	}
	if rr := e.do(t, http.MethodGet, "/ui/", j, nil, nil); rr.Code != http.StatusOK {
		t.Fatalf("GET /ui/ = %d", rr.Code)
	}

	// Revocada: el siguiente request manda al login.
	sessions, err := e.st.ListWebSessions(tg)
	if err != nil || len(sessions) != 1 {
		t.Fatalf("sesiones = %v, %v", sessions, err)
	}
	if err := e.st.RevokeWebSession(sessions[0].ID, e.nowT); err != nil {
		t.Fatal(err)
	}
	if rr := e.do(t, http.MethodGet, "/ui/", j, nil, nil); rr.Code != http.StatusSeeOther ||
		rr.Header().Get("Location") != "/ui/login" {
		t.Fatalf("revocada = %d %s", rr.Code, rr.Header().Get("Location"))
	}

	// Vencida por inactividad (12 h): también al login.
	e2 := newEnv(t)
	e2.mkMember(t, tg, store.RoleAprobador)
	j2 := jar{}
	_, code = e2.requestCode(t, j2, "42")
	if rr := e2.submitCode(t, j2, code); rr.Code != http.StatusSeeOther {
		t.Fatal(rr.Code)
	}
	e2.setNow(t0.Add(13 * time.Hour))
	if rr := e2.do(t, http.MethodGet, "/ui/", j2, nil, nil); rr.Code != http.StatusSeeOther {
		t.Fatalf("vencida = %d", rr.Code)
	}
	// Vencida por edad (7 días).
	e3 := newEnv(t)
	e3.mkMember(t, tg, store.RoleAprobador)
	j3 := jar{}
	_, code = e3.requestCode(t, j3, "42")
	if rr := e3.submitCode(t, j3, code); rr.Code != http.StatusSeeOther {
		t.Fatal(rr.Code)
	}
	e3.setNow(t0.Add(8 * 24 * time.Hour))
	if rr := e3.do(t, http.MethodGet, "/ui/", j3, nil, nil); rr.Code != http.StatusSeeOther {
		t.Fatalf("vencida por edad = %d", rr.Code)
	}
}

func TestLogout(t *testing.T) {
	e := newEnv(t)
	tg := int64(42)
	e.mkMember(t, tg, store.RoleAprobador)
	j := jar{}
	_, code := e.requestCode(t, j, "42")
	e.submitCode(t, j, code)

	rr := e.do(t, http.MethodPost, "/ui/logout", j, nil, nil)
	if rr.Code != http.StatusSeeOther || rr.Header().Get("Location") != "/ui/login" {
		t.Fatalf("logout = %d %s", rr.Code, rr.Header().Get("Location"))
	}
	if _, ok := j["atc_session"]; ok {
		t.Fatal("la cookie de sesión no se borró")
	}
	if rr := e.do(t, http.MethodGet, "/ui/", j, nil, nil); rr.Code != http.StatusSeeOther {
		t.Fatalf("tras logout = %d", rr.Code)
	}
	// La sesión quedó revocada en la base (no reutilizable).
	sessions, _ := e.st.ListWebSessions(tg)
	if len(sessions) != 1 || sessions[0].RevokedAt == nil {
		t.Fatalf("sesión tras logout = %+v", sessions)
	}
}

// La sesión web no autentica el API (ni el bearer autentica /ui).
func TestSeparacionSesionYBearer(t *testing.T) {
	e := newEnv(t)
	tg := int64(42)
	e.mkMember(t, tg, store.RoleAprobador)
	j := jar{}
	_, code := e.requestCode(t, j, "42")
	e.submitCode(t, j, code)

	const apiToken = "token-de-admin-de-mas-de-32-caracteres"
	tgClient := telegram.New(e.fake.URL, telegramtest.Token, quiet(t),
		telegram.WithSleep(func(context.Context, time.Duration) error { return nil }))
	svc := notify.NewService(tgClient, e.st, "-1001234567890", quiet(t))
	api := httpapi.New(httpapi.Deps{Notify: svc, APIToken: apiToken, Store: e.st, Web: e.svc, Log: quiet(t)})

	// Cookie de sesión sin bearer en /v1/admin: 401.
	req := httptest.NewRequest(http.MethodGet, "/v1/admin/teams", nil)
	req.Header.Set("Cookie", j.header())
	rr := httptest.NewRecorder()
	api.ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("/v1/admin con cookie = %d, quiero 401", rr.Code)
	}
	// Con bearer: sí entra (el cookie sobra).
	req = httptest.NewRequest(http.MethodGet, "/v1/admin/teams", nil)
	req.Header.Set("Cookie", j.header())
	req.Header.Set("Authorization", "Bearer "+apiToken)
	rr = httptest.NewRecorder()
	api.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("/v1/admin con bearer = %d", rr.Code)
	}
	// Bearer en /ui sin cookie: al login.
	req = httptest.NewRequest(http.MethodGet, "/ui/", nil)
	req.Header.Set("Authorization", "Bearer "+apiToken)
	rr = httptest.NewRecorder()
	api.ServeHTTP(rr, req)
	if rr.Code != http.StatusSeeOther || rr.Header().Get("Location") != "/ui/login" {
		t.Fatalf("/ui con bearer = %d %s", rr.Code, rr.Header().Get("Location"))
	}
}

// Quitar al miembro le quita el acceso reflejado en el siguiente request.
func TestQuitarMiembroQuitaAcceso(t *testing.T) {
	e := newEnv(t)
	tg := int64(42)
	e.mkMember(t, tg, store.RoleAprobador)
	j := jar{}
	_, code := e.requestCode(t, j, "42")
	e.submitCode(t, j, code)

	rr := e.do(t, http.MethodGet, "/ui/", j, nil, nil)
	if !strings.Contains(rr.Body.String(), "aprobador") {
		t.Fatalf("falta el rol: %s", rr.Body.String())
	}
	members, err := e.st.ListMembers(e.team.ID)
	if err != nil || len(members) != 1 {
		t.Fatalf("miembros = %v, %v", members, err)
	}
	if err := e.st.DeleteMember(members[0].ID); err != nil {
		t.Fatal(err)
	}
	rr = e.do(t, http.MethodGet, "/ui/", j, nil, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /ui/ = %d", rr.Code)
	}
	if strings.Contains(rr.Body.String(), "aprobador") ||
		!strings.Contains(rr.Body.String(), "No tienes equipos asignados") {
		t.Fatalf("el rol sigue visible tras quitar al miembro: %s", rr.Body.String())
	}
}

func TestLoginAdminDeInstancia(t *testing.T) {
	e := newEnv(t) // el admin 1 está en Deps.Admins
	j := jar{}
	_, code := e.requestCode(t, j, "1")
	if code == "" {
		t.Fatal("el admin de instancia no recibió código")
	}
	if rr := e.submitCode(t, j, code); rr.Code != http.StatusSeeOther {
		t.Fatalf("login admin = %d", rr.Code)
	}
	rr := e.do(t, http.MethodGet, "/ui/", j, nil, nil)
	if !strings.Contains(rr.Body.String(), "administrador de esta instancia") {
		t.Fatalf("falta el aviso de admin: %s", rr.Body.String())
	}
}

func TestGETLoginYAssets(t *testing.T) {
	e := newEnv(t)
	rr := e.do(t, http.MethodGet, "/ui/login", nil, nil, nil)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "@usuario de Telegram") {
		t.Fatalf("GET /ui/login = %d: %s", rr.Code, rr.Body.String())
	}
	rr = e.do(t, http.MethodGet, "/ui/assets/style.css", nil, nil, nil)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Header().Get("Content-Type"), "text/css") {
		t.Fatalf("css = %d %s", rr.Code, rr.Header().Get("Content-Type"))
	}
	// Cabeceras de seguridad en /ui.
	for _, h := range []string{"Content-Security-Policy", "X-Content-Type-Options", "Referrer-Policy", "Cache-Control"} {
		if rr.Header().Get(h) == "" {
			t.Errorf("falta cabecera %s", h)
		}
	}
	// Sin sesión, /ui/ manda al login.
	rr = e.do(t, http.MethodGet, "/ui/", nil, nil, nil)
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("GET /ui/ sin sesión = %d", rr.Code)
	}
}

func TestAuditoriaLoginFail(t *testing.T) {
	e := newEnv(t)
	e.mkMember(t, 42, store.RoleAprobador)
	j := jar{}
	e.requestCode(t, j, "42")
	e.submitCode(t, j, "111111")
	entries, err := e.st.ListAudit(store.AuditFilter{Action: "login.fail"})
	if err != nil || len(entries) != 1 {
		t.Fatalf("auditoría = %v, %v", entries, err)
	}
	if strings.Contains(entries[0].Detail, "111111") {
		t.Errorf("el código quedó en la auditoría: %s", entries[0].Detail)
	}
	if !strings.Contains(entries[0].Detail, "incorrecto") {
		t.Errorf("falta el motivo: %s", entries[0].Detail)
	}
}

func TestSecureCookieConPublicURL(t *testing.T) {
	e := newEnv(t, withPublicURL("https://atc.example.com"))
	e.mkMember(t, 42, store.RoleAprobador)
	j := jar{}
	_, code := e.requestCode(t, j, "42")
	rr := e.submitCode(t, j, code)
	if c := sessionOf(rr); c == nil || !c.Secure {
		t.Fatalf("cookie sin Secure: %+v", sessionOf(rr))
	}
}

func TestCleanupLimitadores(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 10; i++ {
		e.do(t, http.MethodPost, "/ui/login", jar{}, url.Values{"user": {"nadie"}}, nil)
	}
	e.setNow(t0.Add(2 * time.Hour))
	e.svc.Cleanup() // no debe entrar en pánico ni borrar más de lo viejo
	rr := e.do(t, http.MethodPost, "/ui/login", jar{}, url.Values{"user": {"nadie"}}, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("tras cleanup = %d", rr.Code)
	}
}

// El código del mensaje privado llega con el texto acordado y parse_mode HTML.
func TestMensajeDelCodigo(t *testing.T) {
	e := newEnv(t)
	e.mkMember(t, 42, store.RoleAprobador)
	if _, code := e.requestCode(t, jar{}, "42"); code == "" {
		t.Fatal("sin código")
	}
	calls := e.fake.Calls("sendMessage")
	if len(calls) != 1 {
		t.Fatalf("calls=%d", len(calls))
	}
	text, _ := calls[0].Params["text"].(string)
	if !strings.HasPrefix(text, "Tu código para entrar a ATC es ") ||
		!strings.Contains(text, "Vence en 5 minutos. Si no lo pediste, ignóralo.") {
		t.Errorf("texto inesperado: %q", text)
	}
	if calls[0].Params["parse_mode"] != "HTML" {
		t.Errorf("parse_mode = %v", calls[0].Params["parse_mode"])
	}
}

// Reenviar el formulario conserva el nonce: el código que ya llegó sigue
// sirviendo aunque el segundo pedido caiga en el límite de un minuto.
func TestLoginResubmitKeepsNonce(t *testing.T) {
	e := newEnv(t)
	e.mkMember(t, 42, store.RoleAprobador)
	j := jar{}
	_, code := e.requestCode(t, j, "42")
	if code == "" {
		t.Fatal("no salió el código")
	}
	first := j["atc_login"]
	e.do(t, http.MethodPost, "/ui/login", j, url.Values{"user": {"42"}}, nil)
	if j["atc_login"] != first {
		t.Fatal("el reenvío cambió el nonce")
	}
	if rr := e.submitCode(t, j, code); sessionOf(rr) == nil {
		t.Fatalf("el código del primer pedido no sirvió tras reenviar: %d", rr.Code)
	}
}

// Un nonce con forma inválida en la cookie no se reusa.
func TestLoginIgnoresForgedNonce(t *testing.T) {
	e := newEnv(t)
	j := jar{"atc_login": "x"}
	e.do(t, http.MethodPost, "/ui/login", j, url.Values{"user": {"42"}}, nil)
	if j["atc_login"] == "x" || len(j["atc_login"]) != 43 {
		t.Errorf("nonce = %q, quiero uno nuevo de 43 caracteres", j["atc_login"])
	}
}

// La pantalla de login y la de "revisa tu Telegram" muestran siempre cómo
// abrir el bot: sin eso el código no puede llegar y no hay otra pista.
func TestLoginMuestraComoAbrirElBot(t *testing.T) {
	e := newEnv(t)
	rr := e.do(t, http.MethodGet, "/ui/login", jar{}, nil, nil)
	if !strings.Contains(rr.Body.String(), "Iniciar") {
		t.Errorf("login sin la pista de Iniciar: %s", rr.Body.String())
	}
	rr = e.do(t, http.MethodPost, "/ui/login", jar{}, url.Values{"user": {"999"}}, nil)
	if !strings.Contains(rr.Body.String(), "¿No te llegó?") || !strings.Contains(rr.Body.String(), "Iniciar") {
		t.Errorf("pantalla de código sin la pista: %s", rr.Body.String())
	}
}
