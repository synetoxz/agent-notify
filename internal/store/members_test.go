package store

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

// miembro válido por defecto; telegram_user_id distinto por i para evitar
// conflictos.
func mkMember(teamID string, i int) *Member {
	tg := int64(1000 + i)
	return &Member{
		TeamID:         teamID,
		Name:           fmt.Sprintf("Miembro %d", i),
		TelegramUserID: &tg,
		Role:           RoleAprobador,
	}
}

func mustTeam(t *testing.T, s *Store, i int) *Team {
	t.Helper()
	tm := mkTeam(i)
	if err := s.CreateTeam(tm, time.Now()); err != nil {
		t.Fatalf("CreateTeam: %v", err)
	}
	return tm
}

func TestMembersCRUD(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	team := mustTeam(t, s, 1)
	now := time.Unix(1700000000, 0)

	// crear con ID generado
	in := mkMember(team.ID, 1)
	in.Role = RoleAdmin
	if err := s.CreateMember(in, now); err != nil {
		t.Fatalf("CreateMember: %v", err)
	}
	if len(in.ID) != 10 {
		t.Errorf("ID generado = %q, quiero 10 chars", in.ID)
	}
	for _, c := range in.ID {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			t.Errorf("ID %q con char fuera de [a-z0-9]: %c", in.ID, c)
		}
	}
	if !in.CreatedAt.Equal(now.UTC()) || !in.UpdatedAt.Equal(now.UTC()) {
		t.Errorf("tiempos = %v / %v, quiero %v", in.CreatedAt, in.UpdatedAt, now.UTC())
	}

	// leer por id
	got, err := s.GetMember(in.ID)
	if err != nil {
		t.Fatalf("GetMember: %v", err)
	}
	if got.TeamID != team.ID || got.Name != "Miembro 1" || got.Role != RoleAdmin {
		t.Errorf("GetMember = %+v", got)
	}
	if got.TelegramUserID == nil || *got.TelegramUserID != *in.TelegramUserID {
		t.Errorf("TelegramUserID = %v, quiero %v", got.TelegramUserID, in.TelegramUserID)
	}
	if !got.CreatedAt.Equal(in.CreatedAt) || !got.UpdatedAt.Equal(in.UpdatedAt) {
		t.Errorf("tiempos leídos = %v / %v, quiero %v / %v", got.CreatedAt, got.UpdatedAt, in.CreatedAt, in.UpdatedAt)
	}

	// listar: ordenado por nombre
	b := mkMember(team.ID, 2)
	b.Name = "Ana"
	if err := s.CreateMember(b, now); err != nil {
		t.Fatalf("CreateMember b: %v", err)
	}
	members, err := s.ListMembers(team.ID)
	if err != nil {
		t.Fatalf("ListMembers: %v", err)
	}
	if len(members) != 2 {
		t.Fatalf("ListMembers len = %d, quiero 2", len(members))
	}
	if members[0].Name != "Ana" || members[1].Name != "Miembro 1" {
		t.Errorf("orden = %q, %q; quiero Ana primero", members[0].Name, members[1].Name)
	}

	// actualizar: cambia name, role y telegram_user_id; mantiene CreatedAt
	later := now.Add(time.Hour)
	in.Name = "Renombrado"
	in.Role = RoleObservador
	otroTg := int64(9999)
	in.TelegramUserID = &otroTg
	if err := s.UpdateMember(in, later); err != nil {
		t.Fatalf("UpdateMember: %v", err)
	}
	got, err = s.GetMember(in.ID)
	if err != nil {
		t.Fatalf("GetMember tras Update: %v", err)
	}
	if got.Name != "Renombrado" || got.Role != RoleObservador || *got.TelegramUserID != 9999 {
		t.Errorf("campos tras Update = %+v", got)
	}
	if !got.CreatedAt.Equal(now.UTC()) {
		t.Errorf("CreatedAt cambió: %v", got.CreatedAt)
	}
	if !got.UpdatedAt.Equal(later.UTC()) {
		t.Errorf("UpdatedAt = %v, quiero %v", got.UpdatedAt, later.UTC())
	}

	// borrar
	if err := s.DeleteMember(in.ID); err != nil {
		t.Fatalf("DeleteMember: %v", err)
	}
	if _, err := s.GetMember(in.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetMember tras Delete = %v, quiero ErrNotFound", err)
	}
}

