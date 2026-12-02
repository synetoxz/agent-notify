// CRUD de equipos. Validación normalizada: slug en minúsculas y sin espacios
// al inicio/fin, name sin espacios sobrantes y chat_id entero opcional.
package store

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// ErrConflict: el slug (o id) ya está tomado por otro equipo.
var ErrConflict = errors.New("ya existe")

// ErrInvalid: algún campo de Team no cumple las reglas de validación.
var ErrInvalid = errors.New("datos inválidos")

type Team struct {
	ID        string
	Slug      string // ^[a-z0-9][a-z0-9-]{0,39}$
	Name      string // requerido, máx. 100 caracteres
	ChatID    string // opcional; entero si no está vacío
	CreatedAt time.Time
	UpdatedAt time.Time
}

// slugRe: 1-40 chars, minúsculas, dígitos y guiones, sin guion inicial.
var slugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

// valida normaliza y valida un equipo; regresa el detalle en el error si falla.
func (t *Team) valida() error {
	t.Name = strings.TrimSpace(t.Name)
	t.ChatID = strings.TrimSpace(t.ChatID)
	t.Slug = strings.ToLower(strings.TrimSpace(t.Slug))
	if !slugRe.MatchString(t.Slug) {
		return fmt.Errorf("%w: slug inválido %q (1-40 minúsculas, dígitos o guiones, sin guion inicial)", ErrInvalid, t.Slug)
	}
	if t.Name == "" {
		return fmt.Errorf("%w: el nombre es obligatorio", ErrInvalid)
	}
	if len([]rune(t.Name)) > 100 {
		return fmt.Errorf("%w: el nombre no puede pasar de 100 caracteres", ErrInvalid)
	}
	if t.ChatID != "" {
		if _, err := strconv.ParseInt(t.ChatID, 10, 64); err != nil {
			return fmt.Errorf("%w: chat_id debe ser un entero", ErrInvalid)
		}
	}
	return nil
}

const tCols = `id, slug, name, chat_id, created_at, updated_at`

func scanTeam(r scanner) (*Team, error) {
	var t Team
	var created, updated int64
	err := r.Scan(&t.ID, &t.Slug, &t.Name, &t.ChatID, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	t.CreatedAt = time.Unix(created, 0).UTC()
	t.UpdatedAt = time.Unix(updated, 0).UTC()
	return &t, nil
}

// genID genera 10 chars aleatorios [a-z0-9] con crypto/rand.
func genID() (string, error) {
	const abc = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, 10)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	for i, c := range b {
		b[i] = abc[int(c)%len(abc)]
	}
	return string(b), nil
}

// CreateTeam inserta un equipo nuevo; si el slug (o el id) ya existe regresa
// ErrConflict. La restricción UNIQUE de la tabla es el árbitro final, así el
// check no puede quedar desactualizado aunque haya escrituras concurrentes.
func (s *Store) CreateTeam(t *Team, now time.Time) error {
	if err := t.valida(); err != nil {
		return err
	}
	if t.ID == "" {
		id, err := genID()
		if err != nil {
			return err
		}
		t.ID = id
	}
	t.CreatedAt = now.UTC()
	t.UpdatedAt = now.UTC()
	_, err := s.db.Exec(`INSERT INTO teams(id, slug, name, chat_id, created_at, updated_at) VALUES(?,?,?,?,?,?)`,
		t.ID, t.Slug, t.Name, t.ChatID, t.CreatedAt.Unix(), t.UpdatedAt.Unix())
	return uniqueConflict(err, t.Slug)
}

// GetTeam busca por id.
func (s *Store) GetTeam(id string) (*Team, error) {
	return scanTeam(s.db.QueryRow(`SELECT `+tCols+` FROM teams WHERE id = ?`, id))
}

// GetTeamBySlug busca por slug.
func (s *Store) GetTeamBySlug(slug string) (*Team, error) {
	return scanTeam(s.db.QueryRow(`SELECT `+tCols+` FROM teams WHERE slug = ?`, strings.ToLower(strings.TrimSpace(slug))))
}

// ListTeams regresa los equipos ordenados por slug.
func (s *Store) ListTeams() ([]*Team, error) {
	rows, err := s.db.Query(`SELECT ` + tCols + ` FROM teams ORDER BY slug`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Team{}
	for rows.Next() {
		t, err := scanTeam(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// UpdateTeam actualiza slug, name y chat_id por id; si el slug ya lo tiene
// otro equipo regresa ErrConflict (lo detecta la restricción UNIQUE).
func (s *Store) UpdateTeam(t *Team, now time.Time) error {
	if err := t.valida(); err != nil {
		return err
	}
	t.UpdatedAt = now.UTC()
	res, err := s.db.Exec(`UPDATE teams SET slug = ?, name = ?, chat_id = ?, updated_at = ? WHERE id = ?`,
		t.Slug, t.Name, t.ChatID, t.UpdatedAt.Unix(), t.ID)
	if err != nil {
		return uniqueConflict(err, t.Slug)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteTeam borra por id; ErrNotFound si no existía.
func (s *Store) DeleteTeam(id string) error {
	res, err := s.db.Exec(`DELETE FROM teams WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// uniqueConflict traduce un error de restricción de SQLite a ErrConflict
// (slug UNIQUE 2067, id PRIMARY KEY 1555); otros errores pasan intactos.
func uniqueConflict(err error, slug string) error {
	if err == nil {
		return nil
	}
	var e *sqlite.Error
	if !errors.As(err, &e) {
		return err
	}
	switch e.Code() {
	case sqlite3.SQLITE_CONSTRAINT_UNIQUE:
		return fmt.Errorf("%w: slug %q ya está en uso", ErrConflict, slug)
	case sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY:
		return fmt.Errorf("%w: id ya existe", ErrConflict)
	default:
		return err
	}
}
