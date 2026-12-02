package store

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func openTemp(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "test.db"), "")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return s
}

// equipo válido por defecto; slug distinto por i para evitar conflictos.
func mkTeam(i int) *Team {
	return &Team{
		Slug:   fmt.Sprintf("equipo-%d", i),
		Name:   fmt.Sprintf("Equipo %d", i),
		ChatID: "-1001234567890",
	}
}

func TestTeamsCRUD(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	now := time.Unix(1700000000, 0)

	// crear con ID generado
	in := mkTeam(1)
	if err := s.CreateTeam(in, now); err != nil {
		t.Fatalf("CreateTeam: %v", err)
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

	// leer por id y por slug
	got, err := s.GetTeam(in.ID)
	if err != nil {
		t.Fatalf("GetTeam: %v", err)
	}
	if got.Slug != "equipo-1" || got.Name != "Equipo 1" || got.ChatID != "-1001234567890" {
		t.Errorf("GetTeam = %+v", got)
	}
	if !got.CreatedAt.Equal(in.CreatedAt) || !got.UpdatedAt.Equal(in.UpdatedAt) {
		t.Errorf("tiempos leídos = %v / %v, quiero %v / %v", got.CreatedAt, got.UpdatedAt, in.CreatedAt, in.UpdatedAt)
	}
	byslug, err := s.GetTeamBySlug("equipo-1")
	if err != nil {
		t.Fatalf("GetTeamBySlug: %v", err)
	}
	if byslug.ID != in.ID {
		t.Errorf("GetTeamBySlug id = %q, quiero %q", byslug.ID, in.ID)
	}
}

func TestTeamsConflict(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	now := time.Now()

	a := mkTeam(1)
	if err := s.CreateTeam(a, now); err != nil {
		t.Fatalf("CreateTeam a: %v", err)
	}

	// duplicado en Create
	dup := mkTeam(1)
	dup.Slug = "equipo-1"
	err := s.CreateTeam(dup, now)
	if !errors.Is(err, ErrConflict) {
		t.Errorf("Create duplicado = %v, quiero ErrConflict", err)
	}

	// duplicado en Update: cambiar b al slug de a
	b := mkTeam(2)
	if err := s.CreateTeam(b, now); err != nil {
		t.Fatalf("CreateTeam b: %v", err)
	}
	b.Slug = "equipo-1"
	err = s.UpdateTeam(b, now)
	if !errors.Is(err, ErrConflict) {
		t.Errorf("Update duplicado = %v, quiero ErrConflict", err)
	}

	// Update con su propio slug no es conflicto
	a.Slug = "equipo-1"
	a.Name = "Renombrado"
	if err := s.UpdateTeam(a, now.Add(time.Minute)); err != nil {
		t.Errorf("Update mismo slug: %v", err)
	}

	// Create con id explícito duplicado → ErrConflict
	c := mkTeam(3)
	c.ID = "idrepetido"
	if err := s.CreateTeam(c, now); err != nil {
		t.Fatalf("CreateTeam c: %v", err)
	}
	d := mkTeam(4)
	d.ID = "idrepetido"
	d.Slug = "otro-slug"
	if err := s.CreateTeam(d, now); !errors.Is(err, ErrConflict) {
		t.Errorf("Create id duplicado = %v, quiero ErrConflict", err)
	}
}

// TestTeamsConcurrentSameSlug: la restricción UNIQUE decide, no una consulta
// previa; 8 goroutines compiten por el mismo slug y exactamente una gana.
func TestTeamsConcurrentSameSlug(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	now := time.Now()

	for ronda := 0; ronda < 50; ronda++ {
		slug := fmt.Sprintf("ronda-%d", ronda)
		errs := make([]error, 8)
		var wg sync.WaitGroup
		wg.Add(8)
		for i := 0; i < 8; i++ {
			go func(i int) {
				defer wg.Done()
				errs[i] = s.CreateTeam(&Team{Slug: slug, Name: "Equipo"}, now)
			}(i)
		}
		wg.Wait()
		ok := 0
		for _, err := range errs {
			switch {
			case err == nil:
				ok++
			case errors.Is(err, ErrConflict):
				// perdedor esperado
			default:
				t.Fatalf("ronda %d: error inesperado: %v", ronda, err)
			}
		}
		if ok != 1 {
			t.Fatalf("ronda %d: ganadores = %d, quiero 1", ronda, ok)
		}
		if _, err := s.GetTeamBySlug(slug); err != nil {
			t.Fatalf("ronda %d: GetTeamBySlug: %v", ronda, err)
		}
	}
}

func TestTeamsValidation(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	now := time.Now()

	cases := []struct {
		name  string
		mut   func(*Team)
		valid bool
	}{
		{"slug vacío", func(t *Team) { t.Slug = "" }, false},
		{"mayúsculas se normalizan", func(t *Team) { t.Slug = "Ops" }, true},
		{"con espacios se trimea", func(t *Team) { t.Slug = "  ops-2  " }, true},
		{"empieza con guion", func(t *Team) { t.Slug = "-ops" }, false},
		{"41 chars", func(t *Team) { t.Slug = repeatStr("a", 41) }, false},
		{"40 chars ok", func(t *Team) { t.Slug = repeatStr("a", 40) }, true},
		{"no ASCII", func(t *Team) { t.Slug = "equipó" }, false},
		{"name vacío", func(t *Team) { t.Name = "" }, false},
		{"name solo espacios", func(t *Team) { t.Name = "   " }, false},
		{"name 101 runas", func(t *Team) { t.Name = repeatStr("ñ", 101) }, false},
		{"name 100 runas ok", func(t *Team) { t.Name = repeatStr("ñ", 100) }, true},
		{"chat_id no numérico", func(t *Team) { t.ChatID = "abc" }, false},
		{"chat_id negativo ok", func(t *Team) { t.ChatID = "-1001234567890" }, true},
		{"chat_id vacío ok", func(t *Team) { t.ChatID = "" }, true},
	}
	for i, tc := range cases {
		tm := mkTeam(i + 100)
		tc.mut(tm)
		err := s.CreateTeam(tm, now)
		if tc.valid && err != nil {
			t.Errorf("%s: CreateTeam = %v, quiero nil", tc.name, err)
		}
		if !tc.valid {
			if !errors.Is(err, ErrInvalid) {
				t.Errorf("%s: CreateTeam = %v, quiero ErrInvalid", tc.name, err)
			}
			continue
		}
		// verificar normalización al leer
		got, err := s.GetTeamBySlug(tm.Slug)
		if err != nil {
			t.Errorf("%s: GetTeamBySlug: %v", tc.name, err)
			continue
		}
		if got.Name != tm.Name {
			t.Errorf("%s: name = %q, quiero %q", tc.name, got.Name, tm.Name)
		}
	}

	// Update valida igual
	bad := mkTeam(200)
	if err := s.CreateTeam(bad, now); err != nil {
		t.Fatalf("CreateTeam: %v", err)
	}
	bad.ChatID = "abc"
	if err := s.UpdateTeam(bad, now); !errors.Is(err, ErrInvalid) {
		t.Errorf("Update chat_id inválido = %v, quiero ErrInvalid", err)
	}
}

func repeatStr(s string, n int) string {
	out := ""
	for i := 0; i < n; i++ {
		out += s
	}
	return out
}

func TestTeamsList(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	now := time.Now()

	// vacío: slice no nil
	teams, err := s.ListTeams()
	if err != nil {
		t.Fatalf("ListTeams: %v", err)
	}
	if teams == nil {
		t.Error("ListTeams vacío = nil, quiero slice vacío")
	}
	if len(teams) != 0 {
		t.Errorf("ListTeams vacío len = %d", len(teams))
	}

	// ordenado por slug
	for _, i := range []int{3, 1, 2} {
		if err := s.CreateTeam(mkTeam(i), now); err != nil {
			t.Fatalf("CreateTeam %d: %v", i, err)
		}
	}
	teams, err = s.ListTeams()
	if err != nil {
		t.Fatalf("ListTeams: %v", err)
	}
	want := []string{"equipo-1", "equipo-2", "equipo-3"}
	for i, got := range teams {
		if got.Slug != want[i] {
			t.Errorf("teams[%d].slug = %q, quiero %q", i, got.Slug, want[i])
		}
	}
}

func TestTeamsUpdateKeepsCreatedAt(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	created := time.Unix(1700000000, 0)

	tm := mkTeam(1)
	if err := s.CreateTeam(tm, created); err != nil {
		t.Fatalf("CreateTeam: %v", err)
	}
	later := created.Add(time.Hour)
	tm.Slug = "equipo-nuevo"
	tm.Name = "Nuevo nombre"
	tm.ChatID = ""
	if err := s.UpdateTeam(tm, later); err != nil {
		t.Fatalf("UpdateTeam: %v", err)
	}
	got, err := s.GetTeam(tm.ID)
	if err != nil {
		t.Fatalf("GetTeam: %v", err)
	}
	if got.Slug != "equipo-nuevo" || got.Name != "Nuevo nombre" || got.ChatID != "" {
		t.Errorf("campos tras Update = %+v", got)
	}
	if !got.CreatedAt.Equal(created.UTC()) {
		t.Errorf("CreatedAt cambió: %v", got.CreatedAt)
	}
	if !got.UpdatedAt.Equal(later.UTC()) {
		t.Errorf("UpdatedAt = %v, quiero %v", got.UpdatedAt, later.UTC())
	}
	// el slug viejo ya no existe
	if _, err := s.GetTeamBySlug("equipo-1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetTeamBySlug viejo = %v, quiero ErrNotFound", err)
	}
}

