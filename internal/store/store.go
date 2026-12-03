// Package store persiste el estado en SQLite (Go puro, sin cgo): temas,
// preguntas y respuestas, el offset de getUpdates y los chats/usuarios vistos.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

var ErrNotFound = errors.New("no encontrado")

type Store struct{ db *sql.DB }

const schema = `
CREATE TABLE IF NOT EXISTS topics (
  name      TEXT PRIMARY KEY,
  thread_id INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS kv (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS questions (
  id               TEXT PRIMARY KEY,
  chat_id          TEXT NOT NULL,
  thread_id        INTEGER NOT NULL DEFAULT 0,
  message_id       INTEGER NOT NULL DEFAULT 0,
  prompt_msg_id    INTEGER NOT NULL DEFAULT 0,
  html             TEXT NOT NULL DEFAULT '',
  question         TEXT NOT NULL,
  options          TEXT NOT NULL DEFAULT '[]',
  allow_text       INTEGER NOT NULL DEFAULT 0,
  agent            TEXT NOT NULL DEFAULT '',
  project          TEXT NOT NULL DEFAULT '',
  host             TEXT NOT NULL DEFAULT '',
  topic            TEXT NOT NULL DEFAULT '',
  status           TEXT NOT NULL,
  answer_option    INTEGER,
  answer_text      TEXT,
  answered_by_id   INTEGER,
  answered_by_name TEXT,
  answered_via     TEXT NOT NULL DEFAULT '',
  answered_at      INTEGER,
  acked_at         INTEGER,
  created_at       INTEGER NOT NULL,
  expires_at       INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS questions_status ON questions(status, expires_at);
CREATE INDEX IF NOT EXISTS questions_msg ON questions(chat_id, message_id);
CREATE INDEX IF NOT EXISTS questions_prompt ON questions(chat_id, prompt_msg_id);
CREATE TABLE IF NOT EXISTS seen_chats (
  id INTEGER PRIMARY KEY, title TEXT, type TEXT, last_seen INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS seen_users (
  id INTEGER PRIMARY KEY, name TEXT, username TEXT, last_seen INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS teams (
  id         TEXT PRIMARY KEY,
  slug       TEXT NOT NULL UNIQUE,
  name       TEXT NOT NULL,
  chat_id    TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS members (
  id               TEXT PRIMARY KEY,
  team_id          TEXT NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
  name             TEXT NOT NULL,
  telegram_user_id INTEGER,
  role             TEXT NOT NULL,
  created_at       INTEGER NOT NULL,
  updated_at       INTEGER NOT NULL,
  UNIQUE(team_id, telegram_user_id)
);
CREATE TABLE IF NOT EXISTS projects (
  id         TEXT PRIMARY KEY,
  team_id    TEXT NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
  name       TEXT NOT NULL,
  topic      TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  UNIQUE(team_id, name)
);
CREATE TABLE IF NOT EXISTS agent_keys (
  id           TEXT PRIMARY KEY,
  team_id      TEXT NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
  name         TEXT NOT NULL,
  prefix       TEXT NOT NULL,
  hash         BLOB NOT NULL UNIQUE,
  scopes       TEXT NOT NULL,
  created_at   INTEGER NOT NULL,
  last_used_at INTEGER,
  revoked_at   INTEGER
);
CREATE INDEX IF NOT EXISTS agent_keys_team ON agent_keys(team_id);
CREATE TABLE IF NOT EXISTS chat_topics (
  chat_id   TEXT NOT NULL,
  name      TEXT NOT NULL,
  thread_id INTEGER NOT NULL,
  PRIMARY KEY (chat_id, name)
);
CREATE TABLE IF NOT EXISTS login_codes (
  id               TEXT PRIMARY KEY,
  telegram_user_id INTEGER NOT NULL,
  code_hash        BLOB NOT NULL,
  browser_hash     BLOB NOT NULL,
  attempts         INTEGER NOT NULL DEFAULT 0,
  created_at       INTEGER NOT NULL,
  expires_at       INTEGER NOT NULL,
  used_at          INTEGER
);
CREATE INDEX IF NOT EXISTS login_codes_user ON login_codes(telegram_user_id, created_at);
CREATE TABLE IF NOT EXISTS web_sessions (
  id               TEXT PRIMARY KEY,
  token_hash       BLOB NOT NULL UNIQUE,
  telegram_user_id INTEGER NOT NULL,
  created_at       INTEGER NOT NULL,
  last_seen_at     INTEGER NOT NULL,
  expires_at       INTEGER NOT NULL,
  revoked_at       INTEGER,
  user_agent       TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS web_sessions_user ON web_sessions(telegram_user_id, expires_at);
CREATE TABLE IF NOT EXISTS audit_log (
  id      INTEGER PRIMARY KEY,
  at      INTEGER NOT NULL,
  actor   TEXT NOT NULL,
  team_id TEXT NOT NULL DEFAULT '',
  action  TEXT NOT NULL,
  target  TEXT NOT NULL DEFAULT '',
  detail  TEXT NOT NULL DEFAULT '{}'
);
CREATE INDEX IF NOT EXISTS audit_log_when ON audit_log(at, id);
`

