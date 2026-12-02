// Bitácora de auditoría del backoffice: quién hizo qué, sobre qué y cuándo.
// El detalle es JSON corto y nunca lleva secretos ni cuerpos de mensajes.
package store

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	// auditDetailMax: tamaño máximo del detalle en JSON.
	auditDetailMax = 1024
	// auditFieldMax: tamaño máximo de actor, action, target y team_id.
	auditFieldMax = 200
	// auditLimitDefault y auditLimitMax para ListAudit.
	auditLimitDefault = 100
	auditLimitMax     = 1000
)

// AuditEntry es un evento de la bitácora. Actor identifica quién lo hizo:
// `admin-token`, `key:<id>`, `web:<telegram_user_id>` o `cli`. Action usa la
// convención `<área>.<verbo>` (team.create, member.update, key.revoke,
// question.answer, login.ok, login.fail…). Detail es JSON corto, opcional.
type AuditEntry struct {
	ID     int64
	At     time.Time
	Actor  string
	TeamID string
	Action string
	Target string
	Detail string
}

// AuditFilter selecciona qué eventos lista ListAudit. Los campos vacíos no
// filtran; Limit 0 usa el default (100) y se recorta al máximo (1000).
// Teams es la alternativa a TeamID para varios equipos (backoffice web): con
// ella, los eventos sin equipo (logins) quedan fuera.
type AuditFilter struct {
	TeamID string
	Teams  []string
	Actor  string
	Action string
	Since  time.Time
	Limit  int
}

// Audit registra un evento en la bitácora. Valida actor y action obligatorios
// y que detail (si no está vacío) sea JSON válido y corto.
func (s *Store) Audit(e AuditEntry) error {
	e.Actor = strings.TrimSpace(e.Actor)
	e.Action = strings.TrimSpace(e.Action)
	e.TeamID = strings.TrimSpace(e.TeamID)
	e.Target = strings.TrimSpace(e.Target)
	e.Detail = strings.TrimSpace(e.Detail)
	if e.Actor == "" {
		return fmt.Errorf("%w: el actor es obligatorio", ErrInvalid)
	}
	if e.Action == "" {
		return fmt.Errorf("%w: la acción es obligatoria", ErrInvalid)
	}
	for name, v := range map[string]string{"actor": e.Actor, "action": e.Action, "team_id": e.TeamID, "target": e.Target} {
		if len(v) > auditFieldMax {
			return fmt.Errorf("%w: %s pasa de %d caracteres", ErrInvalid, name, auditFieldMax)
		}
	}
	if e.Detail == "" {
		e.Detail = "{}"
	}
	if !json.Valid([]byte(e.Detail)) {
		return fmt.Errorf("%w: detail no es JSON válido", ErrInvalid)
	}
	if len(e.Detail) > auditDetailMax {
		return fmt.Errorf("%w: detail pasa de %d bytes", ErrInvalid, auditDetailMax)
	}
	if e.At.IsZero() {
		e.At = time.Now().UTC().Truncate(time.Second)
	} else {
		e.At = e.At.UTC()
	}
	_, err := s.db.Exec(`INSERT INTO audit_log(at, actor, team_id, action, target, detail) VALUES(?,?,?,?,?,?)`,
		e.At.Unix(), e.Actor, e.TeamID, e.Action, e.Target, e.Detail)
	return err
}

// ListAudit regresa los eventos que cumplen el filtro, del más nuevo al más
// viejo (at DESC, id DESC).
func (s *Store) ListAudit(f AuditFilter) ([]*AuditEntry, error) {
	where := `WHERE 1=1`
	var args []any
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
	if f.Actor != "" {
		where += ` AND actor = ?`
		args = append(args, f.Actor)
	}
	if f.Action != "" {
		where += ` AND action = ?`
		args = append(args, f.Action)
	}
	if !f.Since.IsZero() {
		where += ` AND at >= ?`
		args = append(args, f.Since.UTC().Unix())
	}
	limit := f.Limit
	if limit <= 0 {
		limit = auditLimitDefault
	}
	if limit > auditLimitMax {
		limit = auditLimitMax
	}
	rows, err := s.db.Query(`SELECT id, at, actor, team_id, action, target, detail FROM audit_log `+where+
		` ORDER BY at DESC, id DESC LIMIT `+strconv.Itoa(limit), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*AuditEntry{}
	for rows.Next() {
		var e AuditEntry
		var at int64
		if err := rows.Scan(&e.ID, &at, &e.Actor, &e.TeamID, &e.Action, &e.Target, &e.Detail); err != nil {
			return nil, err
		}
		e.At = time.Unix(at, 0).UTC()
		out = append(out, &e)
	}
	return out, rows.Err()
}

// PurgeAudit borra los eventos anteriores a before y regresa cuántos borró.
// La llama el ciclo de purga diario con la retención configurada.
func (s *Store) PurgeAudit(before time.Time) (int, error) {
	res, err := s.db.Exec(`DELETE FROM audit_log WHERE at < ?`, before.UTC().Unix())
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// auditCount es helper de pruebas y depuración.
func (s *Store) auditCount() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT count(*) FROM audit_log`).Scan(&n)
	return n, err
}