func TestMembersValidation(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	team := mustTeam(t, s, 1)
	now := time.Now()

	cases := []struct {
		name  string
		mut   func(*Member)
		valid bool
	}{
		{"name vacío", func(m *Member) { m.Name = "" }, false},
		{"name solo espacios", func(m *Member) { m.Name = "   " }, false},
		{"name con espacios se trimea", func(m *Member) { m.Name = "  Ana  " }, true},
		{"name 101 runas", func(m *Member) { m.Name = repeatStr("ñ", 101) }, false},
		{"name 100 runas ok", func(m *Member) { m.Name = repeatStr("ñ", 100) }, true},
		{"rol inválido", func(m *Member) { m.Role = "jefe" }, false},
		{"rol vacío", func(m *Member) { m.Role = "" }, false},
		{"rol admin ok", func(m *Member) { m.Role = RoleAdmin }, true},
		{"rol observador ok", func(m *Member) { m.Role = RoleObservador }, true},
		{"team_id vacío", func(m *Member) { m.TeamID = "" }, false},
		{"sin telegram ok", func(m *Member) { m.TelegramUserID = nil }, true},
	}
	for i, tc := range cases {
		m := mkMember(team.ID, i+100)
		tc.mut(m)
		err := s.CreateMember(m, now)
		if tc.valid && err != nil {
			t.Errorf("%s: CreateMember = %v, quiero nil", tc.name, err)
		}
		if !tc.valid {
			if !errors.Is(err, ErrInvalid) {
				t.Errorf("%s: CreateMember = %v, quiero ErrInvalid", tc.name, err)
			}
			continue
		}
		// verificar normalización al leer
		got, err := s.GetMember(m.ID)
		if err != nil {
			t.Errorf("%s: GetMember: %v", tc.name, err)
			continue
		}
		if got.Name != m.Name || got.Role != m.Role {
			t.Errorf("%s: name/role = %q/%q, quiero %q/%q", tc.name, got.Name, got.Role, m.Name, m.Role)
		}
	}

	// Update valida igual
	bad := mkMember(team.ID, 200)
	if err := s.CreateMember(bad, now); err != nil {
		t.Fatalf("CreateMember: %v", err)
	}
	bad.Role = "jefe"
	if err := s.UpdateMember(bad, now); !errors.Is(err, ErrInvalid) {
		t.Errorf("Update rol inválido = %v, quiero ErrInvalid", err)
	}

	// el equipo debe existir (llave foránea)
	fantasma := mkMember("noexiste", 300)
	if err := s.CreateMember(fantasma, now); !errors.Is(err, ErrInvalid) {
		t.Errorf("CreateMember equipo inexistente = %v, quiero ErrInvalid", err)
	}
}

func TestMembersConflict(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	team := mustTeam(t, s, 1)
	otro := mustTeam(t, s, 2)
	now := time.Now()

	a := mkMember(team.ID, 1)
	if err := s.CreateMember(a, now); err != nil {
		t.Fatalf("CreateMember a: %v", err)
	}

	// duplicado en Create: mismo (team_id, telegram_user_id)
	dup := mkMember(team.ID, 1)
	dup.Name = "Duplicado"
	if err := s.CreateMember(dup, now); !errors.Is(err, ErrConflict) {
		t.Errorf("Create duplicado = %v, quiero ErrConflict", err)
	}

	// duplicado en Update: b toma el telegram de a
	b := mkMember(team.ID, 2)
	if err := s.CreateMember(b, now); err != nil {
		t.Fatalf("CreateMember b: %v", err)
	}
	b.TelegramUserID = a.TelegramUserID
	if err := s.UpdateMember(b, now); !errors.Is(err, ErrConflict) {
		t.Errorf("Update duplicado = %v, quiero ErrConflict", err)
	}

	// Update con su propio telegram no es conflicto
	a.Name = "Mismo tg"
	if err := s.UpdateMember(a, now); err != nil {
		t.Errorf("Update mismo telegram: %v", err)
	}

	// mismo telegram en otro equipo sí se permite
	enOtro := mkMember(otro.ID, 1)
	enOtro.TelegramUserID = a.TelegramUserID
	if err := s.CreateMember(enOtro, now); err != nil {
		t.Errorf("Create mismo telegram en otro equipo: %v", err)
	}

	// dos miembros sin telegram en el mismo equipo también (NULL es distinto)
	sinTg1 := mkMember(team.ID, 3)
	sinTg1.TelegramUserID = nil
	sinTg2 := mkMember(team.ID, 4)
	sinTg2.TelegramUserID = nil
	for i, m := range []*Member{sinTg1, sinTg2} {
		if err := s.CreateMember(m, now); err != nil {
			t.Errorf("Create sin telegram #%d: %v", i, err)
		}
	}

	// Create con id explícito duplicado → ErrConflict
	c := mkMember(team.ID, 5)
	c.ID = "idrepetido"
	if err := s.CreateMember(c, now); err != nil {
		t.Fatalf("CreateMember c: %v", err)
	}
	d := mkMember(team.ID, 6)
	d.ID = "idrepetido"
	if err := s.CreateMember(d, now); !errors.Is(err, ErrConflict) {
		t.Errorf("Create id duplicado = %v, quiero ErrConflict", err)
	}
}

