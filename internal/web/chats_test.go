// Tests de la elección de grupo para el chat del equipo (issue #31): el
// listado de grupos conocidos (filtrado, ordenado y con los asignados
// marcados), el botón "Buscar grupos" (POST /ui/chats/listen) y la
// exclusividad del chat (ErrChatInUse → flash chatinuse).
package web_test

import (
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"atc/internal/web"
)

// stubListener cuenta las llamadas a Listen (interfaz pequeña inyectable).
type stubListener struct {
	calls atomic.Int64
	secs  atomic.Int64
}

func (l *stubListener) Listen(d time.Duration) {
	l.calls.Add(1)
	l.secs.Add(int64(d / time.Second))
}

func withListener(l web.Listener) option { return func(d *web.Deps) { d.Listener = l } }

// seedChats registra chats vistos con last_seen explícito (para el orden).
func seedChats(t *testing.T, e *env, seed []struct {
	id   int64
	name string
	typ  string
	when time.Time
}) {
	t.Helper()
	for _, c := range seed {
		if err := e.st.SeeChatAt(c.id, c.name, c.typ, c.when); err != nil {
			t.Fatal(err)
		}
	}
}

// Solo los grupos (group/supergroup) aparecen, del más reciente al más viejo,
// con los ya asignados marcados con el nombre del equipo; y solo el admin de
// instancia los ve.
func TestUIListaDeGrupos(t *testing.T) {
	e, r := setupRoles(t) // equipo y otro usan el chat -1001234567890
	seedChats(t, e, []struct {
		id   int64
		name string
		typ  string
		when time.Time
	}{
		{-100222, "Canal Secreto", "channel", e.nowT},
		{-100333, "Grupo Viejo", "supergroup", e.nowT.Add(time.Minute)},
		{-1001234567890, "Grupo del Equipo", "supergroup", e.nowT.Add(2 * time.Minute)},
		{444, "Ana Privado", "private", e.nowT.Add(3 * time.Minute)},
		{-100444, "Grupo Nuevo", "group", e.nowT.Add(4 * time.Minute)},
		{555, "<script>alert(1)</script>", "group", e.nowT.Add(5 * time.Minute)},
	})

	// Admin de instancia: en el inicio está el select con los grupos.
	resp := get(t, e, r.instanceAdmin, "/ui/")
	if resp.code != http.StatusOK || !strings.Contains(resp.body, "chat_select") {
		t.Fatalf("home admin = %d: %s", resp.code, resp.body)
	}
	for _, want := range []string{
		"Grupo Nuevo (group)",
		"Grupo del Equipo (supergroup · asignado a Equipo Uno)",
		"Grupo Viejo (supergroup)",
		"&lt;script&gt;alert(1)&lt;/script&gt; (group",
	} {
		if !strings.Contains(resp.body, want) {
			t.Errorf("falta %q en el listado", want)
		}
	}
	for _, no := range []string{"Canal Secreto", "Ana Privado", "<script>"} {
		if strings.Contains(resp.body, no) {
			t.Errorf("apareció %q (no grupo o sin escapar)", no)
		}
	}
	// Del más reciente al más viejo.
	nuevo, delEquipo, viejo := strings.Index(resp.body, "Grupo Nuevo"),
		strings.Index(resp.body, "Grupo del Equipo"), strings.Index(resp.body, "Grupo Viejo")
	if !(nuevo < delEquipo && delEquipo < viejo) {
		t.Errorf("orden incorrecto: nuevo=%d equipo=%d viejo=%d", nuevo, delEquipo, viejo)
	}

	// En la pantalla del equipo, el chat actual va preseleccionado.
	resp = get(t, e, r.instanceAdmin, "/ui/teams/equipo")
	if resp.code != http.StatusOK || !strings.Contains(resp.body, `value="-1001234567890" selected`) {
		t.Fatalf("pantalla de equipo = %d: %s", resp.code, resp.body)
	}

	// El admin de equipo no ve el listado (ni en su equipo ni en el inicio).
	for _, path := range []string{"/ui/", "/ui/teams/equipo"} {
		resp = get(t, e, r.teamAdmin, path)
		if resp.code != http.StatusOK {
			t.Fatalf("GET %s = %d", path, resp.code)
		}
		if strings.Contains(resp.body, "chat_select") || strings.Contains(resp.body, "Grupo Nuevo") {
			t.Errorf("%s muestra la lista de grupos a un admin de equipo", path)
		}
	}
}

