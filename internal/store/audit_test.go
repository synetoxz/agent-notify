package store

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func auditCount(s *Store) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT count(*) FROM audit_log`).Scan(&n)
	return n, err
}

func TestAuditListAndFilters(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	t0 := time.Unix(1_800_000_000, 0)

	events := []AuditEntry{
		{At: t0, Actor: "admin-token", Action: "team.create", Target: "equipo-a", Detail: `{"slug":"equipo-a"}`},
		{At: t0.Add(time.Second), Actor: "key:abc123", TeamID: "equipo-a", Action: "question.answer", Target: "preg-1"},
		{At: t0.Add(2 * time.Second), Actor: "web:42", TeamID: "equipo-b", Action: "key.revoke", Target: "key-9"},
		{At: t0.Add(3 * time.Second), Actor: "web:42", TeamID: "equipo-b", Action: "login.ok", Target: "42"},
		{At: t0.Add(4 * time.Second), Actor: "cli", Action: "member.update", TeamID: "equipo-a", Target: "miembro-3"},
	}
	for _, e := range events {
		if err := s.Audit(e); err != nil {
			t.Fatalf("Audit %+v: %v", e, err)
		}
	}

	all, err := s.ListAudit(AuditFilter{})
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	if len(all) != 5 {
		t.Fatalf("eventos = %d, quiero 5", len(all))
	}
	// Del más nuevo al más viejo.
	if all[0].Action != "member.update" || all[4].Action != "team.create" {
		t.Errorf("orden = %s … %s, quiero member.update … team.create", all[0].Action, all[4].Action)
	}
	if !all[0].At.Equal(t0.Add(4*time.Second).UTC()) || !all[4].At.Equal(t0.UTC()) {
		t.Errorf("tiempos mal: primero %v, último %v", all[0].At, all[4].At)
	}
	if all[1].Detail != "{}" || all[1].TeamID != "equipo-b" {
		t.Errorf("evento sin detail = %+v", all[1])
	}

	// Filtro por equipo.
	byTeam, err := s.ListAudit(AuditFilter{TeamID: "equipo-a"})
	if err != nil || len(byTeam) != 2 {
		t.Fatalf("por equipo = %d, %v; quiero 2", len(byTeam), err)
	}
	for _, e := range byTeam {
		if e.TeamID != "equipo-a" {
			t.Errorf("filtro por equipo dejó pasar %q", e.TeamID)
		}
	}
	// Filtro por actor.
	byActor, _ := s.ListAudit(AuditFilter{Actor: "web:42"})
	if len(byActor) != 2 || byActor[0].Action != "login.ok" {
		t.Errorf("por actor = %+v", byActor)
	}
	// Filtro por acción.
	byAction, _ := s.ListAudit(AuditFilter{Action: "question.answer"})
	if len(byAction) != 1 || byAction[0].Target != "preg-1" {
		t.Errorf("por acción = %+v", byAction)
	}
	// Filtro desde: incluye el borde.
	since, _ := s.ListAudit(AuditFilter{Since: t0.Add(2 * time.Second)})
	if len(since) != 3 || !since[2].At.Equal(t0.Add(2*time.Second).UTC()) {
		t.Errorf("desde = %+v", since)
	}
	// Sin resultados: slice vacío, no nil.
	empty, err := s.ListAudit(AuditFilter{Actor: "nadie"})
	if err != nil || empty == nil || len(empty) != 0 {
		t.Errorf("vacía = %v, %v; quiero slice vacío no nil", empty, err)
	}
}

// Dos eventos con el mismo at: gana el orden por id (el último insertado primero).
func TestAuditOrderSameAt(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	at := time.Unix(1_800_000_000, 0)
	for _, action := range []string{"primero", "segundo"} {
		if err := s.Audit(AuditEntry{At: at, Actor: "cli", Action: action}); err != nil {
			t.Fatal(err)
		}
	}
	evs, err := s.ListAudit(AuditFilter{})
	if err != nil || len(evs) != 2 {
		t.Fatalf("ListAudit = %d, %v", len(evs), err)
	}
	if evs[0].Action != "segundo" || evs[0].ID <= evs[1].ID {
		t.Errorf("empate por at: quiero id mayor primero, got %d y %d", evs[0].ID, evs[1].ID)
	}
}

func TestAuditLimit(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	t0 := time.Unix(1_800_000_000, 0)
	for i := 0; i < 5; i++ {
		if err := s.Audit(AuditEntry{At: t0.Add(time.Duration(i) * time.Second), Actor: "cli", Action: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	// Limit 0: default 100 (los 5 entran).
	if evs, _ := s.ListAudit(AuditFilter{}); len(evs) != 5 {
		t.Errorf("default = %d, quiero 5", len(evs))
	}
	// Limit 3: los 3 más nuevos.
	evs, _ := s.ListAudit(AuditFilter{Limit: 3})
	if len(evs) != 3 || !evs[0].At.Equal(t0.Add(4*time.Second).UTC()) {
		t.Errorf("limit 3 = %+v", evs)
	}
	// Limit negativo: default.
	if evs, _ := s.ListAudit(AuditFilter{Limit: -1}); len(evs) != 5 {
		t.Errorf("limit negativo = %d, quiero 5", len(evs))
	}
}

func TestPurgeAudit(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	t0 := time.Unix(1_800_000_000, 0)
	for i := 0; i < 5; i++ {
		if err := s.Audit(AuditEntry{At: t0.Add(time.Duration(i) * 24 * time.Hour), Actor: "cli", Action: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	// Borra solo lo anterior al corte (el borde se conserva).
	n, err := s.PurgeAudit(t0.Add(2 * 24 * time.Hour))
	if err != nil {
		t.Fatalf("PurgeAudit: %v", err)
	}
	if n != 2 {
		t.Fatalf("borrados = %d, quiero 2", n)
	}
	if evs, _ := s.ListAudit(AuditFilter{}); len(evs) != 3 {
		t.Errorf("restantes = %d, quiero 3", len(evs))
	}
	// Segunda pasada sin nada nuevo: 0.
	if n, err := s.PurgeAudit(t0.Add(2 * 24 * time.Hour)); err != nil || n != 0 {
		t.Errorf("segunda purga = %d, %v; quiero 0, nil", n, err)
	}
	// El detalle (JSON) y las columnas quedaron intactos en lo que sobrevive.
	evs, err := s.ListAudit(AuditFilter{Actor: "cli"})
	if err != nil || len(evs) != 3 || evs[0].Detail != "{}" || evs[0].Action != "x" {
		t.Errorf("sobrevivientes = %+v, %v", evs, err)
	}
}

func TestAuditValidation(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	now := time.Now()
	cases := []struct {
		name string
		e    AuditEntry
	}{
		{"sin actor", AuditEntry{Actor: " ", Action: "team.create", At: now}},
		{"sin acción", AuditEntry{Actor: "cli", Action: "", At: now}},
		{"actor largo", AuditEntry{Actor: strings.Repeat("ñ", 201), Action: "team.create", At: now}},
		{"acción larga", AuditEntry{Actor: "cli", Action: strings.Repeat("x", 201), At: now}},
		{"target largo", AuditEntry{Actor: "cli", Action: "team.create", Target: strings.Repeat("x", 201), At: now}},
		{"detail no json", AuditEntry{Actor: "cli", Action: "team.create", Detail: "no-json", At: now}},
		{"detail largo", AuditEntry{Actor: "cli", Action: "team.create", Detail: `{"a":"` + strings.Repeat("x", 1100) + `"}`, At: now}},
	}
	for _, c := range cases {
		if err := s.Audit(c.e); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, quiero ErrInvalid", c.name, err)
		}
	}
	if n, _ := auditCount(s); n != 0 {
		t.Errorf("eventos guardados = %d, quiero 0", n)
	}
}
