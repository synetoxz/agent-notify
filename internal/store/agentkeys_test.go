package store

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

var rawKeyRe = regexp.MustCompile(`^asn_[a-z0-9]{8}_[A-Za-z0-9_-]{43}$`)

func TestAgentKeyCreateLookup(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	tm := createTeamFor(t, s, 1)
	now := time.Unix(1_800_000_000, 0)

	k, raw, err := s.CreateAgentKey(tm.ID, " ci-bot ", []string{"ask", "notify", "ask"}, now)
	if err != nil {
		t.Fatalf("CreateAgentKey: %v", err)
	}
	if !rawKeyRe.MatchString(raw) {
		t.Fatalf("formato de llave inesperado: %q", raw)
	}
	if !strings.HasPrefix(raw, "asn_"+k.Prefix+"_") {
		t.Errorf("el prefijo %q no coincide con la llave", k.Prefix)
	}
	if k.Name != "ci-bot" || strings.Join(k.Scopes, ",") != "ask,notify" {
		t.Errorf("normalización: name=%q scopes=%v", k.Name, k.Scopes)
	}

	got, err := s.LookupAgentKey(raw, now)
	if err != nil {
		t.Fatalf("LookupAgentKey: %v", err)
	}
	if got.ID != k.ID || got.TeamID != tm.ID || !got.Has(ScopeAsk) || !got.Has(ScopeNotify) {
		t.Errorf("lookup = %+v", got)
	}
	if got.LastUsedAt == nil || !got.LastUsedAt.Equal(now.UTC()) {
		t.Errorf("last_used_at = %v, quiero %v", got.LastUsedAt, now.UTC())
	}
}

func TestAgentKeyLookupRejects(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	tm := createTeamFor(t, s, 1)
	now := time.Now()
	k, raw, err := s.CreateAgentKey(tm.ID, "bot", []string{ScopeNotify}, now)
	if err != nil {
		t.Fatal(err)
	}

	// Llaves casi correctas: el último carácter cambiado, sin prefijo, truncada…
	last := raw[:len(raw)-1] + string("AB"[bytesIndex(raw[len(raw)-1])])
	cases := map[string]string{
		"vacía":           "",
		"sin prefijo":     strings.TrimPrefix(raw, "asn_"),
		"último alterado": last,
		"truncada":        raw[:len(raw)-2],
		"con espacio":     raw + " ",
		"token admin":     "0123456789abcdef0123456789abcdef", // gitleaks:allow (no es real)
	}
	for name, in := range cases {
		if _, err := s.LookupAgentKey(in, now); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: err = %v, quiero ErrNotFound", name, err)
		}
	}

	if err := s.RevokeAgentKey(k.ID, now); err != nil {
		t.Fatalf("RevokeAgentKey: %v", err)
	}
	if _, err := s.LookupAgentKey(raw, now); !errors.Is(err, ErrNotFound) {
		t.Errorf("revocada: err = %v, quiero ErrNotFound", err)
	}
}

// bytesIndex regresa 1 si c es 'A' (para cambiarlo por 'B') y 0 en otro caso.
func bytesIndex(c byte) int {
	if c == 'A' {
		return 1
	}
	return 0
}