func TestTeamsNotFound(t *testing.T) {
	s := openTemp(t)
	defer s.Close()

	if _, err := s.GetTeam("noexiste"); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetTeam = %v, quiero ErrNotFound", err)
	}
	if _, err := s.GetTeamBySlug("noexiste"); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetTeamBySlug = %v, quiero ErrNotFound", err)
	}
	if err := s.UpdateTeam(&Team{ID: "noexiste", Slug: "x", Name: "y"}, time.Now()); !errors.Is(err, ErrNotFound) {
		t.Errorf("UpdateTeam = %v, quiero ErrNotFound", err)
	}
	if err := s.DeleteTeam("noexiste"); !errors.Is(err, ErrNotFound) {
		t.Errorf("DeleteTeam = %v, quiero ErrNotFound", err)
	}
}

func TestTeamsDelete(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	now := time.Now()

	tm := mkTeam(1)
	if err := s.CreateTeam(tm, now); err != nil {
		t.Fatalf("CreateTeam: %v", err)
	}
	if err := s.DeleteTeam(tm.ID); err != nil {
		t.Fatalf("DeleteTeam: %v", err)
	}
	if _, err := s.GetTeam(tm.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetTeam tras Delete = %v, quiero ErrNotFound", err)
	}
}

func TestTeamsReopen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	now := time.Unix(1700000000, 0)

	s, err := Open(path, "")
	if err != nil {
		t.Fatalf("Open 1: %v", err)
	}
	tm := mkTeam(1)
	if err := s.CreateTeam(tm, now); err != nil {
		t.Fatalf("CreateTeam: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// reabrir: el schema es idempotente y los datos siguen
	s2, err := Open(path, "")
	if err != nil {
		t.Fatalf("Open 2: %v", err)
	}
	defer s2.Close()
	got, err := s2.GetTeamBySlug("equipo-1")
	if err != nil {
		t.Fatalf("GetTeamBySlug tras reabrir: %v", err)
	}
	if got.ID != tm.ID || got.Name != "Equipo 1" {
		t.Errorf("tras reabrir = %+v, quiero id %q", got, tm.ID)
	}
}
