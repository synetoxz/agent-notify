// Autenticación web del backoffice: códigos de login de 6 dígitos ligados al
// navegador que los pidió, y sesiones web por token. En la base solo se
// guardan los sha256 del código y del token, nunca los valores en claro.
package store

import (
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// ErrRateLimited: pidió otro código hace menos de codeRequestEvery.
var ErrRateLimited = errors.New("solicitud limitada")

// ErrExpired: el código ya no sirve (vencido o quemado por intentos).
var ErrExpired = errors.New("vencido")

const (
	// codeRequestEvery limita la emisión de códigos a una por minuto por usuario.
	codeRequestEvery = time.Minute
	// codesPerDay limita los códigos por usuario en 24 h. Sin este tope, alguien
	// que pidiera un código por minuto para una víctima tendría 5 intentos por
	// minuto y una probabilidad alta de acertar en meses.
	codesPerDay = 10
	// maxLoginAttempts: al llegar a este número de fallos el código se quema.
	maxLoginAttempts = 5
	// useragentMax: tamaño máximo del user agent guardado.
	useragentMax = 200
)

var sixDigitsRe = regexp.MustCompile(`^[0-9]{6}$`)

// WebSession es la vista pública de una sesión web: nunca incluye el hash.
type WebSession struct {
	ID             string
	TelegramUserID int64
	CreatedAt      time.Time
	LastSeenAt     time.Time
	ExpiresAt      time.Time
	RevokedAt      *time.Time
	UserAgent      string
}

// sixDigitCode genera un código de 6 dígitos con crypto/rand.
func sixDigitCode() (string, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	n := binary.BigEndian.Uint32(b[:]) % 1_000_000
	return fmt.Sprintf("%06d", n), nil
}

// CreateLoginCode emite un código de 6 dígitos para el usuario y lo liga al
// navegador (nonce de su cookie). Invalida los códigos vivos anteriores del
// mismo usuario y regresa ErrRateLimited si pidió uno hace menos de un minuto.
// El código en claro se regresa una única vez, para mandarlo por Telegram.
func (s *Store) CreateLoginCode(tgID int64, browserNonce string, now time.Time, ttl time.Duration) (string, error) {
	now = now.UTC()
	if tgID == 0 {
		return "", fmt.Errorf("%w: el usuario de Telegram es obligatorio", ErrInvalid)
	}
	if strings.TrimSpace(browserNonce) == "" {
		return "", fmt.Errorf("%w: falta el nonce del navegador", ErrInvalid)
	}
	if ttl <= 0 {
		return "", fmt.Errorf("%w: el ttl debe ser positivo", ErrInvalid)
	}
	// Todo en una transacción: con la conexión única del store, dos pedidos
	// simultáneos no pueden pasar ambos la verificación del límite.
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var recent int
	if err := tx.QueryRow(`SELECT count(*) FROM login_codes WHERE telegram_user_id = ? AND created_at > ?`,
		tgID, now.Add(-codeRequestEvery).Unix()).Scan(&recent); err != nil {
		return "", err
	}
	if recent > 0 {
		return "", fmt.Errorf("%w: ya se pidió un código hace menos de %v", ErrRateLimited, codeRequestEvery)
	}
	var today int
	if err := tx.QueryRow(`SELECT count(*) FROM login_codes WHERE telegram_user_id = ? AND created_at > ?`,
		tgID, now.Add(-24*time.Hour).Unix()).Scan(&today); err != nil {
		return "", err
	}
	if today >= codesPerDay {
		return "", fmt.Errorf("%w: ya se pidieron %d códigos en 24 h", ErrRateLimited, codesPerDay)
	}
	code, err := sixDigitCode()
	if err != nil {
		return "", err
	}
	id, err := genID()
	if err != nil {
		return "", err
	}
	if _, err := tx.Exec(`UPDATE login_codes SET used_at = ? WHERE telegram_user_id = ? AND used_at IS NULL`,
		now.Unix(), tgID); err != nil {
		return "", err
	}
	_, err = tx.Exec(`INSERT INTO login_codes(id, telegram_user_id, code_hash, browser_hash, attempts, created_at, expires_at)
		VALUES(?,?,?,?,0,?,?)`,
		id, tgID, hashKey(code), hashKey(browserNonce), now.Unix(), now.Add(ttl).Unix())
	if err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return code, nil
}

// burnAttempt suma un intento fallido al código; con maxLoginAttempts queda
// quemado (ya no se puede consumir, ConsumeLoginCode responde ErrExpired).
func burnAttempt(tx *sql.Tx, id string) error {
	_, err := tx.Exec(`UPDATE login_codes SET attempts = attempts + 1 WHERE id = ?`, id)
	return err
}

// ConsumeLoginCode valida el código del usuario para el navegador dado y, si
// acierta, lo marca usado en una sola operación atómica (dos consumos
// simultáneos: solo uno gana). Cada fallo suma un intento; con 5 el código
// queda quemado. Errores: ErrInvalid (código mal o de otro navegador),
// ErrExpired (vencido o quemado), ErrNotFound (no hay código vivo).
func (s *Store) ConsumeLoginCode(tgID int64, browserNonce, code string, now time.Time) error {
	now = now.UTC()
	code = strings.TrimSpace(code)
	if !sixDigitsRe.MatchString(code) {
		return fmt.Errorf("%w: el código debe ser de 6 dígitos", ErrInvalid)
	}
	// Lectura, conteo de intentos y consumo en una sola transacción: con la
	// conexión única, intentos simultáneos no pueden leer el mismo contador y
	// probar más de maxLoginAttempts códigos.
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var id string
	var storedCode, storedBrowser []byte
	var attempts int64
	var expires int64
	err = tx.QueryRow(`SELECT id, code_hash, browser_hash, attempts, expires_at FROM login_codes
		WHERE telegram_user_id = ? AND used_at IS NULL
		ORDER BY created_at DESC, id DESC LIMIT 1`, tgID).
		Scan(&id, &storedCode, &storedBrowser, &attempts, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if now.Unix() > expires {
		return ErrExpired
	}
	if attempts >= maxLoginAttempts {
		return ErrExpired
	}
	if subtle.ConstantTimeCompare(storedBrowser, hashKey(browserNonce)) != 1 {
		if err := burnAttempt(tx, id); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		return fmt.Errorf("%w: el código pertenece a otro navegador", ErrInvalid)
	}
	if subtle.ConstantTimeCompare(storedCode, hashKey(code)) != 1 {
		if err := burnAttempt(tx, id); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		return fmt.Errorf("%w: código incorrecto", ErrInvalid)
	}
	res, err := tx.Exec(`UPDATE login_codes SET used_at = ? WHERE id = ? AND used_at IS NULL AND attempts < ?`,
		now.Unix(), id, maxLoginAttempts)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound // otro consumo se ganó la carrera
	}
	return tx.Commit()
}

// ConsumeLoginCodeByBrowser valida el código vivo ligado al navegador (el
// nonce de su cookie) sin necesitar el id del usuario: el backoffice web
// guarda el usuario en el servidor, así que la cookie solo lleva el nonce.
// Misma semántica y misma atomicidad que ConsumeLoginCode; regresa el id del
// usuario al que pertenecía el código.
func (s *Store) ConsumeLoginCodeByBrowser(browserNonce, code string, now time.Time) (int64, error) {
	now = now.UTC()
	code = strings.TrimSpace(code)
	if strings.TrimSpace(browserNonce) == "" {
		return 0, fmt.Errorf("%w: falta el nonce del navegador", ErrInvalid)
	}
	if !sixDigitsRe.MatchString(code) {
		return 0, fmt.Errorf("%w: el código debe ser de 6 dígitos", ErrInvalid)
	}
	// Lectura, conteo de intentos y consumo en una sola transacción (como
	// ConsumeLoginCode): la conexión única evita carreras entre intentos.
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var id string
	var tgID int64
	var storedCode []byte
	var attempts int64
	var expires int64
	err = tx.QueryRow(`SELECT id, telegram_user_id, code_hash, attempts, expires_at FROM login_codes
		WHERE used_at IS NULL AND browser_hash = ?
		ORDER BY created_at DESC, id DESC LIMIT 1`, hashKey(browserNonce)).
		Scan(&id, &tgID, &storedCode, &attempts, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	if now.Unix() > expires {
		return 0, ErrExpired
	}
	if attempts >= maxLoginAttempts {
		return 0, ErrExpired
	}
	if subtle.ConstantTimeCompare(storedCode, hashKey(code)) != 1 {
		if err := burnAttempt(tx, id); err != nil {
			return 0, err
		}
		if err := tx.Commit(); err != nil {
			return 0, err
		}
		return 0, fmt.Errorf("%w: código incorrecto", ErrInvalid)
	}
	res, err := tx.Exec(`UPDATE login_codes SET used_at = ? WHERE id = ? AND used_at IS NULL AND attempts < ?`,
		now.Unix(), id, maxLoginAttempts)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, ErrNotFound // otro consumo se ganó la carrera
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return tgID, nil
}

// newSessionToken genera 32 bytes aleatorios en base64url (43 caracteres).
func newSessionToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

const wsCols = `id, telegram_user_id, created_at, last_seen_at, expires_at, revoked_at, user_agent`

func scanSession(r scanner) (*WebSession, error) {
	var w WebSession
	var created, seen, expires int64
	var revoked sql.NullInt64
	err := r.Scan(&w.ID, &w.TelegramUserID, &created, &seen, &expires, &revoked, &w.UserAgent)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	w.CreatedAt = time.Unix(created, 0).UTC()
	w.LastSeenAt = time.Unix(seen, 0).UTC()
	w.ExpiresAt = time.Unix(expires, 0).UTC()
	if revoked.Valid {
		t := time.Unix(revoked.Int64, 0).UTC()
		w.RevokedAt = &t
	}
	return &w, nil
}

// CreateWebSession crea una sesión para el usuario y regresa el token en claro
// (se muestra y se guarda en la cookie una única vez) junto a su vista.
func (s *Store) CreateWebSession(tgID int64, ua string, now time.Time, ttl time.Duration) (string, *WebSession, error) {
	now = now.UTC()
	if tgID == 0 {
		return "", nil, fmt.Errorf("%w: el usuario de Telegram es obligatorio", ErrInvalid)
	}
	if ttl <= 0 {
		return "", nil, fmt.Errorf("%w: el ttl debe ser positivo", ErrInvalid)
	}
	ua = strings.TrimSpace(ua)
	if len(ua) > useragentMax {
		ua = ua[:useragentMax]
	}
	token, err := newSessionToken()
	if err != nil {
		return "", nil, err
	}
	id, err := genID()
	if err != nil {
		return "", nil, err
	}
	w := &WebSession{
		ID:             id,
		TelegramUserID: tgID,
		CreatedAt:      now.Truncate(time.Second),
		LastSeenAt:     now.Truncate(time.Second),
		ExpiresAt:      now.Add(ttl).Truncate(time.Second),
		UserAgent:      ua,
	}
	_, err = s.db.Exec(`INSERT INTO web_sessions(id, token_hash, telegram_user_id, created_at, last_seen_at, expires_at, user_agent)
		VALUES(?,?,?,?,?,?,?)`,
		w.ID, hashKey(token), w.TelegramUserID, w.CreatedAt.Unix(), w.LastSeenAt.Unix(), w.ExpiresAt.Unix(), w.UserAgent)
	if err != nil {
		return "", nil, err
	}
	return token, w, nil
}

// GetWebSession busca por id (incluye revocadas).
func (s *Store) GetWebSession(id string) (*WebSession, error) {
	return scanSession(s.db.QueryRow(`SELECT `+wsCols+` FROM web_sessions WHERE id = ?`, id))
}

// ListWebSessions regresa las sesiones de un usuario, de la más nueva a la más
// vieja (incluye revocadas; es la vista que usará el backoffice).
func (s *Store) ListWebSessions(tgID int64) ([]*WebSession, error) {
	rows, err := s.db.Query(`SELECT `+wsCols+` FROM web_sessions WHERE telegram_user_id = ?
		ORDER BY created_at DESC, id DESC`, tgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*WebSession{}
	for rows.Next() {
		w, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// LookupWebSession regresa la sesión activa que corresponde al token, o
// ErrNotFound si no existe, está revocada, expiró o pasó más de idle sin uso.
// Actualiza last_seen_at como máximo una vez por minuto.
func (s *Store) LookupWebSession(raw string, now time.Time, idle time.Duration) (*WebSession, error) {
	if raw == "" {
		return nil, ErrNotFound
	}
	w, err := scanSession(s.db.QueryRow(`SELECT `+wsCols+` FROM web_sessions WHERE token_hash = ?`, hashKey(raw)))
	if err != nil {
		return nil, err
	}
	now = now.UTC()
	if w.RevokedAt != nil {
		return nil, ErrNotFound
	}
	if now.Unix() > w.ExpiresAt.Unix() {
		return nil, ErrNotFound
	}
	if now.Sub(w.LastSeenAt) > idle {
		return nil, ErrNotFound
	}
	if now.Sub(w.LastSeenAt) >= lastUsedEvery {
		if _, err := s.db.Exec(`UPDATE web_sessions SET last_seen_at = ? WHERE id = ?`, now.Unix(), w.ID); err != nil {
			return nil, err
		}
		w.LastSeenAt = now.Truncate(time.Second)
	}
	return w, nil
}

// RevokeWebSession revoca la sesión por id. Es idempotente: revocar de nuevo
// conserva la fecha original. ErrNotFound si no existe.
func (s *Store) RevokeWebSession(id string, now time.Time) error {
	res, err := s.db.Exec(`UPDATE web_sessions SET revoked_at = COALESCE(revoked_at, ?) WHERE id = ?`, now.UTC().Unix(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// RevokeWebSessionsFor revoca todas las sesiones activas del usuario (al
// cerrar sesión en todas partes o al quemar un código de login).
func (s *Store) RevokeWebSessionsFor(tgID int64, now time.Time) error {
	_, err := s.db.Exec(`UPDATE web_sessions SET revoked_at = COALESCE(revoked_at, ?)
		WHERE telegram_user_id = ? AND revoked_at IS NULL`, now.UTC().Unix(), tgID)
	return err
}

// PurgeExpired borra los códigos de login vencidos y las sesiones web vencidas
// de más de 30 días. Regresa cuántas filas borró de cada tabla.
func (s *Store) PurgeExpired(now time.Time) (codes, sessions int, err error) {
	now = now.UTC()
	res, err := s.db.Exec(`DELETE FROM login_codes WHERE expires_at <= ?`, now.Unix())
	if err != nil {
		return 0, 0, err
	}
	n, _ := res.RowsAffected()
	codes = int(n)
	res, err = s.db.Exec(`DELETE FROM web_sessions WHERE expires_at <= ?`, now.Add(-30*24*time.Hour).Unix())
	if err != nil {
		return 0, 0, err
	}
	n, _ = res.RowsAffected()
	sessions = int(n)
	return codes, sessions, nil
}
