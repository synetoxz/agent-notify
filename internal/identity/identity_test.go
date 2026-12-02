package identity_test

import (
	"testing"

	"atc/internal/identity"
)

func TestWebIdentity(t *testing.T) {
	web := identity.Identity{WebUserID: 42, Teams: map[string]string{"t1": "aprobador"}}
	if !web.IsWeb() {
		t.Error("IsWeb = false")
	}
	if web.Role("t1") != "aprobador" || web.Role("t2") != "" {
		t.Errorf("Role = %q, %q", web.Role("t1"), web.Role("t2"))
	}
	// La identidad web no tiene permisos de agente.
	if web.Can(identity.ScopeNotify) || web.Can(identity.ScopeAsk) {
		t.Error("un usuario web no debe tener permisos de agente")
	}
	if err := web.RequireAdmin(); err == nil {
		t.Error("un usuario web sin Admin no debe pasar RequireAdmin")
	}
	if web.Source("http") != "http/web:42" {
		t.Errorf("Source = %q", web.Source("http"))
	}
	// El admin de instancia web tiene todo.
	admin := identity.Identity{Admin: true, WebUserID: 1}
	if !admin.Can(identity.ScopeNotify) || admin.Source("http") != "http/web:1" {
		t.Errorf("admin web: Can=%v Source=%q", admin.Can(identity.ScopeNotify), admin.Source("http"))
	}
}

func TestBearerIdentityIgualQueAntes(t *testing.T) {
	admin := identity.Identity{Admin: true}
	if admin.IsWeb() || admin.Source("http") != "http" {
		t.Errorf("admin: IsWeb=%v Source=%q", admin.IsWeb(), admin.Source("http"))
	}
	key := identity.Identity{KeyID: "k1", Scopes: []string{identity.ScopeNotify}}
	if key.Source("mcp") != "mcp/key:k1" {
		t.Errorf("Source = %q", key.Source("mcp"))
	}
	if key.Can(identity.ScopeAsk) {
		t.Error("la llave no debe tener scopes que no le dieron")
	}
}
