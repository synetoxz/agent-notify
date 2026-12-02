package store

import (
	"bytes"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

var sixDigitCodeRe = regexp.MustCompile(`^[0-9]{6}$`)
var webTokenRe = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// countLoginCodes y countWebSessions cuentan filas para las pruebas.
func countLoginCodes(s *Store) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT count(*) FROM login_codes`).Scan(&n)
	return n, err
}

func countWebSessions(s *Store) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT count(*) FROM web_sessions`).Scan(&n)
	return n, err
}

func TestLoginCodeHappyPath(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	now := time.Unix(1_800_000_000, 0)

	code, err := s.CreateLoginCode(42, "nonce-navegador", now, 10*time.Minute)
	if err != nil {
		t.Fatalf("CreateLoginCode: %v", err)
	}
	if !sixDigitCodeRe.MatchString(code) {
		t.Fatalf("código con formato inesperado: %q", code)
	}
	if err := s.ConsumeLoginCode(42, "nonce-navegador", code, now.Add(time.Second)); err != nil {
		t.Fatalf("ConsumeLoginCode: %v", err)
	}
	// Ya consumido: no hay código vivo para ese usuario.
	if err := s.ConsumeLoginCode(42, "nonce-navegador", code, now.Add(2*time.Second)); !errors.Is(err, ErrNotFound) {
		t.Errorf("segundo consumo = %v, quiero ErrNotFound", err)
	}
}

func TestLoginCodeRateLimit(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	t0 := time.Unix(1_800_000_000, 0)
	if _, err := s.CreateLoginCode(42, "nonce", t0, time.Hour); err != nil {
		t.Fatal(err)
	}
	// Dentro de la ventana de 60 s: ErrRateLimited.
	for _, step := range []time.Duration{time.Second, 30 * time.Second, 59 * time.Second} {
		if _, err := s.CreateLoginCode(42, "nonce", t0.Add(step), time.Hour); !errors.Is(err, ErrRateLimited) {
			t.Errorf("a +%v: err = %v, quiero ErrRateLimited", step, err)
		}
	}
	// Pasado el minuto, ya puede pedir otro.
	code, err := s.CreateLoginCode(42, "nonce", t0.Add(61*time.Second), time.Hour)
	if err != nil {
		t.Fatalf("a +61s: %v", err)
	}
	if err := s.ConsumeLoginCode(42, "nonce", code, t0.Add(62*time.Second)); err != nil {
		t.Errorf("consumo del código nuevo: %v", err)
	}
	// El límite es por usuario: otro usuario pide sin problema.
	if _, err := s.CreateLoginCode(7, "nonce", t0.Add(61*time.Second), time.Hour); err != nil {
		t.Errorf("otro usuario: %v", err)
	}
}

