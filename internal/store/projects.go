// CRUD de proyectos para enrutamiento. Cada proyecto pertenece a un equipo y
// apunta a un tema (thread) de Telegram. El nombre se normaliza (trim +
// minúsculas), igual que el campo `project` que mandan los agentes.
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

type Project struct {
	ID        string
	TeamID    string
	Name      string // normalizado: trim + minúsculas
	Topic     string // nombre del tema al que se enruta; vacío = sin tema
	CreatedAt time.Time
	UpdatedAt time.Time
}

// valida normaliza y valida un proyecto; regresa el detalle en el error si falla.
func (p *Project) valida() error {
	p.Name = strings.ToLower(strings.TrimSpace(p.Name))
	p.Topic = strings.TrimSpace(p.Topic)
	if p.TeamID == "" {
		return fmt.Errorf("%w: el equipo es obligatorio", ErrInvalid)
	}
	if p.Name == "" {
		return fmt.Errorf("%w: el nombre es obligatorio", ErrInvalid)
	}
	if len([]rune(p.Name)) > 100 {
		return fmt.Errorf("%w: el nombre no puede pasar de 100 caracteres", ErrInvalid)
	}
	if len([]rune(p.Topic)) > 100 {
		return fmt.Errorf("%w: el tema no puede pasar de 100 caracteres", ErrInvalid)
	}
	return nil
}

const pCols = `id, team_id, name, topic, created_at, updated_at`

func scanProject(r scanner) (*Project, error) {
	var p Project
	var created, updated int64
	err := r.Scan(&p.ID, &p.TeamID, &p.Name, &p.Topic, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	p.CreatedAt = time.Unix(created, 0).UTC()
	p.UpdatedAt = time.Unix(updated, 0).UTC()
	return &p, nil
}

// CreateProject inserta un proyecto nuevo; si ya existe otro con el mismo
// nombre en el equipo regresa ErrConflict, y si el equipo no existe
// ErrInvalid (la restricción de llave foránea lo detecta). La restricción
// UNIQUE(team_id, name) de la tabla es el árbitro final.
func (s *Store) CreateProject(p *Project, now time.Time) error {
	if err := p.valida(); err != nil {
		return err
	}
	if p.ID == "" {
		id, err := genID()
		if err != nil {
			return err
		}
		p.ID = id
	}
	p.CreatedAt = now.UTC()
	p.UpdatedAt = now.UTC()
	_, err := s.db.Exec(`INSERT INTO projects(id, team_id, name, topic, created_at, updated_at) VALUES(?,?,?,?,?,?)`,
		p.ID, p.TeamID, p.Name, p.Topic, p.CreatedAt.Unix(), p.UpdatedAt.Unix())
	return projectConflict(err, p.Name, p.TeamID)
}

// GetProject busca por id.
func (s *Store) GetProject(id string) (*Project, error) {
	return scanProject(s.db.QueryRow(`SELECT `+pCols+` FROM projects WHERE id = ?`, id))
}

// ListProjects regresa los proyectos, de todo el mundo si teamID es "" o solo
// los de ese equipo, ordenados por nombre.
func (s *Store) ListProjects(teamID string) ([]*Project, error) {
	q := `SELECT ` + pCols + ` FROM projects`
	var args []any
	if teamID != "" {
		q += ` WHERE team_id = ?`
		args = append(args, teamID)
	}
	q += ` ORDER BY name`
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Project{}
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// UpdateProject actualiza equipo, nombre y tema por id; si el nombre ya lo
// tiene otro proyecto del equipo regresa ErrConflict (la restricción UNIQUE
// lo detecta) y si el equipo destino no existe ErrInvalid.
func (s *Store) UpdateProject(p *Project, now time.Time) error {
	if err := p.valida(); err != nil {
		return err
	}
	p.UpdatedAt = now.UTC()
	res, err := s.db.Exec(`UPDATE projects SET team_id = ?, name = ?, topic = ?, updated_at = ? WHERE id = ?`,
		p.TeamID, p.Name, p.Topic, p.UpdatedAt.Unix(), p.ID)
	if err != nil {
		return projectConflict(err, p.Name, p.TeamID)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteProject borra por id; ErrNotFound si no existía.
func (s *Store) DeleteProject(id string) error {
	res, err := s.db.Exec(`DELETE FROM projects WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ProjectRoute resuelve a qué tema se enruta el nombre de un proyecto dentro
// de un equipo. El nombre se compara normalizado (trim + minúsculas), igual
// que el campo `project` que mandan los agentes.
func (s *Store) ProjectRoute(teamID, name string) (string, bool, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	var topic string
	err := s.db.QueryRow(`SELECT topic FROM projects WHERE team_id = ? AND name = ?`, teamID, name).Scan(&topic)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return topic, true, nil
}

// projectConflict traduce un error de restricción de SQLite a ErrConflict
// (UNIQUE(team_id, name) 2067, id PRIMARY KEY 1555) o a ErrInvalid si la
// llave foránea del equipo no existe (787); otros errores pasan intactos.
func projectConflict(err error, name, teamID string) error {
	if err == nil {
		return nil
	}
	var e *sqlite.Error
	if !errors.As(err, &e) {
		return err
	}
	switch e.Code() {
	case sqlite3.SQLITE_CONSTRAINT_UNIQUE:
		return fmt.Errorf("%w: proyecto %q ya existe en el equipo", ErrConflict, name)
	case sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY:
		return fmt.Errorf("%w: id ya existe", ErrConflict)
	case sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY:
		return fmt.Errorf("%w: el equipo %q no existe", ErrInvalid, teamID)
	default:
		return err
	}
}
