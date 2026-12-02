// Package config lee la configuración del entorno.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultPort    = 8787
	DefaultAPIBase = "https://api.telegram.org"
	DefaultDataDir = "/data"
)

type Config struct {
	// Deprecated: pares {vieja, nueva} de variables obsoletas que se usaron.
	// serve las avisa en su log; la CLI de administración no ensucia su salida.
	Deprecated [][2]string

	BotToken string
	ChatID   string
	APIToken string
	Port     int
	APIBase  string
	DataDir  string

	AllowedUserIDs map[int64]bool
	PollMode       string
	PollWait       time.Duration
	PollInterval   time.Duration
	QuestionTTL    time.Duration
	QuestionMaxTTL time.Duration

	UI        bool   // backoffice web /ui (default on; ATC_UI=off lo desactiva)
	PublicURL string // ATC_PUBLIC_URL: https://… ; se usa para Secure de cookies y CSRF

	// AuditRetentionDays: días que se conserva la bitácora de auditoría
	// (default 180; 0 = no purgar).
	AuditRetentionDays int
}

// Load lee el entorno. No valida campos obligatorios: eso depende del subcomando.
func Load() (Config, error) {
	c := Config{
		BotToken: strings.TrimSpace(os.Getenv("TELEGRAM_BOT_TOKEN")),
		ChatID:   strings.TrimSpace(os.Getenv("TELEGRAM_CHAT_ID")),
		APIToken: "",
		Port:     DefaultPort,
		APIBase:  strings.TrimRight(strings.TrimSpace(os.Getenv("TELEGRAM_API_BASE")), "/"),
		DataDir:  strings.TrimSpace(os.Getenv("DATA_DIR")),
	}
	if c.APIBase == "" {
		c.APIBase = DefaultAPIBase
	}
	if c.DataDir == "" {
		c.DataDir = DefaultDataDir
	}
	c.APIToken, _ = c.envCompat("ATC_API_TOKEN", "NOTIFY_API_TOKEN")

	c.AllowedUserIDs = map[int64]bool{}
	for _, f := range strings.FieldsFunc(os.Getenv("TELEGRAM_ALLOWED_USER_IDS"), func(r rune) bool { return r == ',' || r == ' ' }) {
		id, err := strconv.ParseInt(f, 10, 64)
		if err != nil {
			return c, fmt.Errorf("TELEGRAM_ALLOWED_USER_IDS: %q no es un id numérico", f)
		}
		c.AllowedUserIDs[id] = true
	}

	c.UI = true
	switch v := strings.TrimSpace(os.Getenv("ATC_UI")); v {
	case "":
		// default: activada
	case "off":
		c.UI = false
	case "on":
	default:
		return c, fmt.Errorf("ATC_UI debe ser on u off (es %q)", v)
	}

	c.PublicURL = strings.TrimSpace(os.Getenv("ATC_PUBLIC_URL"))
	if c.PublicURL != "" {
		u, err := url.Parse(c.PublicURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return c, fmt.Errorf("ATC_PUBLIC_URL debe ser una URL http(s) completa (es %q)", c.PublicURL)
		}
	}

	c.PollMode = strings.TrimSpace(os.Getenv("POLL_MODE"))
	if c.PollMode == "" {
		c.PollMode = "on-demand"
	}
	if c.PollMode != "on-demand" && c.PollMode != "always" && c.PollMode != "off" {
		return c, fmt.Errorf("POLL_MODE debe ser on-demand, always u off (es %q)", c.PollMode)
	}
	var err error
	if c.PollWait, err = seconds("POLL_WAIT_SECONDS", 50, 0, 50); err != nil {
		return c, err
	}
	if c.PollInterval, err = seconds("POLL_INTERVAL_SECONDS", 0, 0, 3600); err != nil {
		return c, err
	}
	if c.QuestionTTL, err = seconds("QUESTION_TTL_SECONDS", 3600, 30, 86400); err != nil {
		return c, err
	}
	c.QuestionMaxTTL = 24 * time.Hour

	if p, name := c.envCompat("ATC_PORT", "NOTIFY_PORT"); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return c, fmt.Errorf("%s inválido: %q", name, p)
		}
		c.Port = n
	}

	// Retención de la bitácora de auditoría: 180 días por default; 0 no purga.
	c.AuditRetentionDays = 180
	if v := strings.TrimSpace(os.Getenv("ATC_AUDIT_RETENTION_DAYS")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return c, fmt.Errorf("ATC_AUDIT_RETENTION_DAYS debe ser un entero >= 0 (es %q)", v)
		}
		c.AuditRetentionDays = n
	}
	return c, nil
}

// envCompat devuelve el valor de la variable nueva; si falta, acepta la vieja
// (compatibilidad con instalaciones de agent-notify) y la anota en
// Deprecated para que serve lo avise en su log. El segundo retorno es el
// nombre de la variable que se usó, para los mensajes de error.
func (c *Config) envCompat(newName, oldName string) (string, string) {
	if v := strings.TrimSpace(os.Getenv(newName)); v != "" {
		return v, newName
	}
	v := strings.TrimSpace(os.Getenv(oldName))
	if v != "" {
		c.Deprecated = append(c.Deprecated, [2]string{oldName, newName})
	}
	return v, oldName
}

// ValidateServe exige todo lo necesario para levantar el servicio.
func (c Config) ValidateServe() error {
	var errs []error
	if c.BotToken == "" {
		errs = append(errs, errors.New("falta TELEGRAM_BOT_TOKEN"))
	}
	// Sin TELEGRAM_CHAT_ID el servicio arranca en modo configuración (solo whoami).
	if c.ChatID != "" {
		if _, err := strconv.ParseInt(c.ChatID, 10, 64); err != nil {
			errs = append(errs, errors.New("TELEGRAM_CHAT_ID debe ser numérico (ej. -100…)"))
		}
	}
	if c.APIToken == "" {
		errs = append(errs, errors.New("falta ATC_API_TOKEN (genera uno con: openssl rand -hex 32)"))
	} else if len(c.APIToken) < 32 {
		errs = append(errs, errors.New("ATC_API_TOKEN es demasiado corto (mínimo 32 caracteres)"))
	}
	return errors.Join(errs...)
}

func seconds(name string, def, lo, hi int) (time.Duration, error) {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		return time.Duration(def) * time.Second, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < lo || n > hi {
		return 0, fmt.Errorf("%s debe ser un entero entre %d y %d (es %q)", name, lo, hi, v)
	}
	return time.Duration(n) * time.Second, nil
}
