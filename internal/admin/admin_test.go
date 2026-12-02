// Tests de la autorización central de admin: qué puede hacer cada rol.
package admin

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"atc/internal/identity"
	"atc/internal/store"
)

var t0 = time.Unix(1_800_000_000, 0)

func newSvc(t *testing.T) (*Service, *store.Store, *store.Team) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	tm := &store.Team{Slug: "equipo", Name: "Equipo", ChatID: "-1001"}
	if err := st.CreateTeam(tm, t0); err != nil {
		t.Fatal(err)
	}
	return New(st), st, tm
}

func TestMatrizDePermisos(t *testing.T) {
	svc, st, tm := newSvc(t)

	mkMember := func(tg int64, role string) {
		t.Helper()
		if err := st.CreateMember(&store.Member{TeamID: tm.ID, Name: "m", TelegramUserID: &tg, Role: role}, t0); err != nil {
			t.Fatal(err)
		}
	}
	mkMember(10, store.RoleAdmin)
	mkMember(20, store.RoleAprobador)
	mkMember(30, store.RoleObservador)

	instancia := identity.Identity{Admin: true, WebUserID: 1, Teams: map[string]string{}}
	deEquipo := identity.Identity{WebUserID: 10, Teams: map[string]string{tm.ID: store.RoleAdmin}}
	aprobador := identity.Identity{WebUserID: 20, Teams: map[string]string{tm.ID: store.RoleAprobador}}
	observador := identity.Identity{WebUserID: 30, Teams: map[string]string{tm.ID: store.RoleObservador}}
	ajeno := identity.Identity{WebUserID: 99, Teams: map[string]string{"otro": store.RoleAdmin}}

	// Ver el equipo: miembros sí, ajeno → ErrNotFound (404).
	for _, id := range []identity.Identity{instancia, deEquipo, aprobador, observador} {
		if _, err := svc.Team(id, "equipo"); err != nil {
			t.Errorf("Team %v: %v", id.WebUserID, err)
		}
	}
	if _, err := svc.Team(ajeno, "equipo"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Team ajeno = %v, quiero ErrNotFound", err)
	}

	// Administrar (mutaciones de equipo): solo admin de equipo o instancia.
	for _, id := range []identity.Identity{instancia, deEquipo} {
		if _, err := svc.AddMember(id, "equipo", "x", nil, store.RoleObservador); err != nil {
			t.Errorf("AddMember %v: %v", id.WebUserID, err)
		}
	}
	for _, id := range []identity.Identity{aprobador, observador, ajeno} {
		_, err := svc.AddMember(id, "equipo", "x", nil, store.RoleObservador)
		switch id.WebUserID {
		case 99:
			if !errors.Is(err, store.ErrNotFound) {
				t.Errorf("AddMember ajeno = %v, quiero ErrNotFound", err)
			}
		default:
			if !errors.Is(err, identity.ErrForbidden) {
				t.Errorf("AddMember %v = %v, quiero ErrForbidden", id.WebUserID, err)
			}
		}
	}

	// Crear/borrar/configurar equipos: solo instancia.
	if _, err := svc.CreateTeam(aprobador, "nuevo", "Nuevo", ""); !errors.Is(err, identity.ErrForbidden) {
		t.Errorf("CreateTeam aprobador = %v", err)
	}
	if _, err := svc.CreateTeam(instancia, "nuevo", "Nuevo", ""); err != nil {
		t.Errorf("CreateTeam instancia: %v", err)
	}
	if _, err := svc.UpdateTeam(deEquipo, "equipo", TeamChanges{Name: str("Otro")}); !errors.Is(err, identity.ErrForbidden) {
		t.Errorf("UpdateTeam admin de equipo = %v, quiero ErrForbidden", err)
	}
	if err := svc.DeleteTeam(deEquipo, "equipo"); !errors.Is(err, identity.ErrForbidden) {
		t.Errorf("DeleteTeam admin de equipo = %v", err)
	}

	// Llaves y proyectos: mismos permisos que miembros.
	if _, _, err := svc.CreateKey(aprobador, "equipo", "bot", []string{"notify"}); !errors.Is(err, identity.ErrForbidden) {
		t.Errorf("CreateKey aprobador = %v", err)
	}
	if _, _, err := svc.CreateKey(deEquipo, "equipo", "bot", []string{"notify"}); err != nil {
		t.Errorf("CreateKey admin de equipo: %v", err)
	}
	if err := svc.RevokeKey(aprobador, "nope"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("RevokeKey aprobador (llave inexistente) = %v", err)
	}
}

func str(v string) *string { return &v }