// Open abre (o crea) la base. Si existe legacyJSON (el topics.json de la v1) y
// la tabla de temas está vacía, lo importa y lo renombra a *.migrated.
func Open(path, legacyJSON string) (*Store, error) {
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=temp_store(memory)&_pragma=foreign_keys(on)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // un escritor; evita SQLITE_BUSY
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("schema: %w", err)
	}
	s := &Store{db: db}
	if err := s.addColumn("questions", "team_id", "TEXT NOT NULL DEFAULT ''"); err != nil {
		db.Close()
		return nil, err
	}
	// Issue #24: origen de la respuesta ("telegram" o "web"); vacío en las
	// respuestas de versiones anteriores.
	if err := s.addColumn("questions", "answered_via", "TEXT NOT NULL DEFAULT ''"); err != nil {
		db.Close()
		return nil, err
	}
	if legacyJSON != "" {
		if err := s.migrateJSON(legacyJSON); err != nil {
			db.Close()
			return nil, err
		}
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrateJSON(path string) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM topics`).Scan(&n); err != nil {
		return err
	}
	if n == 0 && len(b) > 0 {
		var m map[string]int
		if err := json.Unmarshal(b, &m); err != nil {
			return fmt.Errorf("migrando %s: %w", path, err)
		}
		for k, v := range m {
			if err := s.Set(k, v); err != nil {
				return err
			}
		}
	}
	return os.Rename(path, path+".migrated")
}

// ---------- topics ----------

// Temas por chat (chat_topics). Con equipos, cada uno puede tener su propio
// grupo, así que el mismo nombre de tema puede existir en varios chats.

// TopicID regresa el thread del tema en ese chat.
func (s *Store) TopicID(chatID, name string) (int, bool) {
	var id int
	err := s.db.QueryRow(`SELECT thread_id FROM chat_topics WHERE chat_id = ? AND name = ?`, chatID, name).Scan(&id)
	return id, err == nil
}

// SetTopic guarda (o reemplaza) el thread del tema en ese chat.
func (s *Store) SetTopic(chatID, name string, threadID int) error {
	_, err := s.db.Exec(`INSERT INTO chat_topics(chat_id, name, thread_id) VALUES(?, ?, ?)
		ON CONFLICT(chat_id, name) DO UPDATE SET thread_id = excluded.thread_id`, chatID, name, threadID)
	return err
}

// DeleteTopicIf borra la entrada solo si sigue apuntando a threadID.
func (s *Store) DeleteTopicIf(chatID, name string, threadID int) error {
	_, err := s.db.Exec(`DELETE FROM chat_topics WHERE chat_id = ? AND name = ? AND thread_id = ?`, chatID, name, threadID)
	return err
}

// Get, Set y DeleteIf operan la tabla topics de versiones anteriores (un solo
// chat). Solo se usan para importar topics.json; el bootstrap la copia a
// chat_topics con el chat del equipo default.
func (s *Store) Get(topic string) (int, bool) {
	var id int
	err := s.db.QueryRow(`SELECT thread_id FROM topics WHERE name = ?`, topic).Scan(&id)
	return id, err == nil
}

func (s *Store) Set(topic string, threadID int) error {
	_, err := s.db.Exec(`INSERT INTO topics(name, thread_id) VALUES(?, ?)
		ON CONFLICT(name) DO UPDATE SET thread_id = excluded.thread_id`, topic, threadID)
	return err
}

// DeleteIf borra la entrada solo si sigue apuntando a threadID.
func (s *Store) DeleteIf(topic string, threadID int) error {
	_, err := s.db.Exec(`DELETE FROM topics WHERE name = ? AND thread_id = ?`, topic, threadID)
	return err
}

// ---------- kv ----------

func (s *Store) UpdateOffset() (int, error) {
	var v string
	err := s.db.QueryRow(`SELECT value FROM kv WHERE key = 'update_offset'`).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(v)
}

func (s *Store) SetUpdateOffset(off int) error {
	_, err := s.db.Exec(`INSERT INTO kv(key, value) VALUES('update_offset', ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, strconv.Itoa(off))
	return err
}