func TestAgentKeyRevokeIdempotent(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	tm := createTeamFor(t, s, 1)
	t0 := time.Unix(1_800_000_000, 0)
	k, _, err := s.CreateAgentKey(tm.ID, "bot", []string{ScopeAsk}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeAgentKey(k.ID, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeAgentKey(k.ID, t0.Add(2*time.Hour)); err != nil {
		t.Fatalf("segunda revocación: %v", err)
	}
	got, err := s.GetAgentKey(k.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.RevokedAt == nil || !got.RevokedAt.Equal(t0.Add(time.Hour).UTC()) {
		t.Errorf("revoked_at = %v, quiero la fecha de la primera revocación", got.RevokedAt)
	}
	if err := s.RevokeAgentKey("noexiste", t0); !errors.Is(err, ErrNotFound) {
		t.Errorf("revocar inexistente = %v, quiero ErrNotFound", err)
	}
}

func TestAgentKeyLastUsedThrottle(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	tm := createTeamFor(t, s, 1)
	t0 := time.Unix(1_800_000_000, 0)
	k, raw, err := s.CreateAgentKey(tm.ID, "bot", []string{ScopeAsk}, t0)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		at   time.Duration
		want time.Duration
	}{{0, 0}, {30 * time.Second, 0}, {61 * time.Second, 61 * time.Second}, {90 * time.Second, 61 * time.Second}} {
		if _, err := s.LookupAgentKey(raw, t0.Add(step.at)); err != nil {
			t.Fatal(err)
		}
		got, _ := s.GetAgentKey(k.ID)
		if got.LastUsedAt == nil || !got.LastUsedAt.Equal(t0.Add(step.want).UTC()) {
			t.Errorf("tras lookup en +%v: last_used_at = %v, quiero +%v", step.at, got.LastUsedAt, step.want)
		}
	}
}

func TestAgentKeyValidation(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	tm := createTeamFor(t, s, 1)
	now := time.Now()
	cases := []struct {
		name, team, keyName string
		scopes              []string
	}{
		{"sin equipo", "", "bot", []string{ScopeAsk}},
		{"equipo inexistente", "noexiste", "bot", []string{ScopeAsk}},
		{"sin nombre", tm.ID, "  ", []string{ScopeAsk}},
		{"nombre largo", tm.ID, strings.Repeat("ñ", 101), []string{ScopeAsk}},
		{"sin permisos", tm.ID, "bot", nil},
		{"permiso inválido", tm.ID, "bot", []string{"ask", "admin"}},
	}
	for _, c := range cases {
		if _, _, err := s.CreateAgentKey(c.team, c.keyName, c.scopes, now); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, quiero ErrInvalid", c.name, err)
		}
	}
}

func TestAgentKeyListAndCascade(t *testing.T) {
	s := openTemp(t)
	defer s.Close()
	a := createTeamFor(t, s, 1)
	b := createTeamFor(t, s, 2)
	t0 := time.Unix(1_800_000_000, 0)
	for i, team := range []string{a.ID, a.ID, b.ID} {
		if _, _, err := s.CreateAgentKey(team, "bot", []string{ScopeAsk}, t0.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	la, _ := s.ListAgentKeys(a.ID)
	all, _ := s.ListAgentKeys("")
	if len(la) != 2 || len(all) != 3 {
		t.Fatalf("list: equipo A=%d, todas=%d", len(la), len(all))
	}
	if !la[0].CreatedAt.After(la[1].CreatedAt) {
		t.Errorf("orden: quiero la más nueva primero")
	}
	empty, err := s.ListAgentKeys("sin-llaves")
	if err != nil || empty == nil || len(empty) != 0 {
		t.Errorf("lista vacía = %v, %v; quiero slice vacío no nil", empty, err)
	}

	if err := s.DeleteTeam(a.ID); err != nil {
		t.Fatal(err)
	}
	if all, _ := s.ListAgentKeys(""); len(all) != 1 {
		t.Errorf("tras borrar el equipo quedan %d llaves, quiero 1", len(all))
	}
}

// La llave en claro no debe quedar en ningún archivo de la base.
func TestAgentKeyPlaintextNotStored(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "test.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	tm := createTeamFor(t, s, 1)
	_, raw, err := s.CreateAgentKey(tm.ID, "bot", []string{ScopeAsk}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	secret := raw[strings.LastIndex(raw, "_")+1:]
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
			if bytes.Contains(b, []byte(secret)) {
				t.Errorf("%s: el secreto aparece en %s", stage, f.Name())
			}
		}
	}
	check("con WAL abierto")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	check("tras cerrar")
}
