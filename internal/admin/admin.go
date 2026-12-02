// Package admin concentra la lógica de administración de equipos, miembros,
// proyectos y llaves de agente. La usan tres capas: el API /v1/admin
// (internal/httpapi), la CLI (client/) y el backoffice web (internal/web).
//
// La autorización vive aquí, en can(): el admin de instancia puede todo; el
// rol admin de un equipo administra miembros, proyectos y llaves de ESE equipo
// (no crea ni borra equipos ni cambia su chat); aprobador y observador solo
// ven. Un usuario web que toca un equipo del que no es miembro recibe
// "no encontrado" (404), no 403: no delata que el equipo existe.
package admin

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"atc/internal/identity"
	"atc/internal/store"
)

// El equipo default recibe lo que manda el token admin y lo completa el
// arranque desde el entorno; por eso no se puede borrar ni renombrar.
const DefaultSlug = "default"

// ErrDefaultProtected: borrar o renombrar el slug del equipo default.
var ErrDefaultProtected = errors.New("el equipo default no se puede borrar ni renombrar (recibe lo que envía el token admin); cambia su nombre visible o su chat")

// ErrLastAdmin: la mutación dejaría al equipo sin ningún miembro admin.
var ErrLastAdmin = errors.New("el equipo necesita al menos un miembro con rol admin; agrega otro admin antes de quitar o degradar a este")

// Acciones que can() revisa.
const (
	ActTeamView    = "team.view"
	ActTeamCreate  = "team.create"
	ActTeamUpdate  = "team.update"
	ActTeamDelete  = "team.delete"
	ActMemberEdit  = "member.edit"
	ActProjectEdit = "project.edit"
	ActKeyEdit     = "key.edit"
)

// Service implementa la lógica de administración sobre el store.
type Service struct {
	Store *store.Store
	Now   func() time.Time
	Log   *slog.Logger
}

func New(st *store.Store) *Service {
	return &Service{Store: st, Now: time.Now, Log: slog.Default()}
}

// actorOf arma el actor de la bitácora a partir de la identidad: web:<id> si
// viene del backoffice web; key:<id> si es una llave de agente; y
// "admin-token" para el token admin (API, CLI).
func actorOf(id identity.Identity) string {
	if id.IsWeb() {
		return "web:" + fmt.Sprint(id.WebUserID)
	}
	if id.KeyID != "" {
		return "key:" + id.KeyID
	}
	return "admin-token"
}

// audit registra una mutación exitosa en la bitácora. Si falla la escritura,
// la operación YA se hizo y sigue: aquí solo se loguea el error. Disponibilidad
// antes que auditoría estricta (ver docs/backoffice.md).
func (s *Service) audit(id identity.Identity, teamID, action, target string, detail map[string]any) {
	d := "{}"
	if len(detail) > 0 {
		if b, err := json.Marshal(detail); err == nil {
			d = string(b)
		} else {
			d = "{}"
		}
	}
	e := store.AuditEntry{At: s.now(), Actor: actorOf(id), TeamID: teamID,
		Action: action, Target: target, Detail: d}
	if err := s.Store.Audit(e); err != nil {
		s.Log.Error("admin: no se pudo auditar", "action", action, "error", err.Error())
	}
}

// can decide si la identidad puede hacer action sobre teamID.
//   - admin de instancia: todo.
//   - team.view: cualquier miembro del equipo.
//   - member/project/key edit: solo el rol admin de ese equipo.
//   - team.create/update/delete: solo el admin de instancia.
//   - un no miembro: store.ErrNotFound (404, no delata el equipo); un miembro
//     sin el rol necesario: identity.ErrForbidden (403).
func can(id identity.Identity, teamID, action string) error {
	if id.Admin {
		return nil
	}
	role := id.Role(teamID)
	if action == ActTeamView {
		if role == "" {
			return fmt.Errorf("%w: no tienes acceso a ese equipo", store.ErrNotFound)
		}
		return nil
	}
	if role == "" {
		return fmt.Errorf("%w: no tienes acceso a ese equipo", store.ErrNotFound)
	}
	switch action {
	case ActMemberEdit, ActProjectEdit, ActKeyEdit:
		if role == store.RoleAdmin {
			return nil
		}
		return fmt.Errorf("%w: tu rol (%s) no permite administrar el equipo", identity.ErrForbidden, role)
	default: // team.create/update/delete
		return fmt.Errorf("%w: solo el administrador de la instancia puede hacerlo", identity.ErrForbidden)
	}
}