// ---------- seen ----------

type SeenChat struct {
	ID       int64     `json:"id"`
	Title    string    `json:"title"`
	Type     string    `json:"type"`
	LastSeen time.Time `json:"last_seen"`
}

type SeenUser struct {
	ID       int64     `json:"id"`
	Name     string    `json:"name"`
	Username string    `json:"username,omitempty"`
	LastSeen time.Time `json:"last_seen"`
}

func (s *Store) SeeChat(id int64, title, typ string) error {
	return s.SeeChatAt(id, title, typ, time.Now())
}

// SeeChatAt igual que SeeChat pero con la hora explícita (el backoffice lista
// los grupos ordenados por ella; así se puede fijar en pruebas).
func (s *Store) SeeChatAt(id int64, title, typ string, lastSeen time.Time) error {
	_, err := s.db.Exec(`INSERT INTO seen_chats(id, title, type, last_seen) VALUES(?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET title = excluded.title, type = excluded.type, last_seen = excluded.last_seen`,
		id, title, typ, lastSeen.UTC().Unix())
	return err
}

func (s *Store) SeeUser(id int64, name, username string) error {
	_, err := s.db.Exec(`INSERT INTO seen_users(id, name, username, last_seen) VALUES(?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET name = excluded.name, username = excluded.username, last_seen = excluded.last_seen`,
		id, name, username, time.Now().Unix())
	return err
}

func (s *Store) Seen() ([]SeenChat, []SeenUser, error) {
	var chats []SeenChat
	rows, err := s.db.Query(`SELECT id, coalesce(title,''), coalesce(type,''), last_seen FROM seen_chats ORDER BY last_seen DESC`)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var c SeenChat
		var ts int64
		if err := rows.Scan(&c.ID, &c.Title, &c.Type, &ts); err != nil {
			rows.Close()
			return nil, nil, err
		}
		c.LastSeen = time.Unix(ts, 0).UTC()
		chats = append(chats, c)
	}
	rows.Close()

	var users []SeenUser
	rows, err = s.db.Query(`SELECT id, coalesce(name,''), coalesce(username,''), last_seen FROM seen_users ORDER BY last_seen DESC`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var u SeenUser
		var ts int64
		if err := rows.Scan(&u.ID, &u.Name, &u.Username, &ts); err != nil {
			return nil, nil, err
		}
		u.LastSeen = time.Unix(ts, 0).UTC()
		users = append(users, u)
	}
	return chats, users, rows.Err()
}

// LookupSeenUsername busca el id de un usuario visto por su @usuario
// (comparación case-insensitive, como Telegram). ErrNotFound si no lo vio
// nunca el bot.
func (s *Store) LookupSeenUsername(username string) (int64, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return 0, ErrNotFound
	}
	var id int64
	err := s.db.QueryRow(`SELECT id FROM seen_users WHERE lower(username) = lower(?)
		ORDER BY last_seen DESC LIMIT 1`, username).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	return id, nil
}

// SeenUserName regresa el nombre guardado de un usuario visto; ErrNotFound si
// el bot no lo vio nunca.
func (s *Store) SeenUserName(id int64) (string, error) {
	var name string
	err := s.db.QueryRow(`SELECT name FROM seen_users WHERE id = ?`, id).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	return name, nil
}

// ---------- questions ----------

const (
	StatusPending   = "pending"
	StatusAnswered  = "answered"
	StatusExpired   = "expired"
	StatusCancelled = "cancelled"
)

