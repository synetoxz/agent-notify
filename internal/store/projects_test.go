package store

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

// proyecto válido por defecto; nombre distinto por i para evitar conflictos.
func mkProject(teamID string, i int) *Project {
	return &Project{
		TeamID: teamID,
		Name:   fmt.Sprintf("proyecto-%d", i),
		Topic:  fmt.Sprintf("tema-%d", i),
	}
}

func createTeamFor(t *testing.T, s *Store, i int) *Team {
	t.Helper()
	tm := mkTeam(i)
	if err := s.CreateTeam(tm, time.Now()); err != nil {
		t.Fatalf("CreateTeam %d: %v", i, err)
	}
	return tm
}

func TestProjectsCRUD(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	now := time.Unix(1700000000, 0)
	tm := createTeamFor(t, s, 1)

	// crear con ID generado
	in := mkProject(tm.ID, 1)
	if err := s.CreateProject(in, now); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	if len(in.ID) != 10 {
		t.Errorf("ID generado = %q, quiero 10 chars", in.ID)
	}
	if !in.CreatedAt.Equal(now.UTC()) || !in.UpdatedAt.Equal(now.UTC()) {
		t.Errorf("tiempos = %v / %v, quiero %v", in.CreatedAt, in.UpdatedAt, now.UTC())
	}

	// leer por id
	got, err := s.GetProject(in.ID)
	if err != nil {
		t.Fatalf("GetProject: %v", err)
	}
	if got.TeamID != tm.ID || got.Name != "proyecto-1" || got.Topic != "tema-1" {
		t.Errorf("GetProject = %+v", got)
	}
	if !got.CreatedAt.Equal(in.CreatedAt) || !got.UpdatedAt.Equal(in.UpdatedAt) {
		t.Errorf("tiempos leídos = %v / %v, quiero %v / %v", got.CreatedAt, got.UpdatedAt, in.CreatedAt, in.UpdatedAt)
	}

	// update
	in.Topic = "tema-nuevo"
	if err := s.UpdateProject(in, now.Add(time.Minute)); err != nil {
		t.Fatalf("UpdateProject: %v", err)
	}
	got, err = s.GetProject(in.ID)
	if err != nil {
		t.Fatalf("GetProject tras update: %v", err)
	}
	if got.Topic != "tema-nuevo" || got.Name != "proyecto-1" || got.TeamID != tm.ID {
		t.Errorf("tras update = %+v", got)
	}
	if !got.CreatedAt.Equal(now.UTC()) {
		t.Errorf("CreatedAt cambió: %v", got.CreatedAt)
	}
	if !got.UpdatedAt.Equal(now.Add(time.Minute).UTC()) {
		t.Errorf("UpdatedAt = %v, quiero %v", got.UpdatedAt, now.Add(time.Minute).UTC())
	}

	// listado por equipo, ordenado por nombre
	if err := s.CreateProject(mkProject(tm.ID, 2), now); err != nil {
		t.Fatalf("CreateProject 2: %v", err)
	}
	list, err := s.ListProjects(tm.ID)
	if err != nil {
		t.Fatalf("ListProjects: %v", err)
	}
	if len(list) != 2 || list[0].Name != "proyecto-1" || list[1].Name != "proyecto-2" {
		t.Errorf("ListProjects = %+v", list)
	}

	// delete
	if err := s.DeleteProject(in.ID); err != nil {
		t.Fatalf("DeleteProject: %v", err)
	}
	if _, err := s.GetProject(in.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetProject tras Delete = %v, quiero ErrNotFound", err)
	}

	// not found en el resto
	if _, err := s.GetProject("noexiste"); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetProject = %v, quiero ErrNotFound", err)
	}
	if err := s.DeleteProject("noexiste"); !errors.Is(err, ErrNotFound) {
		t.Errorf("DeleteProject = %v, quiero ErrNotFound", err)
	}
	if err := s.UpdateProject(&Project{ID: "noexiste", TeamID: tm.ID, Name: "x"}, now); !errors.Is(err, ErrNotFound) {
		t.Errorf("UpdateProject = %v, quiero ErrNotFound", err)
	}
}