// El botón "Buscar grupos" pone al poller a escuchar 30 s y responde
// enseguida; solo el admin de instancia puede usarlo.
func TestUIBuscarGrupos(t *testing.T) {
	l := &stubListener{}
	e, r := setupRoles(t, withListener(l))

	resp := postEnv(t, e, r.instanceAdmin, "/ui/chats/listen", url.Values{}, nil)
	if resp.code != http.StatusSeeOther || !strings.Contains(resp.location(), "ok=listening") {
		t.Fatalf("listen admin = %d %s", resp.code, resp.location())
	}
	if n, d := l.calls.Load(), l.secs.Load(); n != 1 || d != 30 {
		t.Errorf("Listen llamadas=%d dur=%ds, quiero 1 y 30", n, d)
	}

	// Un admin de equipo recibe 403 y el poller no se entera.
	resp = postEnv(t, e, r.teamAdmin, "/ui/chats/listen", url.Values{}, nil)
	if resp.code != http.StatusForbidden || !strings.Contains(resp.body, "No tienes permiso") {
		t.Fatalf("listen admin de equipo = %d: %s", resp.code, resp.body)
	}
	if n := l.calls.Load(); n != 1 {
		t.Errorf("Listen se llamó %d veces tras el 403", n)
	}

	// CSRF: origin ajeno, 403 como en todo POST /ui.
	resp = postEnv(t, e, r.instanceAdmin, "/ui/chats/listen", url.Values{},
		map[string]string{"Origin": "https://malicioso.example"})
	if resp.code != http.StatusForbidden {
		t.Errorf("listen con origin ajeno = %d, quiero 403", resp.code)
	}

	// Sin Listener configurado (poller ausente): best-effort, no rompe.
	e2, r2 := setupRoles(t)
	resp = postEnv(t, e2, r2.instanceAdmin, "/ui/chats/listen", url.Values{}, nil)
	if resp.code != http.StatusSeeOther || !strings.Contains(resp.location(), "ok=listening") {
		t.Fatalf("listen sin poller = %d %s", resp.code, resp.location())
	}
}

