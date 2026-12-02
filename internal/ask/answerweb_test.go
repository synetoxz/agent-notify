// Tests de AnswerWeb (issue #24): responde desde la web con la misma regla
// canAnswer que Telegram, edita el mensaje allá, es idempotente ante carreras
// y deja la auditoría sin el texto de la respuesta.
package ask_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"atc/internal/ask"
	"atc/internal/identity"
	"atc/internal/store"
)

// mkTeamQ crea un equipo con chat propio y un miembro con ese rol.
func mkTeamQ(t *testing.T, e *env, slug string, tgID int64, role string) *store.Team {
	t.Helper()
	team := &store.Team{Slug: slug, Name: "Equipo " + slug, ChatID: "-1002"}
	if err := e.st.CreateTeam(team, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := e.st.CreateMember(&store.Member{TeamID: team.ID, Name: "Ana",
		TelegramUserID: &tgID, Role: role}, time.Now()); err != nil {
		t.Fatal(err)
	}
	return team
}

// Responder por la web: edita el mensaje de Telegram como cualquier respuesta
// y despierta al waiter de Get(wait) con la respuesta.
func TestAnswerWebEditaYDespierta(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	q, err := e.asks.Ask(ctx, "test", ask.Request{Question: "¿Despliego?", Options: []string{"Sí", "No"}})
	if err != nil {
		t.Fatal(err)
	}

	got := make(chan ask.View, 1)
	go func() {
		g, err := e.asks.Get(ctx, "", q.ID, 5*time.Second)
		if err != nil {
			t.Error(err)
		}
		got <- ask.ToView(g)
	}()
	time.Sleep(50 * time.Millisecond) // deja que el waiter se suscriba

	fresh, err := e.asks.AnswerWeb(ctx, "", q.ID, me, "Ana", ptr(1), "")
	if err != nil {
		t.Fatal(err)
	}
	v := ask.ToView(fresh)
	if v.Status != "answered" || v.Answer == nil || v.Answer.Option != "No" ||
		v.Answer.By.ID != me || v.Answer.By.Name != "Ana" || v.Answer.AnsweredVia != "web" {
		t.Fatalf("view=%+v answer=%+v", v, v.Answer)
	}
	w := <-got
	if w.Status != "answered" || w.Answer.OptionIndex == nil || *w.Answer.OptionIndex != 1 {
		t.Fatalf("el waiter no despertó con la respuesta web: %+v", w)
	}

	edits := e.f.Calls("editMessageText")
	if len(edits) != 1 || !strings.Contains(edits[0].Params["text"].(string), "✅ <b>Respuesta:</b> No") {
		t.Fatalf("edits=%v", edits)
	}
	if _, has := edits[0].Params["reply_markup"]; has {
		t.Fatal("el edit debe quitar los botones")
	}

	// Auditoría: actor web:<id>, via web, sin el texto de la respuesta.
	entries, err := e.st.ListAudit(store.AuditFilter{Action: "question.answer"})
	if err != nil || len(entries) != 1 || entries[0].Actor != "web:42" ||
		!strings.Contains(entries[0].Detail, `"via":"web"`) ||
		strings.Contains(entries[0].Detail, "No") {
		t.Fatalf("auditoría = %v, %v", entries, err)
	}

	// Un foráneo no responde las preguntas sin equipo (TELEGRAM_ALLOWED_USER_IDS).
	q2, _ := e.asks.Ask(ctx, "test", ask.Request{Question: "¿Otra?", Options: []string{"a"}})
	if _, err := e.asks.AnswerWeb(ctx, "", q2.ID, stranger, "Beto", ptr(0), ""); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("foráneo = %v, quiero ErrForbidden", err)
	}
	if g, _ := e.st.GetQuestion(q2.ID); g.Status != store.StatusPending {
		t.Fatal("el foráneo respondió")
	}
}