func TestProjectsValidation(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	now := time.Now()
	tm := createTeamFor(t, s, 1)

	cases := []struct {
		name string
		mut  func(*Project)
	}{
		{"team_id vacío", func(p *Project) { p.TeamID = "" }},
		{"name vacío", func(p *Project) { p.Name = "" }},
		{"name solo espacios", func(p *Project) { p.Name = "   " }},
		{"name 101 runas", func(p *Project) { p.Name = repeatStr("ñ", 101) }},
		{"topic 101 runas", func(p *Project) { p.Topic = repeatStr("ñ", 101) }},
	}
	for i, tc := range cases {
		p := mkProject(tm.ID, i+100)
		tc.mut(p)
		if err := s.CreateProject(p, now); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: CreateProject = %v, quiero ErrInvalid", tc.name, err)
		}
	}

	// normales ok, se guardan normalizados
	p := mkProject(tm.ID, 300)
	p.Name = "  Proyecto-300 "
	p.Topic = "  tema  "
	if err := s.CreateProject(p, now); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	got, err := s.GetProject(p.ID)
	if err != nil {
		t.Fatalf("GetProject: %v", err)
	}
	if got.Name != "proyecto-300" {
		t.Errorf("name = %q, quiero %q", got.Name, "proyecto-300")
	}
	if got.Topic != "tema" {
		t.Errorf("topic = %q, quiero %q", got.Topic, "tema")
	}
}

func TestProjectsDuplicate(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	now := time.Now()
	tm := createTeamFor(t, s, 1)

	if err := s.CreateProject(mkProject(tm.ID, 1), now); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	// mismo nombre exacto → ErrConflict
	err := s.CreateProject(mkProject(tm.ID, 1), now)
	if !errors.Is(err, ErrConflict) {
		t.Errorf("duplicado exacto = %v, quiero ErrConflict", err)
	}

	// el nombre se compara normalizado: mayúsculas y espacios no lo esquivan
	dup := mkProject(tm.ID, 1)
	dup.Name = "  Proyecto-1 "
	if err := s.CreateProject(dup, now); !errors.Is(err, ErrConflict) {
		t.Errorf("duplicado normalizado = %v, quiero ErrConflict", err)
	}

	// duplicado en Update: renombrar otro proyecto al nombre existente
	otro := mkProject(tm.ID, 2)
	if err := s.CreateProject(otro, now); err != nil {
		t.Fatalf("CreateProject otro: %v", err)
	}
	otro.Name = "proyecto-1"
	if err := s.UpdateProject(otro, now); !errors.Is(err, ErrConflict) {
		t.Errorf("Update duplicado = %v, quiero ErrConflict", err)
	}

	// update al mismo nombre propio no es conflicto
	otro.Name = "proyecto-2"
	if err := s.UpdateProject(otro, now); err != nil {
		t.Errorf("Update mismo nombre: %v", err)
	}
}

func TestProjectsSameNameDifferentTeams(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	now := time.Now()
	t1 := createTeamFor(t, s, 1)
	t2 := createTeamFor(t, s, 2)

	a := mkProject(t1.ID, 1)
	if err := s.CreateProject(a, now); err != nil {
		t.Fatalf("CreateProject a: %v", err)
	}
	b := mkProject(t2.ID, 1)
	if err := s.CreateProject(b, now); err != nil {
		t.Fatalf("CreateProject b (mismo nombre, otro equipo): %v", err)
	}
	if a.ID == b.ID {
		t.Errorf("IDs repetidos: %q", a.ID)
	}

	// listado sin filtro los trae a ambos
	list, err := s.ListProjects("")
	if err != nil {
		t.Fatalf("ListProjects: %v", err)
	}
	if len(list) != 2 {
		t.Errorf("ListProjects len = %d, quiero 2", len(list))
	}
	// y con filtro solo uno por equipo
	for _, tm := range []*Team{t1, t2} {
		list, err := s.ListProjects(tm.ID)
		if err != nil {
			t.Fatalf("ListProjects %s: %v", tm.Slug, err)
		}
		if len(list) != 1 || list[0].TeamID != tm.ID {
			t.Errorf("ListProjects %s = %+v", tm.Slug, list)
		}
	}
}

