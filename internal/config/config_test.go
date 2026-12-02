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
