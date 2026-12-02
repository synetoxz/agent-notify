// Bootstrap del equipo default a partir del entorno (TELEGRAM_CHAT_ID y
// TELEGRAM_ALLOWED_USER_IDS).
//
//   - Base sin equipos: crea `default` con ese chat y un miembro aprobador por
//     cada id.
//   - `default` ya existe: el entorno solo agrega lo que falta. Si el equipo no
//     tiene chat, toma el del entorno (el flujo de instalación arranca sin chat
//     y lo agrega después de `whoami`). Los ids del entorno que no son miembros
//     se agregan como aprobadores. Nunca borra miembros ni cambia roles ni un
//     chat ya configurado: eso se administra desde la CLI o el backoffice.
//   - Las preguntas sin equipo (de versiones anteriores) se asignan a `default`.
//   - Los temas de la tabla anterior (un solo chat) se copian al chat de `default`.
//   - Si hay equipos pero ninguno es `default`, no toca nada.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"
)

// BootstrapResult resume lo que hizo BootstrapDefault.
type BootstrapResult struct {
	Created      bool // se creó el equipo default
	ChatSet      bool // se le puso el chat del entorno a un default sin chat
	AddedMembers int  // aprobadores agregados desde el entorno
	Adopted      int  // preguntas sin equipo (versiones anteriores) asignadas a default
	TopicsCopied int  // temas de la tabla anterior copiados al chat de default
}

// BootstrapDefault crea o completa el equipo default. Todo va en una
// transacción: si algo falla, no queda nada a medias.
func (s *Store) BootstrapDefault(chatID string, approvers map[int64]bool, now time.Time) (BootstrapResult, error) {
	var res BootstrapResult
	now = now.UTC()

	// Valida el chat antes de abrir la transacción.
	probe := &Team{Slug: "default", Name: "Default", ChatID: chatID}
	if err := probe.valida(); err != nil {
		return res, err
	}
	chatID = probe.ChatID

	tx, err := s.db.BeginTx(context.Background(), nil)
	if err != nil {
		return res, err
	}
	defer tx.Rollback()

	var teamID, curChat string
	err = tx.QueryRow(`SELECT id, chat_id FROM teams WHERE slug = 'default'`).Scan(&teamID, &curChat)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		var n int
		if err := tx.QueryRow(`SELECT count(*) FROM teams`).Scan(&n); err != nil {
			return res, err
		}
		if n > 0 {
			return res, nil // la instancia ya tiene sus equipos; no hay default que completar
		}
		if teamID, err = genID(); err != nil {
			return res, err
		}
		if _, err := tx.Exec(`INSERT INTO teams(id, slug, name, chat_id, created_at, updated_at) VALUES(?,?,?,?,?,?)`,
			teamID, probe.Slug, probe.Name, chatID, now.Unix(), now.Unix()); err != nil {
			return res, uniqueConflict(err, probe.Slug)
		}
		res.Created = true
	case err != nil:
		return res, err
	case curChat == "" && chatID != "":
		if _, err := tx.Exec(`UPDATE teams SET chat_id = ?, updated_at = ? WHERE id = ?`, chatID, now.Unix(), teamID); err != nil {
			return res, err
		}
		res.ChatSet = true
	}

	// Las preguntas de versiones anteriores (sin equipo) pasan a default.
	r, err := tx.Exec(`UPDATE questions SET team_id = ? WHERE team_id = ''`, teamID)
	if err != nil {
		return res, err
	}
	if n, _ := r.RowsAffected(); n > 0 {
		res.Adopted = int(n)
	}

	// Los temas de versiones anteriores (tabla topics, un solo chat) son del
	// chat de default. Se copian sin borrar el original (permite volver a la
	// versión anterior); OR IGNORE respeta los que ya existen en chat_topics.
	defChat := curChat
	if res.Created || res.ChatSet {
		defChat = chatID
	}
	if defChat != "" {
		r, err := tx.Exec(`INSERT OR IGNORE INTO chat_topics(chat_id, name, thread_id)
			SELECT ?, name, thread_id FROM topics`, defChat)
		if err != nil {
			return res, err
		}
		if n, _ := r.RowsAffected(); n > 0 {
			res.TopicsCopied = int(n)
		}
	}

	// Orden ascendente para que el resultado sea determinista.
	ids := make([]int64, 0, len(approvers))
	for id := range approvers {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		mid, err := genID()
		if err != nil {
			return res, err
		}
		r, err := tx.Exec(`INSERT INTO members(id, team_id, name, telegram_user_id, role, created_at, updated_at)
			VALUES(?,?,?,?,?,?,?) ON CONFLICT(team_id, telegram_user_id) DO NOTHING`,
			mid, teamID, fmt.Sprintf("Usuario %d", id), id, RoleAprobador, now.Unix(), now.Unix())
		if err != nil {
			return res, err
		}
		if n, _ := r.RowsAffected(); n > 0 {
			res.AddedMembers++
		}
	}

	if err := tx.Commit(); err != nil {
		return BootstrapResult{}, err
	}
	return res, nil
}