func TestProjectsCascade(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	now := time.Now()
	tm := createTeamFor(t, s, 1)

	p := mkProject(tm.ID, 1)
	if err := s.CreateProject(p, now); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	if err := s.DeleteTeam(tm.ID); err != nil {
		t.Fatalf("DeleteTeam: %v", err)
	}
	if _, err := s.GetProject(p.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("proyecto tras borrar el equipo = %v, quiero ErrNotFound", err)
	}
	list, err := s.ListProjects("")
	if err != nil {
		t.Fatalf("ListProjects: %v", err)
	}
	if len(list) != 0 {
		t.Errorf("ListProjects len = %d, quiero 0", len(list))
	}
}

func TestProjectsTeamNotFound(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	now := time.Now()

	// crear contra un equipo que no existe → ErrInvalid (FK)
	p := mkProject("noexiste", 1)
	if err := s.CreateProject(p, now); !errors.Is(err, ErrInvalid) {
		t.Errorf("CreateProject equipo inexistente = %v, quiero ErrInvalid", err)
	}

	// update que manda el proyecto a un equipo inexistente → ErrInvalid
	tm := createTeamFor(t, s, 1)
	ok := mkProject(tm.ID, 1)
	if err := s.CreateProject(ok, now); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	ok.TeamID = "noexiste"
	if err := s.UpdateProject(ok, now); !errors.Is(err, ErrInvalid) {
		t.Errorf("UpdateProject equipo inexistente = %v, quiero ErrInvalid", err)
	}
}

func TestProjectRoute(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	now := time.Now()
	t1 := createTeamFor(t, s, 1)
	t2 := createTeamFor(t, s, 2)

	// proyecto con tema
	ck := &Project{TeamID: t1.ID, Name: "Checkout", Topic: "tema-checkout"}
	if err := s.CreateProject(ck, now); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	// proyecto sin tema (default "")
	if err := s.CreateProject(&Project{TeamID: t1.ID, Name: "web"}, now); err != nil {
		t.Fatalf("CreateProject web: %v", err)
	}
	// mismo nombre en el otro equipo, con otro tema
	if err := s.CreateProject(&Project{TeamID: t2.ID, Name: "checkout", Topic: "tema-otro"}, now); err != nil {
		t.Fatalf("CreateProject t2: %v", err)
	}

	// match exacto
	topic, found, err := s.ProjectRoute(t1.ID, "checkout")
	if err != nil || !found || topic != "tema-checkout" {
		t.Errorf("ProjectRoute = %q, %v, %v; quiero tema-checkout, true, nil", topic, found, err)
	}

	// match normalizado: mayúsculas y espacios
	topic, found, err = s.ProjectRoute(t1.ID, "  CHECKOUT ")
	if err != nil || !found || topic != "tema-checkout" {
		t.Errorf("ProjectRoute normalizado = %q, %v, %v; quiero tema-checkout, true, nil", topic, found, err)
	}

	// sin tema: match pero topic vacío
	topic, found, err = s.ProjectRoute(t1.ID, "web")
	if err != nil || !found || topic != "" {
		t.Errorf("ProjectRoute web = %q, %v, %v; quiero empty, true, nil", topic, found, err)
	}

	// el tema del otro equipo no se cruza
	topic, found, err = s.ProjectRoute(t2.ID, "checkout")
	if err != nil || !found || topic != "tema-otro" {
		t.Errorf("ProjectRoute t2 = %q, %v, %v; quiero tema-otro, true, nil", topic, found, err)
	}

	// sin match en el equipo
	topic, found, err = s.ProjectRoute(t2.ID, "web")
	if err != nil || found || topic != "" {
		t.Errorf("ProjectRoute sin match = %q, %v, %v; quiero empty, false, nil", topic, found, err)
	}

	// nombre vacío tampoco matchea
	if _, found, err := s.ProjectRoute(t1.ID, "   "); err != nil || found {
		t.Errorf("ProjectRoute nombre vacío = %v, %v; quiero false, nil", found, err)
	}

	// tras borrar el proyecto, ya no matchea
	if err := s.DeleteProject(ck.ID); err != nil {
		t.Fatalf("DeleteProject: %v", err)
	}
	if _, found, err := s.ProjectRoute(t1.ID, "checkout"); err != nil || found {
		t.Errorf("ProjectRoute tras borrar = %v, %v; quiero false, nil", found, err)
	}
}
