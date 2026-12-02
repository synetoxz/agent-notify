package store

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// Una base de la versión anterior (questions sin team_id) se migra al abrir:
// la columna se agrega, la pregunta sigue legible y el bootstrap la adopta.
func TestMigrateQuestionsTeamID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	// Esquema de questions tal como estaba antes de los equipos.
	_, err = db.Exec(`CREATE TABLE questions (
  id TEXT PRIMARY KEY, chat_id TEXT NOT NULL, thread_id INTEGER NOT NULL DEFAULT 0,
  message_id INTEGER NOT NULL DEFAULT 0, prompt_msg_id INTEGER NOT NULL DEFAULT 0,
  html TEXT NOT NULL DEFAULT '', question TEXT NOT NULL, options TEXT NOT NULL DEFAULT '[]',
  allow_text INTEGER NOT NULL DEFAULT 0, agent TEXT NOT NULL DEFAULT '', project TEXT NOT NULL DEFAULT '',
  host TEXT NOT NULL DEFAULT '', topic TEXT NOT NULL DEFAULT '', status TEXT NOT NULL,
  answer_option INTEGER, answer_text TEXT, answered_by_id INTEGER, answered_by_name TEXT,
  answered_at INTEGER, acked_at INTEGER, created_at INTEGER NOT NULL, expires_at INTEGER NOT NULL);
INSERT INTO questions(id, chat_id, question, status, created_at, expires_at)
  VALUES('viejo', '-1001', '¿Sigue ahí?', 'answered', 1, 2);`)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()

	for round := 0; round < 2; round++ { // la segunda apertura no debe volver a migrar
		s, err := Open(path, "")
		if err != nil {
			t.Fatalf("Open (vuelta %d): %v", round, err)
		}
		q, err := s.GetQuestion("viejo")
		if err != nil {
			t.Fatalf("GetQuestion: %v", err)
		}
		if round == 0 {
			if q.TeamID != "" {
				t.Errorf("team_id inicial = %q, quiero vacío", q.TeamID)
			}
			r, err := s.BootstrapDefault("-1001", map[int64]bool{7: true}, time.Now())
			if err != nil || r.Adopted != 1 {
				t.Fatalf("bootstrap: %+v %v, quiero 1 adoptada", r, err)
			}
		} else {
			tm, _ := s.GetTeamBySlug("default")
			if q.TeamID != tm.ID {
				t.Errorf("team_id = %q, quiero default %q", q.TeamID, tm.ID)
			}
		}
		s.Close()
	}
}

// Los temas de la tabla anterior se copian al chat de default, también cuando
// el chat llega después (modo configuración), sin pisar los ya existentes.
func TestBootstrapCopiesLegacyTopics(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	if err := s.Set("deploys", 24); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if r, err := s.BootstrapDefault("", nil, now); err != nil || r.TopicsCopied != 0 {
		t.Fatalf("sin chat: %+v %v, no debe copiar", r, err)
	}
	r, err := s.BootstrapDefault("-1001", nil, now)
	if err != nil || r.TopicsCopied != 1 {
		t.Fatalf("con chat: %+v %v, quiero 1 copiado", r, err)
	}
	if id, ok := s.TopicID("-1001", "deploys"); !ok || id != 24 {
		t.Errorf("TopicID = %d %v, quiero 24", id, ok)
	}
	// Un tema recreado después no se pisa con el viejo.
	if err := s.SetTopic("-1001", "deploys", 99); err != nil {
		t.Fatal(err)
	}
	if r, err := s.BootstrapDefault("-1001", nil, now); err != nil || r.TopicsCopied != 0 {
		t.Fatalf("tercer arranque: %+v %v", r, err)
	}
	if id, _ := s.TopicID("-1001", "deploys"); id != 99 {
		t.Errorf("TopicID = %d, quiero 99 (no se pisa)", id)
	}
}