// El último admin del equipo no se puede degradar ni quitar.
func TestUltimoAdminProtegido(t *testing.T) {
	svc, st, tm := newSvc(t)
	tg := int64(7)
	m := &store.Member{TeamID: tm.ID, Name: "Único", TelegramUserID: &tg, Role: store.RoleAdmin}
	if err := st.CreateMember(m, t0); err != nil {
		t.Fatal(err)
	}
	// El propio admin del equipo (por la web) no puede dejarlo sin admins.
	equipo := identity.Identity{WebUserID: tg, Teams: map[string]string{tm.ID: store.RoleAdmin}}
	if _, err := svc.UpdateMember(equipo, m.ID, MemberChanges{Role: str(store.RoleObservador)}); !errors.Is(err, ErrLastAdmin) {
		t.Errorf("degradar último admin = %v, quiero ErrLastAdmin", err)
	}
	if err := svc.RemoveMember(equipo, m.ID); !errors.Is(err, ErrLastAdmin) {
		t.Errorf("quitar último admin = %v, quiero ErrLastAdmin", err)
	}
	// Editar otros campos del último admin sí se puede.
	if _, err := svc.UpdateMember(equipo, m.ID, MemberChanges{Name: str("Renombrado")}); err != nil {
		t.Errorf("renombrar al último admin: %v", err)
	}
	// Con otro admin, sí puede degradarse.
	if err := st.CreateMember(&store.Member{TeamID: tm.ID, Name: "Dos", Role: store.RoleAdmin}, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateMember(equipo, m.ID, MemberChanges{Role: str(store.RoleObservador)}); err != nil {
		t.Errorf("degradar con otro admin: %v", err)
	}
}

// El admin de instancia no tiene la restricción (igual que el API con token
// admin antes del refactor).
func TestUltimoAdminInstanciaSinRestriccion(t *testing.T) {
	svc, st, tm := newSvc(t)
	m := &store.Member{TeamID: tm.ID, Name: "Único", Role: store.RoleAdmin}
	if err := st.CreateMember(m, t0); err != nil {
		t.Fatal(err)
	}
	instancia := identity.Identity{Admin: true}
	if _, err := svc.UpdateMember(instancia, m.ID, MemberChanges{Role: str(store.RoleObservador)}); err != nil {
		t.Errorf("instancia degrada al último admin: %v", err)
	}
	if err := svc.RemoveMember(instancia, m.ID); err != nil {
		t.Errorf("instancia quita al último admin: %v", err)
	}
}

// Un equipo sin admins (el default del arranque solo tiene aprobadores) se
// puede editar: la regla solo aplica al degradar a un admin.
func TestEquipoSinAdminsEditable(t *testing.T) {
	svc, st, tm := newSvc(t)
	m := &store.Member{TeamID: tm.ID, Name: "Aprobador", Role: store.RoleAprobador}
	if err := st.CreateMember(m, t0); err != nil {
		t.Fatal(err)
	}
	instancia := identity.Identity{Admin: true}
	if _, err := svc.UpdateMember(instancia, m.ID, MemberChanges{Name: str("Otro nombre")}); err != nil {
		t.Errorf("editar aprobador en equipo sin admins: %v", err)
	}
	if _, err := svc.UpdateMember(instancia, m.ID, MemberChanges{Role: str(store.RoleObservador)}); err != nil {
		t.Errorf("cambiar rol en equipo sin admins: %v", err)
	}
}

// El default no se borra ni cambia de slug; su nombre y chat sí.
func TestDefaultProtegido(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	// El default debe existir antes de que haya otros equipos (el bootstrap
	// no lo crea si ya hay equipos y ninguno es default).
	if _, err := st.BootstrapDefault("-1001", nil, t0); err != nil {
		t.Fatal(err)
	}
	svc := New(st)
	instancia := identity.Identity{Admin: true, WebUserID: 1, Teams: map[string]string{}}

	if err := svc.DeleteTeam(instancia, "default"); !errors.Is(err, ErrDefaultProtected) {
		t.Errorf("borrar default = %v", err)
	}
	otro := "otro"
	if _, err := svc.UpdateTeam(instancia, "default", TeamChanges{Slug: &otro}); !errors.Is(err, ErrDefaultProtected) {
		t.Errorf("renombrar default = %v", err)
	}
	nombre := "Laboratorio"
	if _, err := svc.UpdateTeam(instancia, "default", TeamChanges{Name: &nombre, ChatID: str("-1002")}); err != nil {
		t.Errorf("cambiar nombre/chat de default: %v", err)
	}
	if tm, err := st.GetTeamBySlug("default"); err != nil || tm.Slug != "default" || tm.Name != "Laboratorio" {
		t.Fatalf("default = %+v %v", tm, err)
	}
}

// ListTeams: el admin de instancia ve todo; un usuario web solo lo suyo.
func TestListTeamsPorRol(t *testing.T) {
	svc, st, tm := newSvc(t)
	if err := st.CreateTeam(&store.Team{Slug: "otro", Name: "Otro"}, t0); err != nil {
		t.Fatal(err)
	}
	instancia := identity.Identity{Admin: true, WebUserID: 1, Teams: map[string]string{}}
	miembro := identity.Identity{WebUserID: 20, Teams: map[string]string{tm.ID: store.RoleAprobador}}

	if ts, err := svc.ListTeams(instancia); err != nil || len(ts) != 2 {
		t.Fatalf("instancia = %v, %v", ts, err)
	}
	ts, err := svc.ListTeams(miembro)
	if err != nil || len(ts) != 1 || ts[0].Slug != "equipo" {
		t.Fatalf("miembro = %v, %v", ts, err)
	}
}
