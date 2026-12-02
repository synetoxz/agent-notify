// Tests de la bitácora de auditoría en admin.Service (issue #25): cada
// mutación exitosa queda registrada con su actor y un detalle sin secretos;
// si la auditoría falla, la operación sigue.
package admin

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"atc/internal/identity"
	"atc/internal/store"
)

// actorIdentity arma la identidad según el caso: admin-token (API), web o
// admin de equipo por la web.
func TestActorOf(t *testing.T) {
	cases := []struct {
		id   identity.Identity
		want string
	}{
		{identity.Identity{Admin: true}, "admin-token"},
		{identity.Identity{Admin: true, WebUserID: 5}, "web:5"},
		{identity.Identity{WebUserID: 42, Teams: map[string]string{"a": "admin"}}, "web:42"},
		{identity.Identity{KeyID: "k1", TeamID: "a", Scopes: []string{"notify"}}, "key:k1"},
		{identity.Identity{}, "admin-token"},
	}
	for _, c := range cases {
		if got := actorOf(c.id); got != c.want {
			t.Errorf("actorOf(%+v) = %q, quiero %q", c.id, got, c.want)
		}
	}
}

// Cada mutación exitosa queda en la bitácora con su acción y actor; una
// mutación rechazada (403) no deja evento.
func TestAuditMutaciones(t *testing.T) {
	svc, st, tm := newSvc(t)
	instancia := identity.Identity{Admin: true} // como el API y la CLI (sin sesión web)
	deEquipo := identity.Identity{WebUserID: 10, Teams: map[string]string{tm.ID: store.RoleAdmin}}

	if err := st.CreateMember(&store.Member{TeamID: tm.ID, Name: "Admin", TelegramUserID: ptrT(10), Role: store.RoleAdmin}, t0); err != nil {
		t.Fatal(err)
	}

	// admin-token (API/CLI).
	if _, err := svc.CreateTeam(instancia, "dos", "Dos", "-1002"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateTeam(instancia, "dos", TeamChanges{Name: str("Dos renombrado"), ChatID: str("-1003")}); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteTeam(instancia, "dos"); err != nil {
		t.Fatal(err)
	}
	// web:<id>.
	if _, err := svc.AddMember(deEquipo, tm.ID, "Beto", ptrT(55), store.RoleAprobador); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.CreateKey(deEquipo, tm.ID, "bot", []string{"notify", "ask"}); err != nil {
		t.Fatal(err)
	}

	cases := []struct{ action, actor string }{
		{"key.create", "web:10"},
		{"member.add", "web:10"},
		{"team.delete", "admin-token"},
		{"team.update", "admin-token"},
		{"team.create", "admin-token"},
	}
	evs, err := st.ListAudit(store.AuditFilter{Limit: 10})
	if err != nil || len(evs) != len(cases) {
		t.Fatalf("eventos = %d, %v; quiero %d", len(evs), err, len(cases))
	}
	// Del más nuevo al más viejo.
	for i, c := range cases {
		e := evs[i]
		if e.Action != c.action || e.Actor != c.actor {
			t.Errorf("evento %d = %s/%s, quiero %s/%s", i, e.Action, e.Actor, c.action, c.actor)
		}
	}
	// Detalles clave: el chat nunca aparece; en su lugar la marca de cambio.
	det := map[string]string{}
	for _, e := range evs {
		det[e.Action] = e.Detail
	}
	if d := det["team.create"]; !strings.Contains(d, `"slug":"dos"`) || !strings.Contains(d, `"chat_set":true`) || strings.Contains(d, "-1002") {
		t.Errorf("team.create detail = %s", d)
	}
	if d := det["team.update"]; !strings.Contains(d, `"chat_changed":true`) || strings.Contains(d, "-1003") {
		t.Errorf("team.update detail = %s", d)
	}
	if d := det["member.add"]; !strings.Contains(d, `"role":"aprobador"`) || strings.Contains(d, "55") {
		t.Errorf("member.add detail = %s", d)
	}
	if d := det["key.create"]; !strings.Contains(d, `"scopes":["ask","notify"]`) || strings.Contains(d, "asn_") {
		t.Errorf("key.create detail = %s", d)
	}
}

func ptrT(v int64) *int64 { return &v }

// El resto de las mutaciones también queda registrada.
func TestAuditRestoDeMutaciones(t *testing.T) {
	svc, st, tm := newSvc(t)
	instancia := identity.Identity{Admin: true}
	if err := st.CreateMember(&store.Member{TeamID: tm.ID, Name: "Admin", TelegramUserID: ptrT(10), Role: store.RoleAdmin}, t0); err != nil {
		t.Fatal(err)
	}
	m, err := svc.AddMember(instancia, tm.ID, "Beto", ptrT(55), store.RoleAprobador)
	if err != nil {
		t.Fatal(err)
	}
	// TelegramUserID apunta a nil: "quita la cuenta" (cambia el campo).
	none := (*int64)(nil)
	if _, err := svc.UpdateMember(instancia, m.ID, MemberChanges{Role: str(store.RoleObservador), TelegramUserID: &none}); err != nil {
		t.Fatal(err)
	}
	if err := svc.RemoveMember(instancia, m.ID); err != nil {
		t.Fatal(err)
	}
	p, err := svc.AddProject(instancia, tm.ID, "Web", "web")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateProject(instancia, p.ID, ProjectChanges{Topic: str("tema-2")}); err != nil {
		t.Fatal(err)
	}
	if err := svc.RemoveProject(instancia, p.ID); err != nil {
		t.Fatal(err)
	}
	_, raw, err := svc.CreateKey(instancia, tm.ID, "bot", []string{"notify"})
	if err != nil {
		t.Fatal(err)
	}
	k, err := st.LookupAgentKey(raw, t0)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RevokeKey(instancia, k.ID); err != nil {
		t.Fatal(err)
	}

	want := []string{"key.revoke", "key.create", "project.remove", "project.update", "project.add",
		"member.remove", "member.update", "member.add"}
	evs, err := st.ListAudit(store.AuditFilter{Limit: 10})
	if err != nil || len(evs) != len(want) {
		t.Fatalf("eventos = %d, %v; quiero %d", len(evs), err, len(want))
	}
	for i, a := range want {
		if evs[i].Action != a || evs[i].Actor != "admin-token" {
			t.Errorf("evento %d = %s/%s, quiero %s/admin-token", i, evs[i].Action, evs[i].Actor, a)
		}
	}
	if d := evs[6].Detail; !strings.Contains(d, `"telegram_changed":true`) {
		t.Errorf("member.update detail = %s", d)
	}
	if d := evs[5].Detail; !strings.Contains(d, `"name":"Beto"`) {
		t.Errorf("member.remove detail = %s", d)
	}
}

// Mutaciones rechazadas no dejan eventos en la bitácora.
func TestAuditSoloMutacionesExitosas(t *testing.T) {
	svc, st, tm := newSvc(t)
	aprobador := identity.Identity{WebUserID: 20, Teams: map[string]string{tm.ID: store.RoleAprobador}}
	if _, err := svc.AddMember(aprobador, tm.ID, "x", nil, store.RoleObservador); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("AddMember aprobador = %v", err)
	}
	if evs, _ := st.ListAudit(store.AuditFilter{}); len(evs) != 0 {
		t.Fatalf("eventos = %d, quiero 0 (solo mutaciones exitosas)", len(evs))
	}
}

// Si la escritura de la auditoría falla (detalle inválido), el servicio solo
// loguea el error y no entra en pánico: disponibilidad antes que auditoría
// estricta. La llamada directa a audit() permite fabricar el detalle inválido
// que los inputs validados no pueden producir.
func TestAuditFallaNoRompeLaOperacion(t *testing.T) {
	svc, st, tm := newSvc(t)
	defer st.Close()
	var logs bytes.Buffer
	svc.Log = slog.New(slog.NewTextHandler(&logs, nil))
	svc.audit(identity.Identity{Admin: true}, tm.ID, "x.y", "t",
		map[string]any{"big": strings.Repeat("ñ", 2000)})
	if !strings.Contains(logs.String(), "no se pudo auditar") {
		t.Errorf("falta el log del error de auditoría: %s", logs.String())
	}
}
