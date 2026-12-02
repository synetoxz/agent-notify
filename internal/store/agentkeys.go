// Llaves de agente. Cada agente tiene su propia llave, ligada a un equipo y
// con permisos (scopes). En la base solo se guarda el sha256 de la llave; la
// llave en claro se regresa una única vez, al crearla.
package store

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// Permisos de una llave de agente.
const (
	ScopeNotify = "notify"
	ScopeAsk    = "ask"
)

// keyPrefix identifica las llaves de agente; el resto es `<prefijo>_<secreto>`.
const keyPrefix = "asn_"

// lastUsedEvery limita la escritura de last_used_at a una por minuto por llave.
const lastUsedEvery = time.Minute

var validScopes = map[string]bool{ScopeNotify: true, ScopeAsk: true}

// AgentKey es la vista pública de una llave: nunca incluye el hash ni el secreto.
type AgentKey struct {
	ID         string
	TeamID     string
	Name       string
	Prefix     string // 8 caracteres visibles para identificar la llave (asn_<Prefix>_…)
	Scopes     []string
	CreatedAt  time.Time
	LastUsedAt *time.Time
	RevokedAt  *time.Time
}

// Has indica si la llave tiene el permiso.
func (k *AgentKey) Has(scope string) bool { return slices.Contains(k.Scopes, scope) }

// normScopes valida, deduplica y ordena los permisos.
func normScopes(in []string) ([]string, error) {
	out := []string{}
	for _, s := range in {
		s = strings.ToLower(strings.TrimSpace(s))
		if !validScopes[s] {
			return nil, fmt.Errorf("%w: permiso inválido %q (notify o ask)", ErrInvalid, s)
		}
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: la llave necesita al menos un permiso", ErrInvalid)
	}
	slices.Sort(out)
	return out, nil
}

func hashKey(raw string) []byte {
	h := sha256.Sum256([]byte(raw))
	return h[:]
}

// newRawKey genera `asn_<prefijo 8>_<32 bytes aleatorios en base64url>`.
func newRawKey() (raw, prefix string, err error) {
	prefix, err = genID()
	if err != nil {
		return "", "", err
	}
	prefix = prefix[:8]
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return "", "", err
	}
	return keyPrefix + prefix + "_" + base64.RawURLEncoding.EncodeToString(secret), prefix, nil
}

// CreateAgentKey crea una llave para el equipo y regresa su vista y la llave
// en claro. La llave en claro no se puede recuperar después.
func (s *Store) CreateAgentKey(teamID, name string, scopes []string, now time.Time) (*AgentKey, string, error) {
	name = strings.TrimSpace(name)
	if teamID == "" {
		return nil, "", fmt.Errorf("%w: el equipo es obligatorio", ErrInvalid)
	}
	if name == "" || len([]rune(name)) > 100 {
		return nil, "", fmt.Errorf("%w: el nombre es obligatorio (máx. 100 caracteres)", ErrInvalid)
	}
	sc, err := normScopes(scopes)
	if err != nil {
		return nil, "", err
	}
	id, err := genID()
	if err != nil {
		return nil, "", err
	}
	raw, prefix, err := newRawKey()
	if err != nil {
		return nil, "", err
	}
	k := &AgentKey{ID: id, TeamID: teamID, Name: name, Prefix: prefix, Scopes: sc, CreatedAt: now.UTC().Truncate(time.Second)}
	_, err = s.db.Exec(`INSERT INTO agent_keys(id, team_id, name, prefix, hash, scopes, created_at) VALUES(?,?,?,?,?,?,?)`,
		k.ID, k.TeamID, k.Name, k.Prefix, hashKey(raw), strings.Join(sc, ","), k.CreatedAt.Unix())
	if err := keyConstraintErr(err, teamID); err != nil {
		return nil, "", err
	}
	return k, raw, nil
}

const kCols = `id, team_id, name, prefix, scopes, created_at, last_used_at, revoked_at`

func scanKey(r scanner) (*AgentKey, error) {
	var k AgentKey
	var scopes string
	var created int64
	var used, revoked sql.NullInt64
	err := r.Scan(&k.ID, &k.TeamID, &k.Name, &k.Prefix, &scopes, &created, &used, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	k.Scopes = strings.Split(scopes, ",")
	k.CreatedAt = time.Unix(created, 0).UTC()
	if used.Valid {
		t := time.Unix(used.Int64, 0).UTC()
		k.LastUsedAt = &t
	}
	if revoked.Valid {
		t := time.Unix(revoked.Int64, 0).UTC()
		k.RevokedAt = &t
	}
	return &k, nil
}

// LookupAgentKey regresa la llave activa que corresponde a raw, o ErrNotFound
// si no existe, está revocada o no tiene el formato. Actualiza last_used_at
// como máximo una vez por minuto.
func (s *Store) LookupAgentKey(raw string, now time.Time) (*AgentKey, error) {
	if !strings.HasPrefix(raw, keyPrefix) {
		return nil, ErrNotFound
	}
	k, err := scanKey(s.db.QueryRow(`SELECT `+kCols+` FROM agent_keys WHERE hash = ? AND revoked_at IS NULL`, hashKey(raw)))
	if err != nil {
		return nil, err
	}
	now = now.UTC()
	if k.LastUsedAt == nil || now.Sub(*k.LastUsedAt) >= lastUsedEvery {
		if _, err := s.db.Exec(`UPDATE agent_keys SET last_used_at = ? WHERE id = ?`, now.Unix(), k.ID); err != nil {
			return nil, err
		}
		t := now.Truncate(time.Second)
		k.LastUsedAt = &t
	}
	return k, nil
}

// GetAgentKey busca por id (incluye revocadas).
func (s *Store) GetAgentKey(id string) (*AgentKey, error) {
	return scanKey(s.db.QueryRow(`SELECT `+kCols+` FROM agent_keys WHERE id = ?`, id))
}

// ListAgentKeys regresa las llaves del equipo (todas si teamID es ""),
// incluidas las revocadas, de la más nueva a la más vieja.
func (s *Store) ListAgentKeys(teamID string) ([]*AgentKey, error) {
	q := `SELECT ` + kCols + ` FROM agent_keys`
	var args []any
	if teamID != "" {
		q += ` WHERE team_id = ?`
		args = append(args, teamID)
	}
	rows, err := s.db.Query(q+` ORDER BY created_at DESC, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*AgentKey{}
	for rows.Next() {
		k, err := scanKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// RevokeAgentKey revoca la llave. Es idempotente: revocar de nuevo conserva la
// fecha original. ErrNotFound si no existe.
func (s *Store) RevokeAgentKey(id string, now time.Time) error {
	res, err := s.db.Exec(`UPDATE agent_keys SET revoked_at = COALESCE(revoked_at, ?) WHERE id = ?`, now.UTC().Unix(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// keyConstraintErr traduce errores de restricción de SQLite: equipo
// inexistente (FK) → ErrInvalid; id o hash repetido → ErrConflict.
func keyConstraintErr(err error, teamID string) error {
	if err == nil {
		return nil
	}
	var e *sqlite.Error
	if !errors.As(err, &e) {
		return err
	}
	switch e.Code() {
	case sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY:
		return fmt.Errorf("%w: el equipo %q no existe", ErrInvalid, teamID)
	case sqlite3.SQLITE_CONSTRAINT_UNIQUE, sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY:
		return fmt.Errorf("%w: la llave ya existe", ErrConflict)
	default:
		return err
	}
}