type Question struct {
	ID          string
	ChatID      string
	ThreadID    int
	MessageID   int
	PromptMsgID int // mensaje con ForceReply (texto libre), si se pidió
	HTML        string
	Question    string
	Options     []string
	AllowText   bool
	Agent       string
	Project     string
	Host        string
	Topic       string
	Status      string
	AnswerIndex *int
	AnswerText  string
	AnsweredBy  int64
	AnsweredByN string
	AnswerVia   string // "telegram" o "web"; "" = versiones anteriores
	AnsweredAt  time.Time
	AckedAt     time.Time
	CreatedAt   time.Time
	ExpiresAt   time.Time
	TeamID      string // equipo dueño; "" = sin equipo (versiones anteriores)
}

const qCols = `id, chat_id, thread_id, message_id, prompt_msg_id, html, question, options, allow_text,
	agent, project, host, topic, status, answer_option, coalesce(answer_text,''), coalesce(answered_by_id,0),
	coalesce(answered_by_name,''), answered_via, coalesce(answered_at,0), coalesce(acked_at,0),
	created_at, expires_at, team_id`

type scanner interface{ Scan(...any) error }

func scanQ(r scanner) (*Question, error) {
	var q Question
	var opts string
	var allow int
	var ansIdx sql.NullInt64
	var answeredAt, ackedAt, created, expires int64
	err := r.Scan(&q.ID, &q.ChatID, &q.ThreadID, &q.MessageID, &q.PromptMsgID, &q.HTML, &q.Question, &opts, &allow,
		&q.Agent, &q.Project, &q.Host, &q.Topic, &q.Status, &ansIdx, &q.AnswerText, &q.AnsweredBy,
		&q.AnsweredByN, &q.AnswerVia, &answeredAt, &ackedAt, &created, &expires, &q.TeamID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(opts), &q.Options)
	q.AllowText = allow != 0
	if ansIdx.Valid {
		i := int(ansIdx.Int64)
		q.AnswerIndex = &i
	}
	if answeredAt > 0 {
		q.AnsweredAt = time.Unix(answeredAt, 0).UTC()
	}
	if ackedAt > 0 {
		q.AckedAt = time.Unix(ackedAt, 0).UTC()
	}
	q.CreatedAt = time.Unix(created, 0).UTC()
	q.ExpiresAt = time.Unix(expires, 0).UTC()
	return &q, nil
}

func (s *Store) InsertQuestion(q *Question) error {
	opts, _ := json.Marshal(q.Options)
	_, err := s.db.Exec(`INSERT INTO questions(id, chat_id, thread_id, message_id, prompt_msg_id, html, question,
		options, allow_text, agent, project, host, topic, status, created_at, expires_at, team_id)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		q.ID, q.ChatID, q.ThreadID, q.MessageID, q.PromptMsgID, q.HTML, q.Question, string(opts), boolInt(q.AllowText),
		q.Agent, q.Project, q.Host, q.Topic, q.Status, q.CreatedAt.Unix(), q.ExpiresAt.Unix(), q.TeamID)
	return err
}

// MarkSent guarda dónde quedó publicada la pregunta.
func (s *Store) MarkSent(id string, threadID, messageID, promptID int, html string) error {
	_, err := s.db.Exec(`UPDATE questions SET thread_id = ?, message_id = ?, prompt_msg_id = ?, html = ? WHERE id = ?`,
		threadID, messageID, promptID, html, id)
	return err
}

func (s *Store) SetPromptMsgID(id string, promptID int) error {
	_, err := s.db.Exec(`UPDATE questions SET prompt_msg_id = ? WHERE id = ?`, promptID, id)
	return err
}

func (s *Store) GetQuestion(id string) (*Question, error) {
	return scanQ(s.db.QueryRow(`SELECT `+qCols+` FROM questions WHERE id = ?`, id))
}

// QuestionByMessage busca la pregunta pendiente a la que responde un reply:
// el mensaje original o el prompt de ForceReply.
func (s *Store) QuestionByMessage(chatID string, msgID int) (*Question, error) {
	return scanQ(s.db.QueryRow(`SELECT `+qCols+` FROM questions
		WHERE chat_id = ? AND (message_id = ? OR (prompt_msg_id = ? AND prompt_msg_id != 0))
		ORDER BY created_at DESC LIMIT 1`, chatID, msgID, msgID))
}

// Answer registra la respuesta solo si la pregunta sigue pendiente (la
// transición es atómica: la gana la primera respuesta, de Telegram o de la
// web). via distingue el origen ("telegram" o "web"). Regresa false si
// alguien más respondió antes, si se canceló o si ya venció aunque el barrido
// de expiración (cada 15 s) todavía no la marque.
func (s *Store) Answer(id string, optIndex *int, text string, byID int64, byName, via string, at time.Time) (bool, error) {
	var idx any
	if optIndex != nil {
		idx = *optIndex
	}
	res, err := s.db.Exec(`UPDATE questions SET status = 'answered', answer_option = ?, answer_text = ?,
		answered_by_id = ?, answered_by_name = ?, answered_via = ?, answered_at = ?
		WHERE id = ? AND status = 'pending' AND expires_at > ?`, idx, text, byID, byName, via, at.Unix(), id, at.Unix())
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// Resolve cambia una pregunta pendiente a expired/cancelled.
func (s *Store) Resolve(id, status string) (bool, error) {
	res, err := s.db.Exec(`UPDATE questions SET status = ? WHERE id = ? AND status = 'pending'`, status, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// Ack marca la respuesta como consumida por el agente. Idempotente.
func (s *Store) Ack(id string, at time.Time) error {
	res, err := s.db.Exec(`UPDATE questions SET acked_at = coalesce(acked_at, ?) WHERE id = ?`, at.Unix(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) CountPending() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT count(*) FROM questions WHERE status = 'pending'`).Scan(&n)
	return n, err
}

