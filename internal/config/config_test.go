package config

import (
	"fmt"
	"strings"
	"testing"
)

// deprecated resume cfg.Deprecated como texto para las aserciones.
type deprecated struct{ cfg *Config }

func (d deprecated) String() string { return fmt.Sprint(d.cfg.Deprecated) }

func TestAPITokenNueva(t *testing.T) {
	t.Setenv("ATC_API_TOKEN", "nuevo-token-de-mas-de-32-caracteres")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.APIToken != "nuevo-token-de-mas-de-32-caracteres" {
		t.Errorf("APIToken = %q", cfg.APIToken)
	}
	if strings.Contains(deprecated{&cfg}.String(), "NOTIFY_") {
		t.Errorf("warning inesperado con la variable nueva: %s", deprecated{&cfg}.String())
	}
}

func TestAPITokenViejaConWarning(t *testing.T) {
	t.Setenv("NOTIFY_API_TOKEN", "viejo-token-de-mas-de-32-caracteres")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.APIToken != "viejo-token-de-mas-de-32-caracteres" {
		t.Errorf("APIToken = %q", cfg.APIToken)
	}
	out := deprecated{&cfg}.String()
	if len(cfg.Deprecated) != 1 {
		t.Errorf("se esperaba exactamente un warning de variable obsoleta, hubo: %s", out)
	}
	for _, nombre := range []string{"ATC_API_TOKEN", "NOTIFY_API_TOKEN"} {
		if !strings.Contains(out, nombre) {
			t.Errorf("el warning debe nombrar %q: %s", nombre, out)
		}
	}
	if strings.Contains(out, "viejo-token") /* nunca el valor */ {
		t.Errorf("el warning no debe incluir el valor: %s", out)
	}
}

func TestAPITokenAmbasGanaNueva(t *testing.T) {
	t.Setenv("ATC_API_TOKEN", "nuevo-token-de-mas-de-32-caracteres")
	t.Setenv("NOTIFY_API_TOKEN", "viejo-token-de-mas-de-32-caracteres")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.APIToken != "nuevo-token-de-mas-de-32-caracteres" {
		t.Errorf("con ambas variables gana ATC_API_TOKEN; APIToken = %q", cfg.APIToken)
	}
	if strings.Contains(deprecated{&cfg}.String(), "NOTIFY_") {
		t.Errorf("no debe haber warning si la variable nueva está: %s", deprecated{&cfg}.String())
	}
}

func TestPortNueva(t *testing.T) {
	t.Setenv("ATC_PORT", "9000")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Port != 9000 {
		t.Errorf("Port = %d", cfg.Port)
	}
}

func TestPortViejaConWarning(t *testing.T) {
	t.Setenv("NOTIFY_PORT", "9000")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Port != 9000 {
		t.Errorf("Port = %d", cfg.Port)
	}
	out := deprecated{&cfg}.String()
	if len(cfg.Deprecated) != 1 {
		t.Errorf("se esperaba exactamente un warning de variable obsoleta, hubo: %s", out)
	}
	for _, nombre := range []string{"ATC_PORT", "NOTIFY_PORT"} {
		if !strings.Contains(out, nombre) {
			t.Errorf("el warning debe nombrar %q: %s", nombre, out)
		}
	}
}

func TestPortAmbasGanaNueva(t *testing.T) {
	t.Setenv("ATC_PORT", "9000")
	t.Setenv("NOTIFY_PORT", "9001")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Port != 9000 {
		t.Errorf("con ambas variables gana ATC_PORT; Port = %d", cfg.Port)
	}
	if strings.Contains(deprecated{&cfg}.String(), "NOTIFY_") {
		t.Errorf("no debe haber warning si la variable nueva está: %s", deprecated{&cfg}.String())
	}
}

func TestPortInvalidaMencionaLaVariableUsada(t *testing.T) {
	t.Setenv("ATC_PORT", "no-es-numero")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "ATC_PORT") {
		t.Errorf("el error debe mencionar ATC_PORT: %v", err)
	}
}

func TestUIDefaultYOff(t *testing.T) {
	cfg, err := Load()
	if err != nil {
		t.Fatalf("default: %v", err)
	}
	if !cfg.UI {
		t.Error("sin ATC_UI el backoffice debe estar activado")
	}
	t.Setenv("ATC_UI", "off")
	cfg, err = Load()
	if err != nil || cfg.UI {
		t.Errorf("ATC_UI=off: UI=%v err=%v; quiero false, nil", cfg.UI, err)
	}
	t.Setenv("ATC_UI", "on")
	if cfg, err = Load(); err != nil || !cfg.UI {
		t.Errorf("ATC_UI=on: UI=%v err=%v", cfg.UI, err)
	}
}

func TestUIValorInvalido(t *testing.T) {
	t.Setenv("ATC_UI", "quizá")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "ATC_UI") {
		t.Errorf("el error debe mencionar ATC_UI: %v", err)
	}
}

func TestPublicURL(t *testing.T) {
	t.Setenv("ATC_PUBLIC_URL", "https://atc.example.com")
	cfg, err := Load()
	if err != nil || cfg.PublicURL != "https://atc.example.com" {
		t.Errorf("PublicURL = %q, err = %v", cfg.PublicURL, err)
	}
	for _, bad := range []string{"atc.example.com", "ftp://x", "https://"} {
		t.Setenv("ATC_PUBLIC_URL", bad)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "ATC_PUBLIC_URL") {
			t.Errorf("ATC_PUBLIC_URL=%q: se esperaba error, hubo %v", bad, err)
		}
	}
}

func TestAuditRetentionDays(t *testing.T) {
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.AuditRetentionDays != 180 {
		t.Errorf("default = %d, quiero 180", cfg.AuditRetentionDays)
	}
	t.Setenv("ATC_AUDIT_RETENTION_DAYS", "30")
	if cfg, err = Load(); err != nil || cfg.AuditRetentionDays != 30 {
		t.Errorf("30 días = %d, %v", cfg.AuditRetentionDays, err)
	}
	t.Setenv("ATC_AUDIT_RETENTION_DAYS", "0")
	if cfg, err = Load(); err != nil || cfg.AuditRetentionDays != 0 {
		t.Errorf("0 días = %d, %v; 0 es válido (no purgar)", cfg.AuditRetentionDays, err)
	}
	for _, bad := range []string{"-1", "x", "30.5"} {
		t.Setenv("ATC_AUDIT_RETENTION_DAYS", bad)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "ATC_AUDIT_RETENTION_DAYS") {
			t.Errorf("ATC_AUDIT_RETENTION_DAYS=%q: se esperaba error, hubo %v", bad, err)
		}
	}
}