// Carrera entre la web y un callback de Telegram: exactamente una respuesta
// y un solo editMessageText final, coherente con la respuesta guardada.
func TestAnswerWebCarreraConTelegram(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	q, _ := e.asks.Ask(ctx, "test", ask.Request{Question: "¿?", Options: []string{"Sí", "No"}})

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = e.asks.AnswerWeb(ctx, "", q.ID, me, "Ana", ptr(1), "") // quien pierde, pierde
	}()
	go func() {
		defer wg.Done()
		e.asks.HandleUpdate(ctx, click(q, me, "q:"+q.ID+":0"))
	}()
	wg.Wait()

	got, err := e.st.GetQuestion(q.ID)
	if err != nil || got.Status != store.StatusAnswered || got.AnswerIndex == nil {
		t.Fatalf("pregunta tras la carrera = %+v, %v", got, err)
	}
	edits := e.f.Calls("editMessageText")
	if len(edits) != 1 {
		t.Fatalf("edits=%d", len(edits))
	}
	want := map[int]string{0: "✅ <b>Respuesta:</b> Sí", 1: "✅ <b>Respuesta:</b> No"}[*got.AnswerIndex]
	if !strings.Contains(edits[0].Params["text"].(string), want) {
		t.Fatalf("edit=%q, ganó la opción %d", edits[0].Params["text"], *got.AnswerIndex)
	}
	entries, _ := e.st.ListAudit(store.AuditFilter{Action: "question.answer"})
	if len(entries) != 1 || (entries[0].Actor != "web:42" && entries[0].Actor != "telegram:42") {
		t.Fatalf("auditoría = %v", entries)
	}
}

// La regla de quién responde es la misma que Telegram: aprobadores del equipo
// (con cuenta de Telegram); un usuario de otro equipo es 404 y un observador
// 403. El admin de instancia no responde por ser admin: solo si canAnswer lo
// permite.
func TestAnswerWebPermisos(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	team := mkTeamQ(t, e, "equipo", 10, store.RoleAprobador)
	obs := int64(30)
	if err := e.st.CreateMember(&store.Member{TeamID: team.ID, Name: "Obs",
		TelegramUserID: &obs, Role: store.RoleObservador}, time.Now()); err != nil {
		t.Fatal(err)
	}
	mkTeamQ(t, e, "otro", 20, store.RoleAprobador)

	q, err := e.asks.Ask(ctx, "test", ask.Request{Question: "¿?", Options: []string{"Sí"}, TeamID: team.ID})
	if err != nil {
		t.Fatal(err)
	}
	// Usuario de otro equipo: 404 (no delata que existe).
	if _, err := e.asks.AnswerWeb(ctx, team.ID, q.ID, 20, "Beto", ptr(0), ""); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("otro equipo = %v, quiero ErrNotFound", err)
	}
	// Observador del mismo equipo: 403.
	if _, err := e.asks.AnswerWeb(ctx, team.ID, q.ID, obs, "Obs", ptr(0), ""); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("observador = %v, quiero ErrForbidden", err)
	}
	// El admin de instancia (Allowed={me}) no es aprobador del equipo: 403.
	if _, err := e.asks.AnswerWeb(ctx, team.ID, q.ID, me, "Admin", ptr(0), ""); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("admin instancia = %v, quiero ErrForbidden", err)
	}
	// El aprobador del equipo sí.
	if _, err := e.asks.AnswerWeb(ctx, team.ID, q.ID, 10, "Apro", ptr(0), ""); err != nil {
		t.Fatal(err)
	}
	if g, _ := e.st.GetQuestion(q.ID); g.Status != store.StatusAnswered || g.AnswerVia != "web" {
		t.Fatalf("%+v", g)
	}
}

