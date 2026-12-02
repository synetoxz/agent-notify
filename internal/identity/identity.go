// Package identity describe quién hace una petición (el administrador de la
// instancia o la llave de un agente) y qué puede hacer. HTTP y MCP la leen del
// context.Context de la petición.
package identity

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

// Permisos que puede tener una llave de agente.
const (
	ScopeNotify = "notify"
	ScopeAsk    = "ask"
)

// ErrForbidden: la identidad no tiene el permiso necesario.
var ErrForbidden = errors.New("sin permiso")

// Identity es el resultado de autenticar una petición.
type Identity struct {
	Admin     bool              // ATC_API_TOKEN o admin de instancia en la web: todos los equipos y permisos
	KeyID     string            // id de la llave de agente (vacío si Admin o web)
	KeyName   string            // nombre de la llave
	TeamID    string            // equipo de la llave
	Scopes    []string          // permisos de la llave
	WebUserID int64             // id de Telegram de un usuario del backoffice web (0 si no es web)
	Teams     map[string]string // solo web: team_id -> rol (admin, aprobador, observador)
}

// IsWeb indica si la identidad viene de una sesión del backoffice web.
func (i Identity) IsWeb() bool { return i.WebUserID != 0 }

// Role regresa el rol del usuario web en un equipo ("" si no es miembro).
func (i Identity) Role(teamID string) string { return i.Teams[teamID] }

// Can indica si la identidad tiene el permiso.
func (i Identity) Can(scope string) bool { return i.Admin || slices.Contains(i.Scopes, scope) }

// Require regresa ErrForbidden si la identidad no tiene el permiso.
func (i Identity) Require(scope string) error {
	if i.Can(scope) {
		return nil
	}
	return fmt.Errorf("%w: esta llave no tiene el permiso %q", ErrForbidden, scope)
}

// RequireAdmin regresa ErrForbidden si no es el administrador.
func (i Identity) RequireAdmin() error {
	if i.Admin {
		return nil
	}
	return fmt.Errorf("%w: solo el administrador de la instancia", ErrForbidden)
}

// Source arma la etiqueta de origen para los logs: "http", "mcp/key:<id>",
// "http/web:<id>"… Nunca incluye la llave ni tokens.
func (i Identity) Source(transport string) string {
	if i.WebUserID != 0 {
		return fmt.Sprintf("%s/web:%d", transport, i.WebUserID)
	}
	if i.Admin || i.KeyID == "" {
		return transport
	}
	return transport + "/key:" + i.KeyID
}

type ctxKey struct{}

// With guarda la identidad en el contexto.
func With(ctx context.Context, id Identity) context.Context {
	return context.WithValue(ctx, ctxKey{}, id)
}

// From lee la identidad del contexto.
func From(ctx context.Context) (Identity, bool) {
	id, ok := ctx.Value(ctxKey{}).(Identity)
	return id, ok
}