// DueExpired lista pendientes cuyo plazo venció.
func (s *Store) DueExpired(now time.Time) ([]*Question, error) {
	return s.list(`WHERE status = 'pending' AND expires_at <= ?`, now.Unix())
}

// Filter para listar preguntas.
type Filter struct {
	Status  string // "" = todas
	Unacked bool   // solo resueltas sin ack (answered/expired/cancelled)
	Agent   string
	Project string
	TeamID  string   // "" = todos los equipos
	Teams   []string // alternativa a TeamID: varios equipos (backoffice web)
	Limit   int
	Offset  int // paginación por offset (backoffice web)
}

func (s *Store) ListQuestions(f Filter) ([]*Question, error) {
	where := `WHERE 1=1`
	var args []any
	if f.Status != "" {
		where += ` AND status = ?`
		args = append(args, f.Status)
	}
	if f.Unacked {
		where += ` AND status != 'pending' AND acked_at IS NULL`
	}
	if f.Agent != "" {
		where += ` AND agent = ?`
		args = append(args, f.Agent)
	}
	if f.Project != "" {
		where += ` AND project = ?`
		args = append(args, f.Project)
	}
	if f.TeamID != "" {
		where += ` AND team_id = ?`
		args = append(args, f.TeamID)
	} else if len(f.Teams) > 0 {
		where += ` AND team_id IN (`
		for i, t := range f.Teams {
			if i > 0 {
				where += `,`
			}
			where += `?`
			args = append(args, t)
		}
		where += `)`
	}
	if f.Limit <= 0 || f.Limit > 200 {
		f.Limit = 50
	}
	// rowid desempata las preguntas creadas en el mismo segundo: sin él, la
	// paginación por offset podía repetir o saltarse filas.
	where += ` ORDER BY created_at DESC, rowid DESC LIMIT ` + strconv.Itoa(f.Limit)
	if f.Offset > 0 {
		where += ` OFFSET ` + strconv.Itoa(f.Offset)
	}
	return s.list(where, args...)
}

func (s *Store) list(where string, args ...any) ([]*Question, error) {
	rows, err := s.db.QueryContext(context.Background(), `SELECT `+qCols+` FROM questions `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Question
	for rows.Next() {
		q, err := scanQ(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// addColumn agrega una columna si no existe (migración aditiva e idempotente;
// SQLite no tiene ADD COLUMN IF NOT EXISTS).
func (s *Store) addColumn(table, column, def string) error {
	rows, err := s.db.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		if name == column {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	if _, err := s.db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + column + ` ` + def); err != nil {
		return fmt.Errorf("migración %s.%s: %w", table, column, err)
	}
	return nil
}