// teamByRef busca {team} por id y, si no existe, por slug.
func (s *Service) teamByRef(ref string) (*store.Team, error) {
	t, err := s.Store.GetTeam(ref)
	if errors.Is(err, store.ErrNotFound) {
		return s.Store.GetTeamBySlug(ref)
	}
	return t, err
}

func (s *Service) now() time.Time { return s.Now().UTC() }

// ---------- equipos ----------

// Team regresa el equipo (por id o slug) si la identidad puede verlo.
func (s *Service) Team(id identity.Identity, ref string) (*store.Team, error) {
	t, err := s.teamByRef(ref)
	if err != nil {
		return nil, err
	}
	if err := can(id, t.ID, ActTeamView); err != nil {
		return nil, err
	}
	return t, nil
}

// ListTeams regresa los equipos visibles para la identidad: todos para el
// admin de instancia; para un usuario web, solo los suyos.
func (s *Service) ListTeams(id identity.Identity) ([]*store.Team, error) {
	if id.Admin {
		return s.Store.ListTeams()
	}
	out := []*store.Team{}
	for teamID := range id.Teams {
		t, err := s.Store.GetTeam(teamID)
		if errors.Is(err, store.ErrNotFound) {
			continue // el equipo desapareció; el permiso se recalcula al momento
		}
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

// TeamChanges son los campos opcionales de UpdateTeam (nil = no cambia).
type TeamChanges struct {
	Slug   *string
	Name   *string
	ChatID *string
}

// CreateTeam crea un equipo. Solo el admin de instancia.
func (s *Service) CreateTeam(id identity.Identity, slug, name, chatID string) (*store.Team, error) {
	if !id.Admin {
		return nil, fmt.Errorf("%w: solo el administrador de la instancia puede crear equipos", identity.ErrForbidden)
	}
	t := &store.Team{Slug: slug, Name: name, ChatID: chatID}
	if err := s.Store.CreateTeam(t, s.now()); err != nil {
		return nil, err
	}
	detail := map[string]any{"slug": t.Slug, "name": t.Name}
	if chatID != "" {
		detail["chat_set"] = true
	}
	s.audit(id, t.ID, "team.create", t.Slug, detail)
	return t, nil
}

// UpdateTeam aplica cambios parciales. Solo el admin de instancia. El slug del
// equipo default no se puede cambiar.
func (s *Service) UpdateTeam(id identity.Identity, ref string, ch TeamChanges) (*store.Team, error) {
	t, err := s.teamByRef(ref)
	if err != nil {
		return nil, err
	}
	if err := can(id, t.ID, ActTeamUpdate); err != nil {
		return nil, err
	}
	if ch.Slug != nil {
		if t.Slug == DefaultSlug && *ch.Slug != DefaultSlug {
			return nil, ErrDefaultProtected
		}
		t.Slug = *ch.Slug
	}
	if ch.Name != nil {
		t.Name = *ch.Name
	}
	if ch.ChatID != nil {
		t.ChatID = *ch.ChatID
	}
	if err := s.Store.UpdateTeam(t, s.now()); err != nil {
		return nil, err
	}
	// El detalle nunca lleva el chat: si cambió, basta saber que cambió.
	detail := map[string]any{}
	if ch.Slug != nil {
		detail["slug"] = t.Slug
	}
	if ch.Name != nil {
		detail["name"] = t.Name
	}
	if ch.ChatID != nil {
		detail["chat_changed"] = true
	}
	s.audit(id, t.ID, "team.update", t.Slug, detail)
	return t, nil
}

// DeleteTeam borra el equipo (y sus miembros, proyectos y llaves, por el
// CASCADE del esquema). Solo el admin de instancia. El default no se borra.
// La revisión de permisos va antes que la del default: a quien no puede ver
// el equipo se le responde 404, no la razón de la protección.
func (s *Service) DeleteTeam(id identity.Identity, ref string) error {
	t, err := s.teamByRef(ref)
	if err != nil {
		return err
	}
	if err := can(id, t.ID, ActTeamDelete); err != nil {
		return err
	}
	if t.Slug == DefaultSlug {
		return ErrDefaultProtected
	}
	if err := s.Store.DeleteTeam(t.ID); err != nil {
		return err
	}
	s.audit(id, t.ID, "team.delete", t.Slug, nil)
	return nil
}

// ---------- miembros ----------

// MemberChanges son los campos opcionales de UpdateMember. TelegramUserID es
// **int64 para distinguir "no cambia" (nil) de "quita la cuenta" (apunta a nil).
type MemberChanges struct {
	Name           *string
	TelegramUserID **int64
	Role           *string
}

// ListMembers regresa el equipo y sus miembros, si la identidad puede verlo.
func (s *Service) ListMembers(id identity.Identity, teamRef string) (*store.Team, []*store.Member, error) {
	t, err := s.Team(id, teamRef)
	if err != nil {
		return nil, nil, err
	}
	ms, err := s.Store.ListMembers(t.ID)
	if err != nil {
		return nil, nil, err
	}
	return t, ms, nil
}

// AddMember agrega un miembro al equipo. Requiere rol admin del equipo.
func (s *Service) AddMember(id identity.Identity, teamRef, name string, tgID *int64, role string) (*store.Member, error) {
	t, err := s.teamByRef(teamRef)
	if err != nil {
		return nil, err
	}
	if err := can(id, t.ID, ActMemberEdit); err != nil {
		return nil, err
	}
	m := &store.Member{TeamID: t.ID, Name: name, TelegramUserID: tgID, Role: role}
	if err := s.Store.CreateMember(m, s.now()); err != nil {
		return nil, err
	}
	detail := map[string]any{"name": m.Name, "role": m.Role}
	if tgID != nil {
		detail["telegram_linked"] = true
	}
	s.audit(id, t.ID, "member.add", m.ID, detail)
	return m, nil
}

// UpdateMember edita nombre, cuenta de Telegram y/o rol. Requiere rol admin
// del equipo del miembro.
func (s *Service) UpdateMember(id identity.Identity, memberID string, ch MemberChanges) (*store.Member, error) {
	m, err := s.Store.GetMember(memberID)
	if err != nil {
		return nil, err
	}
	if err := can(id, m.TeamID, ActMemberEdit); err != nil {
		return nil, err
	}
	wasAdmin := m.Role == store.RoleAdmin
	if ch.Name != nil {
		m.Name = *ch.Name
	}
	if ch.TelegramUserID != nil {
		m.TelegramUserID = *ch.TelegramUserID
	}
	if ch.Role != nil {
		m.Role = *ch.Role
	}
	// Un admin de equipo no puede dejar a su equipo sin admins (se quedaría
	// sin poder administrarlo). Solo aplica al degradar a un admin; el admin de
	// instancia no tiene esta restricción, y los equipos sin admins (como el
	// default del arranque, que solo tiene aprobadores) se pueden editar.
	if wasAdmin && m.Role != store.RoleAdmin && !id.Admin {
		ok, err := s.otroAdmin(m.TeamID, m.ID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrLastAdmin
		}
	}
	if err := s.Store.UpdateMember(m, s.now()); err != nil {
		return nil, err
	}
	// El detalle lleva los campos cambiados, no los valores de Telegram.
	detail := map[string]any{}
	if ch.Name != nil {
		detail["name"] = m.Name
	}
	if ch.Role != nil {
		detail["role"] = m.Role
	}
	if ch.TelegramUserID != nil {
		detail["telegram_changed"] = true
	}
	s.audit(id, m.TeamID, "member.update", m.ID, detail)
	return m, nil
}

// otroAdmin indica si el equipo tiene algún miembro admin distinto de except.
func (s *Service) otroAdmin(teamID, except string) (bool, error) {
	otros, err := s.Store.ListMembers(teamID)
	if err != nil {
		return false, err
	}
	for _, o := range otros {
		if o.ID != except && o.Role == store.RoleAdmin {
			return true, nil
		}
	}
	return false, nil
}

// RemoveMember quita a un miembro. Requiere rol admin del equipo; un admin de
// equipo no puede dejarlo sin admins (el admin de instancia sí).
func (s *Service) RemoveMember(id identity.Identity, memberID string) error {
	m, err := s.Store.GetMember(memberID)
	if err != nil {
		return err
	}
	if err := can(id, m.TeamID, ActMemberEdit); err != nil {
		return err
	}
	if m.Role == store.RoleAdmin && !id.Admin {
		ok, err := s.otroAdmin(m.TeamID, m.ID)
		if err != nil {
			return err
		}
		if !ok {
			return ErrLastAdmin
		}
	}
	if err := s.Store.DeleteMember(m.ID); err != nil {
		return err
	}
	s.audit(id, m.TeamID, "member.remove", m.ID, map[string]any{"name": m.Name, "role": m.Role})
	return nil
}

// ---------- proyectos ----------

// ProjectChanges son los campos opcionales de UpdateProject (nil = no cambia).
type ProjectChanges struct {
	Name  *string
	Topic *string
}

// ListProjects regresa el equipo y sus proyectos, si la identidad puede verlo.
func (s *Service) ListProjects(id identity.Identity, teamRef string) (*store.Team, []*store.Project, error) {
	t, err := s.Team(id, teamRef)
	if err != nil {
		return nil, nil, err
	}
	ps, err := s.Store.ListProjects(t.ID)
	if err != nil {
		return nil, nil, err
	}
	return t, ps, nil
}

// AddProject agrega un proyecto al equipo. Requiere rol admin del equipo.
func (s *Service) AddProject(id identity.Identity, teamRef, name, topic string) (*store.Project, error) {
	t, err := s.teamByRef(teamRef)
	if err != nil {
		return nil, err
	}
	if err := can(id, t.ID, ActProjectEdit); err != nil {
		return nil, err
	}
	p := &store.Project{TeamID: t.ID, Name: name, Topic: topic}
	if err := s.Store.CreateProject(p, s.now()); err != nil {
		return nil, err
	}
	s.audit(id, t.ID, "project.add", p.ID, map[string]any{"name": p.Name, "topic": p.Topic})
	return p, nil
}

// UpdateProject edita nombre y/o tema. Requiere rol admin del equipo.
func (s *Service) UpdateProject(id identity.Identity, projectID string, ch ProjectChanges) (*store.Project, error) {
	p, err := s.Store.GetProject(projectID)
	if err != nil {
		return nil, err
	}
	if err := can(id, p.TeamID, ActProjectEdit); err != nil {
		return nil, err
	}
	if ch.Name != nil {
		p.Name = *ch.Name
	}
	if ch.Topic != nil {
		p.Topic = *ch.Topic
	}
	if err := s.Store.UpdateProject(p, s.now()); err != nil {
		return nil, err
	}
	detail := map[string]any{}
	if ch.Name != nil {
		detail["name"] = p.Name
	}
	if ch.Topic != nil {
		detail["topic"] = p.Topic
	}
	s.audit(id, p.TeamID, "project.update", p.ID, detail)
	return p, nil
}

// RemoveProject quita un proyecto. Requiere rol admin del equipo.
func (s *Service) RemoveProject(id identity.Identity, projectID string) error {
	p, err := s.Store.GetProject(projectID)
	if err != nil {
		return err
	}
	if err := can(id, p.TeamID, ActProjectEdit); err != nil {
		return err
	}
	if err := s.Store.DeleteProject(p.ID); err != nil {
		return err
	}
	s.audit(id, p.TeamID, "project.remove", p.ID, map[string]any{"name": p.Name})
	return nil
}

// ---------- llaves de agente ----------

// ListKeys regresa el equipo y sus llaves (incluidas revocadas), si la
// identidad puede verlo.
func (s *Service) ListKeys(id identity.Identity, teamRef string) (*store.Team, []*store.AgentKey, error) {
	t, err := s.Team(id, teamRef)
	if err != nil {
		return nil, nil, err
	}
	ks, err := s.Store.ListAgentKeys(t.ID)
	if err != nil {
		return nil, nil, err
	}
	return t, ks, nil
}

// CreateKey crea una llave para el equipo y regresa su vista y la llave en
// claro (solo aquí: nunca se vuelve a mostrar). Requiere rol admin del equipo.
func (s *Service) CreateKey(id identity.Identity, teamRef, name string, scopes []string) (*store.AgentKey, string, error) {
	t, err := s.teamByRef(teamRef)
	if err != nil {
		return nil, "", err
	}
	if err := can(id, t.ID, ActKeyEdit); err != nil {
		return nil, "", err
	}
	k, raw, err := s.Store.CreateAgentKey(t.ID, name, scopes, s.now())
	if err != nil {
		return nil, "", err
	}
	// El detalle nunca lleva el token ni el hash de la llave.
	s.audit(id, t.ID, "key.create", k.ID, map[string]any{"name": k.Name, "scopes": k.Scopes})
	return k, raw, nil
}

// RevokeKey revoca una llave. Requiere rol admin del equipo de la llave.
func (s *Service) RevokeKey(id identity.Identity, keyID string) error {
	k, err := s.Store.GetAgentKey(keyID)
	if err != nil {
		return err
	}
	if err := can(id, k.TeamID, ActKeyEdit); err != nil {
		return err
	}
	if err := s.Store.RevokeAgentKey(k.ID, s.now()); err != nil {
		return err
	}
	s.audit(id, k.TeamID, "key.revoke", k.ID, map[string]any{"name": k.Name})
	return nil
}