// Una pregunta expirada o cancelada no se puede responder; ya respondida, la
// segunda respuesta pierde y la web ve quién ganó.
func TestAnswerWebNoPendiente(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	q1, _ := e.asks.Ask(ctx, "test", ask.Request{Question: "uno", Options: []string{"a"}})

	e.asks.SetNow(func() time.Time { return time.Now().Add(2 * time.Hour) })
	e.asks.ExpireDue(ctx)
	e.asks.SetNow(time.Now)

	// q2 y q3 se crean con el reloj ya en normal (así no expiran con q1).
	q2, _ := e.asks.Ask(ctx, "test", ask.Request{Question: "dos", Options: []string{"a"}})
	q3, _ := e.asks.Ask(ctx, "test", ask.Request{Question: "tres", Options: []string{"a", "b"}})

	if got, err := e.asks.AnswerWeb(ctx, "", q1.ID, me, "Ana", ptr(0), ""); !errors.Is(err, store.ErrConflict) ||
		got == nil || got.Status != store.StatusExpired {
		t.Fatalf("expirada = %+v, %v", got, err)
	}
	if _, err := e.asks.Cancel(ctx, "", q2.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := e.asks.AnswerWeb(ctx, "", q2.ID, me, "Ana", ptr(0), ""); !errors.Is(err, store.ErrConflict) ||
		got == nil || got.Status != store.StatusCancelled {
		t.Fatalf("cancelada = %+v, %v", got, err)
	}
	if _, err := e.asks.AnswerWeb(ctx, "", q3.ID, me, "Ana", ptr(0), ""); err != nil {
		t.Fatal(err)
	}
	got, err := e.asks.AnswerWeb(ctx, "", q3.ID, me, "Otra", ptr(1), "")
	if !errors.Is(err, store.ErrConflict) || got == nil || got.AnswerIndex == nil || *got.AnswerIndex != 0 {
		t.Fatalf("doble respuesta = %+v, %v (gana la primera)", got, err)
	}
}

// Validaciones: idx fuera de rango, respuesta vacía, texto en pregunta que no
// lo admite o demasiado largo → ErrInvalid sin cambiar el estado.
func TestAnswerWebValidaciones(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	q, _ := e.asks.Ask(ctx, "test", ask.Request{Question: "¿?", Options: []string{"Sí", "No"}})

	casos := []struct {
		name string
		idx  *int
		text string
	}{
		{"idx fuera de rango", ptr(2), ""},
		{"idx negativo", ptr(-1), ""},
		{"sin respuesta", nil, ""},
		{"texto no admitido", nil, "libre"},
		{"texto demasiado largo", nil, strings.Repeat("x", ask.MaxAnswerLen+1)},
	}
	for _, c := range casos {
		if _, err := e.asks.AnswerWeb(ctx, "", q.ID, me, "Ana", c.idx, c.text); !errors.Is(err, ask.ErrInvalid) {
			t.Errorf("%s = %v, quiero ErrInvalid", c.name, err)
		}
	}
	if g, _ := e.st.GetQuestion(q.ID); g.Status != store.StatusPending {
		t.Fatalf("una respuesta inválida cambió el estado: %s", g.Status)
	}
	if n := len(e.f.Calls("editMessageText")); n != 0 {
		t.Fatalf("una respuesta inválida editó el mensaje: %d", n)
	}

	// Texto libre válido en una pregunta que sí lo admite (se recorta espacio).
	qt, _ := e.asks.Ask(ctx, "test", ask.Request{Question: "¿Rama?", Options: []string{"main"}, AllowText: ptr(true)})
	got, err := e.asks.AnswerWeb(ctx, "", qt.ID, me, "Ana", nil, "  release/2.1  ")
	if err != nil || got.Status != store.StatusAnswered || got.AnswerText != "release/2.1" || got.AnswerVia != "web" {
		t.Fatalf("texto libre = %+v, %v", got, err)
	}
	// Pregunta de solo texto (ForceReply).
	qs, _ := e.asks.Ask(ctx, "test", ask.Request{Question: "¿Nombre?"})
	if _, err := e.asks.AnswerWeb(ctx, "", qs.ID, me, "Ana", nil, "v2.1"); err != nil {
		t.Fatal(err)
	}
}

// La respuesta por Telegram también audita (via telegram, sin el texto).
func TestAuditRespuestaTelegram(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	q, _ := e.asks.Ask(ctx, "test", ask.Request{Question: "¿?", Options: []string{"Sí", "No"}})
	e.asks.HandleUpdate(ctx, click(q, me, "q:"+q.ID+":1"))
	entries, err := e.st.ListAudit(store.AuditFilter{Action: "question.answer"})
	if err != nil || len(entries) != 1 || entries[0].Actor != "telegram:42" ||
		!strings.Contains(entries[0].Detail, `"via":"telegram"`) ||
		strings.Contains(entries[0].Detail, "No") {
		t.Fatalf("auditoría = %v, %v", entries, err)
	}
}

// Vencida pero sin barrer todavía (el barrido corre cada 15 s): no se puede
// responder, ni por la web ni por Telegram, aunque siga como pending.
func TestAnswerWebVencidaSinBarrer(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	q, _ := e.asks.Ask(ctx, "test", ask.Request{Question: "x", Options: []string{"a"}})
	e.asks.SetNow(func() time.Time { return time.Now().Add(2 * time.Hour) })
	defer e.asks.SetNow(time.Now)
	if _, err := e.asks.AnswerWeb(ctx, "", q.ID, me, "Ana", ptr(0), ""); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("err = %v, quiero ErrConflict", err)
	}
	if g, _ := e.st.GetQuestion(q.ID); g.Status != store.StatusPending || g.AnsweredBy != 0 {
		t.Fatalf("no debió registrarse: %+v", g)
	}
}