// Pedir un código nuevo invalida el anterior: ya no se puede consumir.
func TestLoginCodeInvalidatesPrevious(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	t0 := time.Unix(1_800_000_000, 0)
	viejo, err := s.CreateLoginCode(42, "nonce", t0, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	nuevo, err := s.CreateLoginCode(42, "nonce", t0.Add(61*time.Second), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ConsumeLoginCode(42, "nonce", viejo, t0.Add(62*time.Second)); !errors.Is(err, ErrInvalid) {
		t.Errorf("código viejo = %v, quiero ErrInvalid", err)
	}
	if err := s.ConsumeLoginCode(42, "nonce", nuevo, t0.Add(62*time.Second)); err != nil {
		t.Errorf("código nuevo = %v", err)
	}
}

func TestConsumeLoginCodeErrors(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	t0 := time.Unix(1_800_000_000, 0)

	// Sin código para el usuario: ErrNotFound.
	if err := s.ConsumeLoginCode(42, "nonce", "123456", t0); !errors.Is(err, ErrNotFound) {
		t.Errorf("sin código = %v, quiero ErrNotFound", err)
	}
	code, err := s.CreateLoginCode(42, "nonce-bueno", t0, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	// Código de otro navegador: ErrInvalid (y cuenta como intento).
	if err := s.ConsumeLoginCode(42, "otro-navegador", code, t0.Add(time.Second)); !errors.Is(err, ErrInvalid) {
		t.Errorf("otro navegador = %v, quiero ErrInvalid", err)
	}
	// Código mal escrito: ErrInvalid.
	if err := s.ConsumeLoginCode(42, "nonce-bueno", "000000", t0.Add(2*time.Second)); !errors.Is(err, ErrInvalid) {
		t.Errorf("código mal = %v, quiero ErrInvalid", err)
	}
	for _, bad := range []string{"", "12345", "1234567", "12345a", "12 456"} {
		if err := s.ConsumeLoginCode(42, "nonce-bueno", bad, t0.Add(3*time.Second)); !errors.Is(err, ErrInvalid) {
			t.Errorf("código %q = %v, quiero ErrInvalid", bad, err)
		}
	}
	// Vencido: ErrExpired.
	if err := s.ConsumeLoginCode(42, "nonce-bueno", code, t0.Add(2*time.Hour)); !errors.Is(err, ErrExpired) {
		t.Errorf("vencido = %v, quiero ErrExpired", err)
	}
	// Usuario distinto no ve el código de 42.
	if err := s.ConsumeLoginCode(7, "nonce-bueno", code, t0.Add(time.Second)); !errors.Is(err, ErrNotFound) {
		t.Errorf("otro usuario = %v, quiero ErrNotFound", err)
	}
}

// Cinco fallos queman el código: el código correcto ya no sirve (ErrExpired).
func TestLoginCodeBurnsAfterFiveAttempts(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	t0 := time.Unix(1_800_000_000, 0)
	code, err := s.CreateLoginCode(42, "nonce", t0, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= maxLoginAttempts; i++ {
		if err := s.ConsumeLoginCode(42, "nonce", "999999", t0.Add(time.Duration(i)*time.Second)); !errors.Is(err, ErrInvalid) {
			t.Fatalf("intento %d: err = %v, quiero ErrInvalid", i, err)
		}
	}
	if err := s.ConsumeLoginCode(42, "nonce", code, t0.Add(10*time.Second)); !errors.Is(err, ErrExpired) {
		t.Errorf("tras quemarse = %v, quiero ErrExpired", err)
	}
	// Y cualquier intento posterior sigue quemado (ErrExpired), no reintenta.
	if err := s.ConsumeLoginCode(42, "nonce", "999999", t0.Add(11*time.Second)); !errors.Is(err, ErrExpired) {
		t.Errorf("tras quemarse, otro intento = %v, quiero ErrExpired", err)
	}
}

// Carrera: dos goroutines consumen el mismo código y solo una gana.
func TestConsumeLoginCodeRace(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	t0 := time.Unix(1_800_000_000, 0)
	code, err := s.CreateLoginCode(42, "nonce", t0, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	const n = 2
	errs := make([]error, n)
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func(i int) {
			defer wg.Done()
			errs[i] = s.ConsumeLoginCode(42, "nonce", code, t0.Add(time.Second))
		}(i)
	}
	wg.Wait()
	wins := 0
	for _, err := range errs {
		switch {
		case err == nil:
			wins++
		case errors.Is(err, ErrNotFound):
			// el perdedor de la carrera
		default:
			t.Errorf("error inesperado en la carrera: %v", err)
		}
	}
	if wins != 1 {
		t.Errorf("ganaron %d consumos, quiero exactamente 1", wins)
	}
}

func TestCreateLoginCodeValidation(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	now := time.Now()
	if _, err := s.CreateLoginCode(0, "nonce", now, time.Hour); !errors.Is(err, ErrInvalid) {
		t.Errorf("sin usuario = %v, quiero ErrInvalid", err)
	}
	if _, err := s.CreateLoginCode(42, "  ", now, time.Hour); !errors.Is(err, ErrInvalid) {
		t.Errorf("sin nonce = %v, quiero ErrInvalid", err)
	}
	if _, err := s.CreateLoginCode(42, "nonce", now, 0); !errors.Is(err, ErrInvalid) {
		t.Errorf("ttl 0 = %v, quiero ErrInvalid", err)
	}
}

func TestWebSessionFlow(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	t0 := time.Unix(1_800_000_000, 0)

	token, w, err := s.CreateWebSession(42, " Mozilla/5.0 ", t0, time.Hour)
	if err != nil {
		t.Fatalf("CreateWebSession: %v", err)
	}
	if !webTokenRe.MatchString(token) {
		t.Fatalf("token con formato inesperado: %q", token)
	}
	if w.ID == "" || w.TelegramUserID != 42 || w.UserAgent != "Mozilla/5.0" {
		t.Errorf("sesión = %+v", w)
	}
	if !w.CreatedAt.Equal(t0.UTC()) || !w.ExpiresAt.Equal(t0.Add(time.Hour).UTC()) {
		t.Errorf("tiempos = %v / %v", w.CreatedAt, w.ExpiresAt)
	}
	got, err := s.LookupWebSession(token, t0.Add(time.Minute), 10*time.Minute)
	if err != nil {
		t.Fatalf("LookupWebSession: %v", err)
	}
	if got.ID != w.ID || got.TelegramUserID != 42 {
		t.Errorf("lookup = %+v", got)
	}
	// Token ajeno o vacío: ErrNotFound.
	if _, err := s.LookupWebSession(strings.Repeat("A", 43), t0, time.Minute); !errors.Is(err, ErrNotFound) {
		t.Errorf("token inventado = %v, quiero ErrNotFound", err)
	}
	if _, err := s.LookupWebSession("", t0, time.Minute); !errors.Is(err, ErrNotFound) {
		t.Errorf("token vacío = %v, quiero ErrNotFound", err)
	}
}

func TestWebSessionExpiryAndIdle(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	t0 := time.Unix(1_800_000_000, 0)
	token, w, err := s.CreateWebSession(42, "ua", t0, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	// Expirada por ttl.
	if _, err := s.LookupWebSession(token, t0.Add(2*time.Hour), time.Hour); !errors.Is(err, ErrNotFound) {
		t.Errorf("expirada = %v, quiero ErrNotFound", err)
	}
	// Revocada.
	if err := s.RevokeWebSession(w.ID, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LookupWebSession(token, t0.Add(time.Minute), time.Hour); !errors.Is(err, ErrNotFound) {
		t.Errorf("revocada = %v, quiero ErrNotFound", err)
	}
}

func TestWebSessionIdle(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	t0 := time.Unix(1_800_000_000, 0)
	const idle = 10 * time.Minute
	enLimite, _, err := s.CreateWebSession(42, "ua", t0, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	olvidada, _, err := s.CreateWebSession(43, "ua", t0, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	// Justo dentro del idle: viva (y el lookup refresca last_seen_at).
	if _, err := s.LookupWebSession(enLimite, t0.Add(idle), idle); err != nil {
		t.Errorf("en el límite del idle = %v", err)
	}
	// Una sesión nunca usada, un segundo más allá del idle: muerta.
	if _, err := s.LookupWebSession(olvidada, t0.Add(idle+time.Second), idle); !errors.Is(err, ErrNotFound) {
		t.Errorf("pasado el idle = %v, quiero ErrNotFound", err)
	}
	// La primera, recién refrescada, sigue viva más allá del idle original.
	if _, err := s.LookupWebSession(enLimite, t0.Add(idle+time.Second), idle); err != nil {
		t.Errorf("refrescada = %v, debería seguir viva", err)
	}
}

// El last_seen_at se actualiza como mucho una vez por minuto.
func TestWebSessionLastSeenThrottle(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	t0 := time.Unix(1_800_000_000, 0)
	token, w, err := s.CreateWebSession(42, "ua", t0, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		at   time.Duration
		want time.Duration
	}{{0, 0}, {30 * time.Second, 0}, {61 * time.Second, 61 * time.Second}, {90 * time.Second, 61 * time.Second}} {
		if _, err := s.LookupWebSession(token, t0.Add(step.at), time.Hour); err != nil {
			t.Fatal(err)
		}
		got, _ := s.GetWebSession(w.ID)
		if !got.LastSeenAt.Equal(t0.Add(step.want).UTC()) {
			t.Errorf("tras lookup en +%v: last_seen_at = %v, quiero +%v", step.at, got.LastSeenAt, step.want)
		}
	}
}

func TestWebSessionRevoke(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	t0 := time.Unix(1_800_000_000, 0)
	token, w, err := s.CreateWebSession(42, "ua", t0, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeWebSession(w.ID, t0.Add(time.Hour)); err != nil {
		t.Fatalf("RevokeWebSession: %v", err)
	}
	// Idempotente: la fecha original no cambia.
	if err := s.RevokeWebSession(w.ID, t0.Add(2*time.Hour)); err != nil {
		t.Fatalf("segunda revocación: %v", err)
	}
	got, err := s.GetWebSession(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.RevokedAt == nil || !got.RevokedAt.Equal(t0.Add(time.Hour).UTC()) {
		t.Errorf("revoked_at = %v, quiero la fecha de la primera revocación", got.RevokedAt)
	}
	if _, err := s.LookupWebSession(token, t0.Add(2*time.Hour), time.Hour); !errors.Is(err, ErrNotFound) {
		t.Errorf("revocada = %v, quiero ErrNotFound", err)
	}
	if err := s.RevokeWebSession("noexiste", t0); !errors.Is(err, ErrNotFound) {
		t.Errorf("revocar inexistente = %v, quiero ErrNotFound", err)
	}
}

// RevokeWebSessionsFor revoca todas las sesiones del usuario y solo las suyas.
func TestRevokeWebSessionsFor(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	t0 := time.Unix(1_800_000_000, 0)
	t7, _, err := s.CreateWebSession(7, "ua", t0, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t7b, _, err := s.CreateWebSession(7, "ua", t0, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t8, _, err := s.CreateWebSession(8, "ua", t0, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeWebSessionsFor(7, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	for _, tok := range []string{t7, t7b} {
		if _, err := s.LookupWebSession(tok, t0.Add(2*time.Minute), time.Hour); !errors.Is(err, ErrNotFound) {
			t.Errorf("sesión del usuario 7 = %v, quiero ErrNotFound", err)
		}
	}
	if _, err := s.LookupWebSession(t8, t0.Add(2*time.Minute), time.Hour); err != nil {
		t.Errorf("sesión del usuario 8 no debe verse afectada: %v", err)
	}
	// Segunda llamada: sin error aunque ya no hay activas.
	if err := s.RevokeWebSessionsFor(7, t0.Add(3*time.Minute)); err != nil {
		t.Errorf("revocación repetida = %v", err)
	}
}

func TestCreateWebSessionValidation(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	now := time.Now()
	if _, _, err := s.CreateWebSession(0, "ua", now, time.Hour); !errors.Is(err, ErrInvalid) {
		t.Errorf("sin usuario = %v, quiero ErrInvalid", err)
	}
	if _, _, err := s.CreateWebSession(42, "ua", now, -time.Minute); !errors.Is(err, ErrInvalid) {
		t.Errorf("ttl negativo = %v, quiero ErrInvalid", err)
	}
}

func TestGetWebSessionNotFound(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	if _, err := s.GetWebSession("noexiste"); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetWebSession inexistente = %v, quiero ErrNotFound", err)
	}
}

// Ni el código de login ni el token de sesión deben quedar en claro en la
// base (ni en el WAL): reusa el escaneo de archivos de agentkeys_test.go.
func TestWebAuthPlaintextNotStored(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "test.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	code, err := s.CreateLoginCode(42, "nonce", time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := s.CreateWebSession(42, "ua", time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	secrets := map[string]string{"código": code, "token": token}
	check := func(stage string) {
		files, _ := os.ReadDir(dir)
		for _, f := range files {
			b, err := os.ReadFile(filepath.Join(dir, f.Name()))
			if errors.Is(err, os.ErrNotExist) {
				continue // SQLite borró un archivo temporal entre ReadDir y ReadFile
			}
			if err != nil {
				t.Fatal(err)
			}
			for name, secret := range secrets {
				if bytes.Contains(b, []byte(secret)) {
					t.Errorf("%s: el %s aparece en %s", stage, name, f.Name())
				}
			}
		}
	}
	check("con WAL abierto")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	check("tras cerrar")
}

func TestPurgeExpired(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	t0 := time.Unix(1_800_000_000, 0)
	// Código viejo (vencido) y código fresco.
	if _, err := s.CreateLoginCode(1, "nonce", t0.Add(-2*time.Hour), time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateLoginCode(2, "nonce", t0.Add(-61*time.Minute), time.Hour); err != nil {
		t.Fatal(err)
	}
	fresco, err := s.CreateLoginCode(3, "nonce", t0, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	// Sesiones: una vencida hace 40 días, una vencida hace 10 (fuera de la
	// ventana de 30 días) y una viva.
	if _, _, err := s.CreateWebSession(1, "ua", t0.Add(-41*24*time.Hour), time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CreateWebSession(2, "ua", t0.Add(-11*24*time.Hour), time.Hour); err != nil {
		t.Fatal(err)
	}
	tokenVivo, _, err := s.CreateWebSession(3, "ua", t0, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	codes, sessions, err := s.PurgeExpired(t0)
	if err != nil {
		t.Fatalf("PurgeExpired: %v", err)
	}
	if codes != 2 || sessions != 1 {
		t.Errorf("purge = codes %d, sessions %d; quiero 2 y 1", codes, sessions)
	}
	// En la base quedan solo el código y la sesión frescos.
	if n, _ := countLoginCodes(s); n != 1 {
		t.Errorf("login_codes = %d, quiero 1", n)
	}
	if n, _ := countWebSessions(s); n != 2 {
		t.Errorf("web_sessions = %d, quiero 2 (la vencida hace 10 días aún no se borra)", n)
	}
	if err := s.ConsumeLoginCode(3, "nonce", fresco, t0.Add(time.Second)); err != nil {
		t.Errorf("código fresco sobrevivió mal: %v", err)
	}
	if _, err := s.LookupWebSession(tokenVivo, t0.Add(time.Second), time.Hour); err != nil {
		t.Errorf("sesión viva sobrevivió mal: %v", err)
	}
	// Otro purge: ya no hay nada que borrar.
	if codes, sessions, err := s.PurgeExpired(t0); err != nil || codes != 0 || sessions != 0 {
		t.Errorf("segundo purge = %d, %d, %v; quiero 0, 0, nil", codes, sessions, err)
	}
}

// Una base de antes de la fase 2 (sin las tablas nuevas) se migra al abrir:
// las tablas se crean y todo funciona; reabrir no vuelve a migrar nada.
func TestMigrateOldDBGetsWebTables(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	// Una base vieja: solo equipos, sin login_codes/web_sessions/audit_log.
	_, err = db.Exec(`CREATE TABLE teams (
  id TEXT PRIMARY KEY, slug TEXT NOT NULL UNIQUE, name TEXT NOT NULL,
  chat_id TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
INSERT INTO teams(id, slug, name, created_at, updated_at) VALUES('t1', 'default', 'Default', 1, 1);`)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()

	base := time.Unix(1_800_000_000, 0)
	for round := 0; round < 2; round++ {
		s, err := Open(path, "")
		if err != nil {
			t.Fatalf("Open (vuelta %d): %v", round, err)
		}
		tm, err := s.GetTeam("t1")
		if err != nil {
			t.Fatalf("GetTeam: %v", err)
		}
		if tm.Slug != "default" {
			t.Errorf("slug = %q", tm.Slug)
		}
		// El reloj avanza entre vueltas (el código anterior sigue en su
		// ventana de 60 s).
		now := base.Add(time.Duration(round) * time.Minute)
		code, err := s.CreateLoginCode(42, "nonce", now, time.Hour)
		if err != nil {
			t.Fatalf("CreateLoginCode (vuelta %d): %v", round, err)
		}
		if err := s.ConsumeLoginCode(42, "nonce", code, now.Add(time.Second)); err != nil {
			t.Fatalf("ConsumeLoginCode: %v", err)
		}
		if _, _, err := s.CreateWebSession(42, "ua", now, time.Hour); err != nil {
			t.Fatalf("CreateWebSession: %v", err)
		}
		if err := s.Audit(AuditEntry{At: now, Actor: "admin-token", Action: "login.ok", Target: "42"}); err != nil {
			t.Fatalf("Audit: %v", err)
		}
		if evs, err := s.ListAudit(AuditFilter{}); err != nil || len(evs) != round+1 {
			t.Fatalf("ListAudit (vuelta %d): %d eventos, %v", round, len(evs), err)
		}
		s.Close()
	}
}

// otherCode regresa un código de 6 dígitos distinto de code.
func otherCode(code string) string {
	if code == "000000" {
		return "000001"
	}
	return "000000"
}

// Intentos fallidos simultáneos no pueden saltarse el límite: el contador no
// pasa de maxLoginAttempts y después el código correcto ya no sirve.
func TestConsumeLoginCodeConcurrentWrongGuesses(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	t0 := time.Unix(1_800_000_000, 0)
	code, err := s.CreateLoginCode(42, "nonce", t0, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	invalid := 0
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.ConsumeLoginCode(42, "nonce", otherCode(code), t0.Add(time.Second)); errors.Is(err, ErrInvalid) {
				mu.Lock()
				invalid++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if invalid != maxLoginAttempts {
		t.Errorf("intentos evaluados = %d, quiero exactamente %d (el resto debe ser ErrExpired)", invalid, maxLoginAttempts)
	}
	var attempts int
	if err := s.db.QueryRow(`SELECT attempts FROM login_codes WHERE telegram_user_id = 42`).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if attempts != maxLoginAttempts {
		t.Errorf("attempts = %d, quiero %d", attempts, maxLoginAttempts)
	}
	if err := s.ConsumeLoginCode(42, "nonce", code, t0.Add(2*time.Second)); !errors.Is(err, ErrExpired) {
		t.Errorf("código correcto tras quemarse = %v, quiero ErrExpired", err)
	}
}

// Pedidos simultáneos de código: solo uno pasa el límite de un minuto.
func TestCreateLoginCodeConcurrent(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	t0 := time.Unix(1_800_000_000, 0)
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok, limited := 0, 0
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.CreateLoginCode(42, "nonce", t0, time.Hour)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				ok++
			case errors.Is(err, ErrRateLimited):
				limited++
			default:
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if ok != 1 || limited != 9 {
		t.Errorf("ok=%d limitados=%d, quiero 1 y 9", ok, limited)
	}
	if n, _ := countLoginCodes(s); n != 1 {
		t.Errorf("códigos en la base = %d, quiero 1", n)
	}
}

// Tope diario: con un código por minuto, al 11.º del día ya no se emite.
func TestLoginCodeDailyCap(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	t0 := time.Unix(1_800_000_000, 0)
	for i := range codesPerDay {
		if _, err := s.CreateLoginCode(42, "nonce", t0.Add(time.Duration(i)*2*time.Minute), time.Minute); err != nil {
			t.Fatalf("código %d: %v", i+1, err)
		}
	}
	if _, err := s.CreateLoginCode(42, "nonce", t0.Add(time.Duration(codesPerDay)*2*time.Minute), time.Minute); !errors.Is(err, ErrRateLimited) {
		t.Errorf("código %d del día: err = %v, quiero ErrRateLimited", codesPerDay+1, err)
	}
	if _, err := s.CreateLoginCode(42, "nonce", t0.Add(25*time.Hour), time.Minute); err != nil {
		t.Errorf("al día siguiente: %v", err)
	}
	if _, err := s.CreateLoginCode(43, "nonce", t0.Add(time.Duration(codesPerDay)*2*time.Minute), time.Minute); err != nil {
		t.Errorf("otro usuario no comparte el tope: %v", err)
	}
}
