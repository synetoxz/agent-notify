// CRUD de miembros de equipo. Cada miembro pertenece a un equipo y tiene un
// rol (admin, aprobador u observador) y opcionalmente un id de usuario de
// Telegram vinculado; solo admin y aprobador pueden responder preguntas.
// Validación normalizada: name sin espacios sobrantes y role dentro del
// catálogo.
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

// Roles válidos de un miembro del equipo.
const (
	RoleAdmin      = "admin"
	RoleAprobador  = "aprobador"
	RoleObservador = "observador"
)

var rolesValidos = map[string]bool{RoleAdmin: true, RoleAprobador: true, RoleObservador: true}

type Member struct {
	ID             string
	TeamID         string
	Name           string // requerido, máx. 100 caracteres
	TelegramUserID *int64 // nil = sin cuenta de Telegram vinculada
	Role           string // admin | aprobador | observador
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// valida normaliza y valida un miembro; regresa el detalle en el error si falla.
func (m *Member) valida() error {
	m.Name = strings.TrimSpace(m.Name)
	if m.Name == "" {
		return fmt.Errorf("%w: el nombre es obligatorio", ErrInvalid)
	}
	if len([]rune(m.Name)) > 100 {
		return fmt.Errorf("%w: el nombre no puede pasar de 100 caracteres", ErrInvalid)
	}
	if !rolesValidos[m.Role] {
		return fmt.Errorf("%w: rol inválido %q (admin, aprobador u observador)", ErrInvalid, m.Role)
	}
	return nil
}

const mCols = `id, team_id, name, telegram_user_id, role, created_at, updated_at`

func scanMember(r scanner) (*Member, error) {
	var m Member
	var tg sql.NullInt64
	var created, updated int64
	err := r.Scan(&m.ID, &m.TeamID, &m.Name, &tg, &m.Role, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if tg.Valid {
		v := tg.Int64
		m.TelegramUserID = &v
	}
	m.CreatedAt = time.Unix(created, 0).UTC()
	m.UpdatedAt = time.Unix(updated, 0).UTC()
	return &m, nil
}

// CreateMember inserta un miembro nuevo; si el (team_id, telegram_user_id) ya
// existe regresa ErrConflict. La restricción UNIQUE de la tabla es el árbitro
// final, así el check no puede quedar desactualizado aunque haya escrituras
// concurrentes.
func (s *Store) CreateMember(m *Member, now time.Time) error {
	if m.TeamID == "" {
		return fmt.Errorf("%w: el equipo es obligatorio", ErrInvalid)
	}
	if err := m.valida(); err != nil {
		return err
	}
	if m.ID == "" {
		id, err := genID()
		if err != nil {
			return err
		}
		m.ID = id
	}
	m.CreatedAt = now.UTC()
	m.UpdatedAt = now.UTC()
	_, err := s.db.Exec(`INSERT INTO members(id, team_id, name, telegram_user_id, role, created_at, updated_at) VALUES(?,?,?,?,?,?,?)`,
		m.ID, m.TeamID, m.Name, tgArg(m.TelegramUserID), m.Role, m.CreatedAt.Unix(), m.UpdatedAt.Unix())
	return memberConflict(err, m.TelegramUserID)
}

// GetMember busca por id.
func (s *Store) GetMember(id string) (*Member, error) {
	return scanMember(s.db.QueryRow(`SELECT `+mCols+` FROM members WHERE id = ?`, id))
}

// ListMembers regresa los miembros de un equipo ordenados por nombre.
func (s *Store) ListMembers(teamID string) ([]*Member, error) {
	rows, err := s.db.Query(`SELECT `+mCols+` FROM members WHERE team_id = ? ORDER BY name, id`, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Member{}
	for rows.Next() {
		m, err := scanMember(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// UpdateMember actualiza name, telegram_user_id y role por id; el equipo no
// cambia. Si el (team_id, telegram_user_id) ya lo tiene otro miembro regresa
// ErrConflict (lo detecta la restricción UNIQUE).
func (s *Store) UpdateMember(m *Member, now time.Time) error {
	if err := m.valida(); err != nil {
		return err
	}
	m.UpdatedAt = now.UTC()
	res, err := s.db.Exec(`UPDATE members SET name = ?, telegram_user_id = ?, role = ?, updated_at = ? WHERE id = ?`,
		m.Name, tgArg(m.TelegramUserID), m.Role, m.UpdatedAt.Unix(), m.ID)
	if err != nil {
		return memberConflict(err, m.TelegramUserID)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteMember borra por id; ErrNotFound si no existía.
func (s *Store) DeleteMember(id string) error {
	res, err := s.db.Exec(`DELETE FROM members WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ApproverIDs regresa los ids de Telegram de los miembros del equipo que
// pueden responder preguntas (admin y aprobador); los observadores y los que
// no tienen cuenta vinculada no aparecen.
func (s *Store) ApproverIDs(teamID string) (map[int64]bool, error) {
	rows, err := s.db.Query(`SELECT telegram_user_id FROM members
		WHERE team_id = ? AND role IN (?, ?) AND telegram_user_id IS NOT NULL`,
		teamID, RoleAdmin, RoleAprobador)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// IsMember indica si el usuario de Telegram es miembro de algún equipo.
// El backoffice web la usa para decidir quién puede pedir código de login.
func (s *Store) IsMember(tgID int64) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT count(*) FROM members WHERE telegram_user_id = ?`, tgID).Scan(&n)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// Membership es el rol de un usuario de Telegram en un equipo.
type Membership struct {
	TeamID string
	Role   string
}

// MembershipsFor lista los equipos y el rol del usuario en cada uno. Los
// permisos web se calculan en cada request desde aquí: quitar a alguien de un
// equipo surte efecto en la siguiente petición.
func (s *Store) MembershipsFor(tgID int64) ([]Membership, error) {
	rows, err := s.db.Query(`SELECT team_id, role FROM members WHERE telegram_user_id = ? ORDER BY team_id`, tgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Membership{}
	for rows.Next() {
		var m Membership
		if err := rows.Scan(&m.TeamID, &m.Role); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// tgArg: nil de Go a NULL de SQLite para telegram_user_id.
func tgArg(tg *int64) any {
	if tg == nil {
		return nil
	}
	return *tg
}

// memberConflict traduce un error de restricción de SQLite a ErrConflict
// (UNIQUE de (team_id, telegram_user_id) 2067, id PRIMARY KEY 1555) o a
// ErrInvalid si el equipo no existe (llave foránea 787); otros errores pasan
// intactos.
func memberConflict(err error, tgID *int64) error {
	if err == nil {
		return nil
	}
	var e *sqlite.Error
	if !errors.As(err, &e) {
		return err
	}
	switch e.Code() {
	case sqlite3.SQLITE_CONSTRAINT_UNIQUE:
		if tgID != nil {
			return fmt.Errorf("%w: el usuario %d ya es miembro del equipo", ErrConflict, *tgID)
		}
		return fmt.Errorf("%w: ya es miembro del equipo", ErrConflict)
	case sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY:
		return fmt.Errorf("%w: id ya existe", ErrConflict)
	case sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY:
		return fmt.Errorf("%w: el equipo no existe", ErrInvalid)
	default:
		return err
	}
}