// TestMembersCascade: borrar el equipo borra sus miembros (foreign_keys on).
func TestMembersCascade(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	team := mustTeam(t, s, 1)
	otro := mustTeam(t, s, 2)
	now := time.Now()

	creados := []*Member{mkMember(team.ID, 1), mkMember(team.ID, 2)}
	for i, m := range creados {
		if err := s.CreateMember(m, now); err != nil {
			t.Fatalf("CreateMember %d: %v", i, err)
		}
	}
	quedan := mkMember(otro.ID, 9)
	if err := s.CreateMember(quedan, now); err != nil {
		t.Fatalf("CreateMember otro equipo: %v", err)
	}

	if err := s.DeleteTeam(team.ID); err != nil {
		t.Fatalf("DeleteTeam: %v", err)
	}

	members, err := s.ListMembers(team.ID)
	if err != nil {
		t.Fatalf("ListMembers: %v", err)
	}
	if len(members) != 0 {
		t.Errorf("ListMembers tras borrar el equipo = %d miembros, quiero 0", len(members))
	}
	for _, m := range creados {
		if _, err := s.GetMember(m.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("GetMember %s tras cascade = %v, quiero ErrNotFound", m.ID, err)
		}
	}
	// los del otro equipo quedan
	resto, err := s.ListMembers(otro.ID)
	if err != nil {
		t.Fatalf("ListMembers otro: %v", err)
	}
	if len(resto) != 1 || resto[0].ID != quedan.ID {
		t.Errorf("miembros del otro equipo = %+v, quiero %q", resto, quedan.ID)
	}
}

// TestMembersApproverIDs: admin y aprobador entran; observadores y sin
// telegram no. Equipo vacío → mapa vacío, no nil.
func TestMembersApproverIDs(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	team := mustTeam(t, s, 1)
	now := time.Now()

	admin := mkMember(team.ID, 1)
	admin.Role = RoleAdmin
	if err := s.CreateMember(admin, now); err != nil {
		t.Fatalf("CreateMember admin: %v", err)
	}
	aprob := mkMember(team.ID, 2)
	aprob.Role = RoleAprobador
	if err := s.CreateMember(aprob, now); err != nil {
		t.Fatalf("CreateMember aprobador: %v", err)
	}
	obs := mkMember(team.ID, 3)
	obs.Role = RoleObservador
	if err := s.CreateMember(obs, now); err != nil {
		t.Fatalf("CreateMember observador: %v", err)
	}
	sinTg := mkMember(team.ID, 4)
	sinTg.Role = RoleAdmin
	sinTg.TelegramUserID = nil
	if err := s.CreateMember(sinTg, now); err != nil {
		t.Fatalf("CreateMember admin sin tg: %v", err)
	}

	ids, err := s.ApproverIDs(team.ID)
	if err != nil {
		t.Fatalf("ApproverIDs: %v", err)
	}
	if len(ids) != 2 {
		t.Fatalf("ApproverIDs len = %d, quiero 2: %v", len(ids), ids)
	}
	if !ids[*admin.TelegramUserID] || !ids[*aprob.TelegramUserID] {
		t.Errorf("ApproverIDs = %v, quiero admin %d y aprobador %d", ids, *admin.TelegramUserID, *aprob.TelegramUserID)
	}
	if ids[*obs.TelegramUserID] {
		t.Errorf("el observador %d no debe poder responder", *obs.TelegramUserID)
	}

	// equipo sin miembros → mapa vacío, no nil
	vacio := mustTeam(t, s, 2)
	ids, err = s.ApproverIDs(vacio.ID)
	if err != nil {
		t.Fatalf("ApproverIDs vacío: %v", err)
	}
	if ids == nil {
		t.Error("ApproverIDs vacío = nil, quiero mapa vacío")
	}
	if len(ids) != 0 {
		t.Errorf("ApproverIDs vacío len = %d", len(ids))
	}
}

func TestMembersNotFound(t *testing.T) {
	s := openTemp(t)
	defer s.Close()

	if _, err := s.GetMember("noexiste"); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetMember = %v, quiero ErrNotFound", err)
	}
	if err := s.UpdateMember(&Member{ID: "noexiste", Name: "x", Role: RoleAdmin}, time.Now()); !errors.Is(err, ErrNotFound) {
		t.Errorf("UpdateMember = %v, quiero ErrNotFound", err)
	}
	if err := s.DeleteMember("noexiste"); !errors.Is(err, ErrNotFound) {
		t.Errorf("DeleteMember = %v, quiero ErrNotFound", err)
	}
	// ListMembers de un equipo inexistente: vacío, no error
	members, err := s.ListMembers("noexiste")
	if err != nil {
		t.Errorf("ListMembers equipo inexistente: %v", err)
	}
	if len(members) != 0 {
		t.Errorf("ListMembers equipo inexistente len = %d", len(members))
	}
}
