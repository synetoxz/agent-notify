// Tests de las pantallas de preguntas (issue #24): responder desde la web
// edita el mensaje de Telegram, la carrera web vs Telegram tiene un solo
// ganador, la visibilidad por equipo (404 ajeno, 403 observador), las
// preguntas cerradas no se responden y la lista con filtros y paginación.
package web_test

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"atc/internal/ask"
	"atc/internal/store"
	"atc/internal/telegram"
)

// askIn publica una pregunta en el equipo dado (el chat sale del equipo).
func askIn(t *testing.T, e *env, team *store.Team, question string, opts []string) *store.Question {
	t.Helper()
	q, err := e.asks.Ask(context.Background(), "test", ask.Request{
		Question: question, Options: opts, TeamID: team.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	return q
}

// tgClick arma el update de Telegram de un clic en la opción idx.
func tgClick(q *store.Question, tgID int64, idx int) telegram.Update {
	return telegram.Update{CallbackQuery: &telegram.CallbackQuery{
		ID: "cb1", From: telegram.User{ID: tgID, FirstName: "Apro"}, Data: "q:" + q.ID + ":" + strconv.Itoa(idx),
		Message: &telegram.Message{MessageID: q.MessageID, Chat: &telegram.Chat{ID: -1001234567890}},
	}}
}

// questionTeam publica una pregunta en un equipo nuevo con un aprobador.
func questionTeam(t *testing.T, e *env, slug string, tgID int64) (*store.Team, *store.Question) {
	t.Helper()
	team := mkTeam(t, e, slug, "Equipo "+slug)
	addMemberTo(t, e, team, tgID, "Apro", store.RoleAprobador)
	return team, askIn(t, e, team, "¿Despliego?", []string{"Sí", "No"})
}

// Responder por la web: 303 con flash, el mensaje de Telegram se edita igual
// que cuando se responde allá, la vista muestra quién/cuándo/vía, la
// auditoría no guarda el texto, y el segundo clic ve el conflicto.
func TestWebResponderDesdeLaWeb(t *testing.T) {
	e := newEnv(t)
	team, q := questionTeam(t, e, "equipo", 20)
	j := loginAs(t, e, 20)

	resp := postEnv(t, e, j, "/ui/questions/"+q.ID+"/answer", url.Values{"option": {"1"}}, nil)
	if resp.code != http.StatusSeeOther ||
		resp.location() != "/ui/questions/"+q.ID+"?ok=answer_sent" {
		t.Fatalf("responder = %d %s", resp.code, resp.location())
	}

	// El mensaje de Telegram se editó: mismo camino que una respuesta allá.
	edits := e.fake.Calls("editMessageText")
	if len(edits) != 1 || !strings.Contains(edits[0].Params["text"].(string), "✅ <b>Respuesta:</b> No") {
		t.Fatalf("edits=%v", edits)
	}
	if _, has := edits[0].Params["reply_markup"]; has {
		t.Fatal("el edit debe quitar los botones")
	}

	// El detalle muestra la respuesta, quién, cuándo y desde dónde.
	resp = get(t, e, j, "/ui/questions/"+q.ID)
	if resp.code != http.StatusOK ||
		!strings.Contains(resp.body, "Respuesta:</b> No") ||
		!strings.Contains(resp.body, "usuario 20") ||
		!strings.Contains(resp.body, "vía web") ||
		!strings.Contains(resp.body, "respondida") {
		t.Fatalf("detalle = %d: %s", resp.code, resp.body)
	}
	if strings.Contains(resp.body, "Enviar respuesta") {
		t.Fatal("la pregunta respondida no debe mostrar el formulario")
	}

	// Auditoría question.answer con actor web:<id> y via web, sin el texto.
	entries, err := e.st.ListAudit(store.AuditFilter{Action: "question.answer"})
	if err != nil || len(entries) != 1 || entries[0].Actor != "web:20" ||
		entries[0].TeamID != team.ID || entries[0].Target != q.ID {
		t.Fatalf("auditoría = %v, %v", entries, err)
	}
	if !strings.Contains(entries[0].Detail, `"via":"web"`) || strings.Contains(entries[0].Detail, "No") {
		t.Fatalf("detail = %s", entries[0].Detail)
	}

	// Doble clic: gana la primera; la web muestra el conflicto.
	resp = postEnv(t, e, j, "/ui/questions/"+q.ID+"/answer", url.Values{"option": {"0"}}, nil)
	if resp.code != http.StatusSeeOther || !strings.Contains(resp.location(), "err=not_pending") {
		t.Fatalf("doble POST = %d %s", resp.code, resp.location())
	}
	if got, _ := e.st.GetQuestion(q.ID); got.AnswerIndex == nil || *got.AnswerIndex != 1 ||
		len(e.fake.Calls("editMessageText")) != 1 {
		t.Fatal("el segundo POST cambió la respuesta")
	}
}

// Carrera web vs callback de Telegram: la transición pending→answered es
// atómica en el store, así que solo una respuesta gana y solo hay un edit
// final, coherente con la respuesta guardada.
func TestWebCarreraWebVsTelegram(t *testing.T) {
	e := newEnv(t)
	_, q := questionTeam(t, e, "equipo", 20)
	j := loginAs(t, e, 20)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		postEnv(t, e, j, "/ui/questions/"+q.ID+"/answer", url.Values{"option": {"1"}}, nil)
	}()
	go func() {
		defer wg.Done()
		e.asks.HandleUpdate(context.Background(), tgClick(q, 20, 0))
	}()
	wg.Wait()

	got, err := e.st.GetQuestion(q.ID)
	if err != nil || got.Status != store.StatusAnswered || got.AnswerIndex == nil {
		t.Fatalf("pregunta tras la carrera = %+v, %v", got, err)
	}
	winner := *got.AnswerIndex
	edits := e.fake.Calls("editMessageText")
	if len(edits) != 1 {
		t.Fatalf("edits=%d", len(edits))
	}
	want := map[int]string{0: "✅ <b>Respuesta:</b> Sí", 1: "✅ <b>Respuesta:</b> No"}[winner]
	if !strings.Contains(edits[0].Params["text"].(string), want) {
		t.Fatalf("edit=%q, ganó la opción %d", edits[0].Params["text"], winner)
	}
	// Exactamente una respuesta auditada.
	entries, _ := e.st.ListAudit(store.AuditFilter{Action: "question.answer"})
	if len(entries) != 1 || (entries[0].Actor != "web:20" && entries[0].Actor != "telegram:20") {
		t.Fatalf("auditoría = %v", entries)
	}
}

// Un usuario de otro equipo no ve ni responde las preguntas ajenas: 404, no
// 403 (no delata que existe). En la lista general tampoco aparecen.
func TestWebPreguntasOtroEquipo404(t *testing.T) {
	e := newEnv(t)
	_, qa := questionTeam(t, e, "equipo", 20)
	otro := mkTeam(t, e, "otro", "Otro")
	addMemberTo(t, e, otro, 40, "De Otro", store.RoleObservador)
	fj := loginAs(t, e, 40)

	if resp := get(t, e, fj, "/ui/questions/"+qa.ID); resp.code != http.StatusNotFound {
		t.Fatalf("GET detalle ajeno = %d, quiero 404", resp.code)
	}
	if resp := postEnv(t, e, fj, "/ui/questions/"+qa.ID+"/answer", url.Values{"option": {"0"}}, nil); resp.code != http.StatusNotFound {
		t.Fatalf("POST respuesta ajena = %d, quiero 404", resp.code)
	}
	if resp := get(t, e, fj, "/ui/questions?team=equipo"); resp.code != http.StatusNotFound {
		t.Fatalf("GET lista con equipo ajeno = %d, quiero 404", resp.code)
	}
	resp := get(t, e, fj, "/ui/questions")
	if resp.code != http.StatusOK || strings.Contains(resp.body, qa.ID) {
		t.Fatalf("la lista muestra preguntas ajenas: %d: %s", resp.code, resp.body)
	}
	// El dueño sí la ve.
	aj := loginAs(t, e, 20)
	resp = get(t, e, aj, "/ui/questions/"+qa.ID)
	if resp.code != http.StatusOK || !strings.Contains(resp.body, "¿Despliego?") {
		t.Fatalf("GET detalle propio = %d: %s", resp.code, resp.body)
	}
}

// El observador ve, pero no responde: sin formulario y 403 en el POST.
func TestWebObservador403(t *testing.T) {
	e := newEnv(t)
	team, q := questionTeam(t, e, "equipo", 20)
	addMemberTo(t, e, team, 30, "Obs", store.RoleObservador)
	oj := loginAs(t, e, 30)

	resp := get(t, e, oj, "/ui/questions/"+q.ID)
	if resp.code != http.StatusOK || !strings.Contains(resp.body, "¿Despliego?") {
		t.Fatalf("GET observador = %d: %s", resp.code, resp.body)
	}
	if strings.Contains(resp.body, "Enviar respuesta") ||
		!strings.Contains(resp.body, "no responderla") {
		t.Fatalf("el observador ve el formulario: %s", resp.body)
	}
	resp = postEnv(t, e, oj, "/ui/questions/"+q.ID+"/answer", url.Values{"option": {"0"}}, nil)
	if resp.code != http.StatusForbidden || !strings.Contains(resp.body, "No tienes permiso") {
		t.Fatalf("POST observador = %d: %s", resp.code, resp.body)
	}
	if got, _ := e.st.GetQuestion(q.ID); got.Status != store.StatusPending {
		t.Fatal("el observador respondió")
	}
}

// El admin de instancia ve todo, pero solo responde si canAnswer lo permite
// (no por ser admin).
func TestWebAdminInstanciaSoloRespondeSiPuede(t *testing.T) {
	e := newEnv(t)
	team, q := questionTeam(t, e, "equipo", 20)
	aj := loginAs(t, e, 1) // admin de instancia, no miembro del equipo

	resp := get(t, e, aj, "/ui/questions/"+q.ID)
	if resp.code != http.StatusOK || !strings.Contains(resp.body, "¿Despliego?") ||
		strings.Contains(resp.body, "Enviar respuesta") {
		t.Fatalf("detalle admin = %d: %s", resp.code, resp.body)
	}
	resp = postEnv(t, e, aj, "/ui/questions/"+q.ID+"/answer", url.Values{"option": {"0"}}, nil)
	if resp.code != http.StatusForbidden {
		t.Fatalf("POST admin = %d, quiero 403", resp.code)
	}
	if got, _ := e.st.GetQuestion(q.ID); got.Status != store.StatusPending {
		t.Fatal("el admin respondió sin ser aprobador")
	}

	// Si es aprobador del equipo, sí puede (CanAnswer manda, no el rol web).
	addMemberTo(t, e, team, 1, "Admin Instancia", store.RoleAprobador)
	resp = postEnv(t, e, aj, "/ui/questions/"+q.ID+"/answer", url.Values{"option": {"1"}}, nil)
	if resp.code != http.StatusSeeOther || !strings.Contains(resp.location(), "ok=answer_sent") {
		t.Fatalf("POST admin aprobador = %d %s", resp.code, resp.location())
	}
}

// Una pregunta expirada o cancelada no se puede responder: la web muestra el
// conflicto y el estado no cambia.
func TestWebExpiradaYCancelada(t *testing.T) {
	e := newEnv(t)
	team, q1 := questionTeam(t, e, "equipo", 20)
	j := loginAs(t, e, 20)

	// Expira q1 adelantando el reloj del servicio de preguntas.
	e.asks.SetNow(func() time.Time { return time.Now().Add(2 * time.Hour) })
	e.asks.ExpireDue(context.Background())
	e.asks.SetNow(time.Now)

	// q2 se crea después, con el reloj ya en normal (así no expira también).
	q2 := askIn(t, e, team, "¿La otra?", []string{"a", "b"})
	if _, err := e.asks.Cancel(context.Background(), team.ID, q2.ID); err != nil {
		t.Fatal(err)
	}

	for name, q := range map[string]*store.Question{"expirada": q1, "cancelada": q2} {
		resp := postEnv(t, e, j, "/ui/questions/"+q.ID+"/answer", url.Values{"option": {"0"}}, nil)
		if resp.code != http.StatusSeeOther || !strings.Contains(resp.location(), "err=not_pending") {
			t.Fatalf("%s = %d %s", name, resp.code, resp.location())
		}
	}
	if g, _ := e.st.GetQuestion(q1.ID); g.Status != store.StatusExpired {
		t.Fatalf("q1=%s", g.Status)
	}
	if g, _ := e.st.GetQuestion(q2.ID); g.Status != store.StatusCancelled {
		t.Fatalf("q2=%s", g.Status)
	}
	// El detalle de la expirada ya no muestra formulario.
	resp := get(t, e, j, "/ui/questions/"+q1.ID)
	if resp.code != http.StatusOK || !strings.Contains(resp.body, "expirada") ||
		strings.Contains(resp.body, "Enviar respuesta") {
		t.Fatalf("detalle expirada = %d: %s", resp.code, resp.body)
	}
}

// Validaciones de la respuesta por la web: idx fuera de rango o texto en
// pregunta que no lo admite → flash de datos inválidos y sin cambio de estado.
func TestWebRespuestaInvalida(t *testing.T) {
	e := newEnv(t)
	team, q := questionTeam(t, e, "equipo", 20)
	j := loginAs(t, e, 20)

	for name, form := range map[string]url.Values{
		"idx fuera de rango": {"option": {"2"}},
		"idx no numérico":    {"option": {"x"}},
		"sin respuesta":      {},
	} {
		resp := postEnv(t, e, j, "/ui/questions/"+q.ID+"/answer", form, nil)
		if resp.code != http.StatusSeeOther || !strings.Contains(resp.location(), "err=invalid") {
			t.Fatalf("%s = %d %s", name, resp.code, resp.location())
		}
	}
	// Texto libre en una pregunta de solo opciones → inválido.
	resp := postEnv(t, e, j, "/ui/questions/"+q.ID+"/answer", url.Values{"text": {"libre"}}, nil)
	if resp.code != http.StatusSeeOther || !strings.Contains(resp.location(), "err=invalid") {
		t.Fatalf("texto no admitido = %d %s", resp.code, resp.location())
	}
	if got, _ := e.st.GetQuestion(q.ID); got.Status != store.StatusPending ||
		len(e.fake.Calls("editMessageText")) != 0 {
		t.Fatal("una respuesta inválida cambió el estado")
	}

	// Pregunta con texto libre: sí acepta texto (y la opción manda si hay ambas).
	qt := askIn(t, e, team, "¿Nombre?", nil) // solo texto (ForceReply)
	resp = postEnv(t, e, j, "/ui/questions/"+qt.ID+"/answer", url.Values{"text": {"  v2.1  "}}, nil)
	if resp.code != http.StatusSeeOther || !strings.Contains(resp.location(), "ok=answer_sent") {
		t.Fatalf("texto libre = %d %s", resp.code, resp.location())
	}
	if got, _ := e.st.GetQuestion(qt.ID); got.AnswerText != "v2.1" || got.AnswerVia != "web" {
		t.Fatalf("respuesta = %+v", got)
	}
	if edits := e.fake.Calls("editMessageText"); len(edits) != 1 ||
		!strings.Contains(edits[0].Params["text"].(string), "v2.1") {
		t.Fatalf("edits=%v", edits)
	}
}

// La lista: filtros por equipo/estado/agente/proyecto, paginación de 50 y el
// enlace desde el inicio. El texto de la pregunta sale escapado.
func TestWebListaFiltrosYPaginacion(t *testing.T) {
	e := newEnv(t)
	team := mkTeam(t, e, "equipo", "Equipo")
	addMemberTo(t, e, team, 20, "Apro", store.RoleAprobador)
	j := loginAs(t, e, 20)

	for i := 1; i < 55; i++ {
		askIn(t, e, team, "pregunta "+strconv.Itoa(i), []string{"a"})
	}
	// La respondida se crea al final: el orden de la lista es created_at DESC
	// (en segundos), así que así cae en la página 0 de forma determinista.
	q0 := askIn(t, e, team, "¿Despliego?", []string{"Sí", "No"})
	// Una respondida para el filtro de estado.
	resp := postEnv(t, e, j, "/ui/questions/"+q0.ID+"/answer", url.Values{"option": {"0"}}, nil)
	if resp.code != http.StatusSeeOther {
		t.Fatalf("responder q0 = %d", resp.code)
	}

	// Página 0: 50 filas y enlace a la siguiente.
	resp = get(t, e, j, "/ui/questions")
	if resp.code != http.StatusOK {
		t.Fatalf("lista = %d", resp.code)
	}
	if n := strings.Count(resp.body, `href="/ui/questions/`); n != 50 {
		t.Fatalf("filas = %d, quiero 50", n)
	}
	if !strings.Contains(resp.body, "Siguientes") || strings.Contains(resp.body, "Anteriores") {
		t.Fatal("paginación: falta Siguientes o sobra Anteriores")
	}
	// La respondida muestra quién y la vía.
	if !strings.Contains(resp.body, "vía web") {
		t.Fatalf("falta la vía de la respuesta: %s", resp.body)
	}
	// Página 1: las 5 restantes y enlace de regreso.
	resp = get(t, e, j, "/ui/questions?page=1")
	if resp.code != http.StatusOK || strings.Count(resp.body, `href="/ui/questions/`) != 5 ||
		!strings.Contains(resp.body, "Anteriores") || strings.Contains(resp.body, "Siguientes") {
		t.Fatalf("página 1 = %d: %s", resp.code, resp.body)
	}

	// Filtro por estado.
	resp = get(t, e, j, "/ui/questions?status=answered")
	if n := strings.Count(resp.body, `href="/ui/questions/`); n != 1 {
		t.Fatalf("respondidas = %d, quiero 1", n)
	}
	if !strings.Contains(resp.body, "¿Despliego?") {
		t.Fatalf("falta la respondida: %s", resp.body)
	}
	// Filtro por agente y proyecto (sin resultados, pero sin error).
	for _, qy := range []string{"agent=kiro", "project=web"} {
		if resp = get(t, e, j, "/ui/questions?"+qy); resp.code != http.StatusOK ||
			strings.Contains(resp.body, "¿Despliego?") {
			t.Fatalf("filtro %s = %d: %s", qy, resp.code, resp.body)
		}
	}
	// El estado desconocido no filtra (se muestra todo) y no rompe.
	if resp = get(t, e, j, "/ui/questions?status=zzz"); resp.code != http.StatusOK ||
		strings.Count(resp.body, `href="/ui/questions/`) != 50 {
		t.Fatalf("estado raro = %d", resp.code)
	}
	// El texto de la pregunta sale escapado.
	qx := askIn(t, e, team, "<script>alert(1)</script>", []string{"a"})
	resp = get(t, e, j, "/ui/questions")
	if strings.Contains(resp.body, "<script>") ||
		!strings.Contains(resp.body, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Fatalf("la pregunta salió sin escapar: %s", resp.body)
	}
	_ = qx

	// El inicio enlaza las preguntas pendientes del equipo.
	resp = get(t, e, j, "/ui/")
	if resp.code != http.StatusOK ||
		!strings.Contains(resp.body, "Preguntas pendientes") ||
		!strings.Contains(resp.body, "/ui/questions?team=equipo") {
		t.Fatalf("el inicio no enlaza las preguntas: %s", resp.body)
	}
}
