// Tests del chat de equipo (issue #31): un grupo no puede ser el chat de dos
// equipos (ErrChatInUse) y el listado de grupos conocidos para el backoffice
// (solo admin de instancia, filtrado y ordenado, con los asignados marcados).
package admin

import (
	"errors"
	"testing"
	"time"

	"atc/internal/identity"
	"atc/internal/store"
)

func TestChatInUse(t *testing.T) {
	svc, st, tm := newSvc(t) // tm: equipo "equipo" con chat -1001
	instancia := identity.Identity{Admin: true}

	// Crear otro equipo con el chat del primero: ErrChatInUse.
	if _, err := svc.CreateTeam(instancia, "dos", "Dos", "-1001"); !errors.Is(err, ErrChatInUse) {
		t.Errorf("CreateTeam con chat ajeno = %v, quiero ErrChatInUse", err)
	}
	// Con un chat libre sí.
	if _, err := svc.CreateTeam(instancia, "dos", "Dos", "-1002"); err != nil {
		t.Fatalf("CreateTeam con chat libre: %v", err)
	}
	// Sin chat también.
	if _, err := svc.CreateTeam(instancia, "tres", "Tres", ""); err != nil {
		t.Fatalf("CreateTeam sin chat: %v", err)
	}

	// Asignar por update un chat que ya usa otro equipo: ErrChatInUse…
	if _, err := svc.UpdateTeam(instancia, "dos", TeamChanges{ChatID: str("-1001")}); !errors.Is(err, ErrChatInUse) {
		t.Errorf("UpdateTeam a chat ajeno = %v, quiero ErrChatInUse", err)
	}
	// …pero reponer su propio chat no (es el dueño).
	if _, err := svc.UpdateTeam(instancia, "dos", TeamChanges{ChatID: str("-1002")}); err != nil {
		t.Errorf("UpdateTeam a su propio chat: %v", err)
	}
	// Al liberar el chat, otro equipo puede tomarlo.
	if _, err := svc.UpdateTeam(instancia, "equipo", TeamChanges{ChatID: str("")}); err != nil {
		t.Fatalf("limpiar el chat de equipo: %v", err)
	}
	if _, err := svc.UpdateTeam(instancia, "tres", TeamChanges{ChatID: str("-1001")}); err != nil {
		t.Errorf("tomar un chat liberado: %v", err)
	}
	// El chat vacío nunca está "en uso".
	if _, err := svc.UpdateTeam(instancia, "dos", TeamChanges{ChatID: str("")}); err != nil {
		t.Errorf("limpiar el chat de dos: %v", err)
	}
	// El equipo base no se rompió más allá de lo probado.
	if got, err := st.GetTeam(tm.ID); err != nil || got.ChatID != "" {
		t.Fatalf("equipo tras limpiar = %+v, %v", got, err)
	}
}

// Los permisos van antes que la validación del chat: un no-admin no descubre
// si el chat está libre.
func TestChatInUseTrasPermisos(t *testing.T) {
	_, st, tm := newSvc(t)
	if err := st.CreateMember(&store.Member{TeamID: tm.ID, Name: "Obs",
		Role: store.RoleObservador}, t0); err != nil {
		t.Fatal(err)
	}
	obs := identity.Identity{WebUserID: 1, Teams: map[string]string{tm.ID: store.RoleObservador}}
	if _, err := New(st).CreateTeam(obs, "x", "X", "-9999"); !errors.Is(err, identity.ErrForbidden) {
		t.Errorf("CreateTeam sin permiso = %v, quiero ErrForbidden", err)
	}
}

func TestKnownChats(t *testing.T) {
	svc, st, tm := newSvc(t)
	// Grupos vistos, en desorden de antigüedad: el más reciente es -1003.
	seed := []struct {
		id   int64
		typ  string
		when time.Time
	}{
		{-1003, "supergroup", t0.Add(3 * time.Minute)},
		{-1001, "supergroup", t0.Add(1 * time.Minute)},
		{777, "private", t0.Add(9 * time.Minute)},   // el más nuevo, pero no grupo
		{-1002, "group", t0.Add(2 * time.Minute)},   // libre
		{-1004, "channel", t0.Add(4 * time.Minute)}, // no grupo
		{-1005, "group", t0.Add(5 * time.Minute)},   // ya asignado abajo
	}
	for _, c := range seed {
		if err := st.SeeChatAt(c.id, "Chat "+c.typ, c.typ, c.when); err != nil {
			t.Fatal(err)
		}
	}
	// El equipo base ya usa -1001; otro equipo usa -1005.
	if err := st.CreateTeam(&store.Team{Slug: "otro", Name: "Otro", ChatID: "-1005"}, t0); err != nil {
		t.Fatal(err)
	}

	instancia := identity.Identity{Admin: true}
	chats, used, err := svc.KnownChats(instancia)
	if err != nil {
		t.Fatal(err)
	}
	// Grupos (group/supergroup): -1003, -1005, -1002 y -1001. Quedan fuera el
	// privado y el canal.
	if len(chats) != 4 {
		t.Fatalf("grupos = %d (%+v), quiero 4", len(chats), chats)
	}
	// Del más reciente al más viejo (Seen ya ordena por last_seen desc):
	// -1005 (5 min) gana a -1003 (3 min).
	orden := []int64{-1005, -1003, -1002, -1001}
	for i, want := range orden {
		if chats[i].ID != want {
			t.Fatalf("orden[%d] = %d, quiero %d (lista %v)", i, chats[i].ID, want, chats)
		}
	}
	// Los asignados van marcados con el nombre del equipo; los libres, no.
	if used["-1001"] != "Equipo" || used["-1005"] != "Otro" {
		t.Errorf("usados = %v, quiero -1001→Equipo y -1005→Otro", used)
	}
	if used["-1002"] != "" || used["-1003"] != "" {
		t.Errorf("chats libres marcados como usados: %v", used)
	}

	// Solo el admin de instancia ve el listado.
	deEquipo := identity.Identity{WebUserID: 10, Teams: map[string]string{tm.ID: store.RoleAdmin}}
	if _, _, err := svc.KnownChats(deEquipo); !errors.Is(err, identity.ErrForbidden) {
		t.Errorf("KnownChats admin de equipo = %v, quiero ErrForbidden", err)
	}
}

// Un chat con espacios es el mismo chat: no se salta la regla.
func TestChatInUseNormaliza(t *testing.T) {
	svc, _, tm := newSvc(t) // tm usa el chat -1001
	inst := identity.Identity{Admin: true}
	if _, err := svc.CreateTeam(inst, "otro", "Otro", "  "+tm.ChatID+" "); !errors.Is(err, ErrChatInUse) {
		t.Errorf("err = %v, quiero ErrChatInUse", err)
	}
}