// El chat es exclusivo: crear o configurar con el chat de otro equipo da el
// flash chatinuse, y el texto manual gana sobre el select.
func TestUIChatEnUso(t *testing.T) {
	e, r := setupRoles(t) // equipo y otro comparten -1001234567890 (datos previos)

	// Crear con el chat de otro equipo: err=chatinuse.
	resp := postEnv(t, e, r.instanceAdmin, "/ui/teams",
		url.Values{"slug": {"nuevo"}, "name": {"Nuevo"}, "chat_id": {"-1001234567890"}}, nil)
	if resp.code != http.StatusSeeOther || !strings.Contains(resp.location(), "err=chatinuse") {
		t.Fatalf("crear con chat ajeno = %d %s", resp.code, resp.location())
	}
	// Elegir del select un grupo ya asignado: igual (la validación es del
	// servidor, no del formulario).
	resp = postEnv(t, e, r.instanceAdmin, "/ui/teams",
		url.Values{"slug": {"nuevo"}, "name": {"Nuevo"}, "chat_select": {"-1001234567890"}, "chat_id": {""}}, nil)
	if resp.code != http.StatusSeeOther || !strings.Contains(resp.location(), "err=chatinuse") {
		t.Fatalf("crear con select asignado = %d %s", resp.code, resp.location())
	}
	// Si ambos vienen, gana el texto manual: el select trae el chat ocupado y
	// el texto uno libre.
	resp = postEnv(t, e, r.instanceAdmin, "/ui/teams",
		url.Values{"slug": {"nuevo"}, "name": {"Nuevo"}, "chat_select": {"-1001234567890"}, "chat_id": {"-100777"}}, nil)
	if resp.code != http.StatusSeeOther || !strings.Contains(resp.location(), "ok=team_created") {
		t.Fatalf("crear con texto manual = %d %s", resp.code, resp.location())
	}
	if tm, err := e.st.GetTeamBySlug("nuevo"); err != nil || tm.ChatID != "-100777" {
		t.Fatalf("nuevo = %+v, %v", tm, err)
	}

	// Cambiar el chat de "otro" al de "equipo": err=chatinuse.
	resp = postEnv(t, e, r.instanceAdmin, "/ui/teams/otro/settings",
		url.Values{"name": {"Equipo Dos"}, "chat_id": {"-1001234567890"}}, nil)
	if resp.code != http.StatusSeeOther || !strings.Contains(resp.location(), "err=chatinuse") {
		t.Fatalf("settings con chat ajeno = %d %s", resp.code, resp.location())
	}
	// A un chat libre: sí.
	resp = postEnv(t, e, r.instanceAdmin, "/ui/teams/otro/settings",
		url.Values{"name": {"Equipo Dos"}, "chat_id": {"-100888"}}, nil)
	if resp.code != http.StatusSeeOther || !strings.Contains(resp.location(), "ok=team_updated") {
		t.Fatalf("settings a chat libre = %d %s", resp.code, resp.location())
	}
	if tm, err := e.st.GetTeamBySlug("otro"); err != nil || tm.ChatID != "-100888" || tm.Name != "Equipo Dos" {
		t.Fatalf("otro = %+v, %v", tm, err)
	}
}

// El equipo conserva su chat al guardar el formulario de configuración: reponer
// su propio chat no cuenta como "en uso" aunque otro equipo viejo lo compartiera
// antes de que existiera la validación (en el entorno de setupRoles ambos
// equipos arrancan con el mismo chat, así que primero se separan).
func TestUISettingsConservaSuChat(t *testing.T) {
	e, r := setupRoles(t)
	// "otro" toma un chat propio; después "equipo" repone el suyo.
	resp := postEnv(t, e, r.instanceAdmin, "/ui/teams/otro/settings",
		url.Values{"name": {"Equipo Dos"}, "chat_id": {"-100888"}}, nil)
	if resp.code != http.StatusSeeOther || !strings.Contains(resp.location(), "ok=team_updated") {
		t.Fatalf("separar otro = %d %s", resp.code, resp.location())
	}
	resp = postEnv(t, e, r.instanceAdmin, "/ui/teams/equipo/settings",
		url.Values{"name": {"Equipo Uno"}, "chat_id": {"-1001234567890"}}, nil)
	if resp.code != http.StatusSeeOther || !strings.Contains(resp.location(), "ok=team_updated") {
		t.Fatalf("settings propio = %d %s", resp.code, resp.location())
	}
	if tm, err := e.st.GetTeamBySlug("equipo"); err != nil || tm.ChatID != "-1001234567890" {
		t.Fatalf("equipo = %+v, %v", tm, err)
	}
}

// El select solo aparece si hay grupos vistos: sin seen_chats la pantalla no
// rompe y queda el campo manual.
func TestUIListaVacia(t *testing.T) {
	e, r := setupRoles(t)
	resp := get(t, e, r.instanceAdmin, "/ui/")
	if resp.code != http.StatusOK || strings.Contains(resp.body, "chat_select") {
		t.Fatalf("sin grupos vistos el select no debe salir: %d", resp.code)
	}
}
