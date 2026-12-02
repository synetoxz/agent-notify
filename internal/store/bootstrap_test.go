package store

import (
	"errors"
	"testing"
	"time"
)

func idsSorted(m map[int64]bool) []int64 {
	out := make([]int64, 0, len(m))
	for id := range m {
		out = append(out, id)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

func TestBootstrapDefaultEmpty(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	now := time.Unix(1700000000, 0)

	approvers := map[int64]bool{42: true, 7: true, 100: true}
	created, err := bootCreated(s, "-1001234567890", approvers, now)
	if err != nil {
		t.Fatalf("BootstrapDefault: %v", err)
	}
	if !created {
		t.Fatal("created = false, quiero true en base vacía")
	}

	team, err := s.GetTeamBySlug("default")
	if err != nil {
		t.Fatalf("GetTeamBySlug: %v", err)
	}
	if team.Name != "Default" || team.ChatID != "-1001234567890" {
		t.Errorf("team = %+v", team)
	}
	if !team.CreatedAt.Equal(now.UTC()) || !team.UpdatedAt.Equal(now.UTC()) {
		t.Errorf("tiempos = %v / %v, quiero %v", team.CreatedAt, team.UpdatedAt, now.UTC())
	}

	got, err := s.ApproverIDs(team.ID)
	if err != nil {
		t.Fatalf("ApproverIDs: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("approvers = %d, quiero 3", len(got))
	}
	for _, id := range idsSorted(approvers) {
		if !got[id] {
			t.Errorf("falta el aprobador %d", id)
		}
	}
}

// bootCreated adapta BootstrapDefault para los tests que solo miran Created.
func bootCreated(s *Store, chatID string, approvers map[int64]bool, now time.Time) (bool, error) {
	r, err := s.BootstrapDefault(chatID, approvers, now)
	return r.Created, err
}

// Segundo arranque con el mismo entorno: no crea ni duplica nada.
func TestBootstrapDefaultIdempotent(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	now := time.Now()
	env := map[int64]bool{7: true, 8: true}
	if _, err := s.BootstrapDefault("-1001234567890", env, now); err != nil {
		t.Fatal(err)
	}
	r, err := s.BootstrapDefault("-1001234567890", env, now)
	if err != nil {
		t.Fatal(err)
	}
	if r != (BootstrapResult{}) {
		t.Errorf("segundo arranque = %+v, quiero sin cambios", r)
	}
	teams, _ := s.ListTeams()
	got, _ := s.ApproverIDs(teams[0].ID)
	if len(teams) != 1 || len(got) != 2 {
		t.Errorf("equipos=%d aprobadores=%d, quiero 1 y 2", len(teams), len(got))
	}
}

// Flujo de instalación: arranca sin chat, luego se agrega el chat al entorno.
func TestBootstrapDefaultFillsChatLater(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	now := time.Now()
	if r, err := s.BootstrapDefault("", nil, now); err != nil || !r.Created {
		t.Fatalf("primer arranque: %+v %v", r, err)
	}
	r, err := s.BootstrapDefault("-1001234567890", nil, now)
	if err != nil || !r.ChatSet || r.Created {
		t.Fatalf("segundo arranque: %+v %v, quiero ChatSet", r, err)
	}
	if tm, _ := s.GetTeamBySlug("default"); tm.ChatID != "-1001234567890" {
		t.Errorf("chat = %q", tm.ChatID)
	}
	// Un chat ya configurado no se sobrescribe desde el entorno.
	r, err = s.BootstrapDefault("-1009999999999", nil, now)
	if err != nil || r.ChatSet {
		t.Fatalf("tercer arranque: %+v %v, no debe cambiar el chat", r, err)
	}
	if tm, _ := s.GetTeamBySlug("default"); tm.ChatID != "-1001234567890" {
		t.Errorf("chat sobrescrito: %q", tm.ChatID)
	}
}

// Ids nuevos en el entorno se agregan; los existentes conservan su rol y
// los que ya no están en el entorno no se borran.
func TestBootstrapDefaultAddsApprovers(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	now := time.Now()
	if _, err := s.BootstrapDefault("-1001234567890", map[int64]bool{7: true, 8: true}, now); err != nil {
		t.Fatal(err)
	}
	tm, _ := s.GetTeamBySlug("default")
	ms, _ := s.ListMembers(tm.ID)
	for _, m := range ms {
		if *m.TelegramUserID == 8 {
			m.Role = RoleObservador
			if err := s.UpdateMember(m, now); err != nil {
				t.Fatal(err)
			}
		}
	}
	r, err := s.BootstrapDefault("-1001234567890", map[int64]bool{8: true, 9: true}, now)
	if err != nil || r.AddedMembers != 1 {
		t.Fatalf("resultado %+v %v, quiero 1 agregado", r, err)
	}
	got, _ := s.ApproverIDs(tm.ID)
	if !got[7] || got[8] || !got[9] || len(got) != 2 {
		t.Errorf("aprobadores = %v, quiero 7 y 9 (8 sigue observador)", got)
	}
	if ms, _ := s.ListMembers(tm.ID); len(ms) != 3 {
		t.Errorf("miembros = %d, quiero 3", len(ms))
	}
}

func TestBootstrapDefaultExistingTeams(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	now := time.Now()

	if err := s.CreateTeam(mkTeam(1), now); err != nil {
		t.Fatalf("CreateTeam: %v", err)
	}
	created, err := bootCreated(s, "-1001234567890", map[int64]bool{7: true}, now)
	if err != nil {
		t.Fatalf("BootstrapDefault: %v", err)
	}
	if created {
		t.Error("created = true con equipos existentes, quiero false")
	}
	if _, err := s.GetTeamBySlug("default"); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetTeamBySlug default = %v, quiero ErrNotFound", err)
	}
}

func TestBootstrapDefaultEmptyChat(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	now := time.Now()

	created, err := bootCreated(s, "", nil, now)
	if err != nil {
		t.Fatalf("BootstrapDefault: %v", err)
	}
	if !created {
		t.Fatal("created = false, quiero true")
	}
	team, err := s.GetTeamBySlug("default")
	if err != nil {
		t.Fatalf("GetTeamBySlug: %v", err)
	}
	if team.ChatID != "" {
		t.Errorf("chat_id = %q, quiero vacío (modo configuración)", team.ChatID)
	}
	if members, err := s.ListMembers(team.ID); err != nil || len(members) != 0 {
		t.Errorf("members = %d, err=%v, quiero 0", len(members), err)
	}
}

func TestBootstrapDefaultKeepsQuestions(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	now := time.Unix(1700000000, 0)

	q := &Question{
		ID:        "pregunta1",
		ChatID:    "-1001234567890",
		HTML:      "¿Sigo?",
		Question:  "¿Sigo?",
		Options:   []string{"Sí", "No"},
		Status:    StatusPending,
		CreatedAt: now,
		ExpiresAt: now.Add(time.Hour),
	}
	if err := s.InsertQuestion(q); err != nil {
		t.Fatalf("InsertQuestion: %v", err)
	}
	if created, err := bootCreated(s, "-1001234567890", map[int64]bool{7: true}, now); err != nil || !created {
		t.Fatalf("BootstrapDefault: created=%v err=%v", created, err)
	}
	got, err := s.GetQuestion("pregunta1")
	if err != nil {
		t.Fatalf("GetQuestion tras bootstrap: %v", err)
	}
	if got.ChatID != q.ChatID || got.Question != "¿Sigo?" || got.Status != StatusPending || len(got.Options) != 2 {
		t.Errorf("GetQuestion = %+v", got)
	}
}

// TestBootstrapDefaultRollback: si algo falla a la mitad (aquí, la validación
// del equipo con chat_id no numérico), no debe quedar nada creado.
func TestBootstrapDefaultRollback(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	now := time.Now()

	if _, err := bootCreated(s, "no-numérico", map[int64]bool{7: true}, now); !errors.Is(err, ErrInvalid) {
		t.Fatalf("BootstrapDefault chat inválido = %v, quiero ErrInvalid", err)
	}
	if _, err := s.GetTeamBySlug("default"); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetTeamBySlug default = %v, quiero ErrNotFound", err)
	}
	if teams, err := s.ListTeams(); err != nil || len(teams) != 0 {
		t.Errorf("ListTeams = %d equipos, err=%v, quiero 0", len(teams), err)
	}
	if members, err := s.ListMembers("x"); err != nil || len(members) != 0 {
		t.Errorf("ListMembers = %d, err=%v, quiero 0", len(members), err)
	}
}
