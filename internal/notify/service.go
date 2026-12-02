package notify

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"

	"agent-notify/internal/store"
	"agent-notify/internal/telegram"
)

// Sender es lo que Service necesita de Telegram (permite mocks en tests).
type Sender interface {
	SendMessage(ctx context.Context, p telegram.SendParams) (int, error)
	CreateForumTopic(ctx context.Context, chatID, name string) (int, error)
}

// ErrNotConfigured: no hay chat de destino. El caso típico es el modo
// configuración (falta TELEGRAM_CHAT_ID); un equipo sin chat también cumple
// errors.Is(err, ErrNotConfigured).
var ErrNotConfigured = errors.New("falta TELEGRAM_CHAT_ID: obtén el chat_id con 'agent-notify whoami' y reinicia")

// errTeamNoChat: el equipo existe pero no tiene chat de Telegram.
var errTeamNoChat error = notConfigured("el equipo no tiene chat de Telegram; configúralo con 'agent-notify team update <equipo> --chat <id>'")

type notConfigured string

func (e notConfigured) Error() string        { return string(e) }
func (e notConfigured) Is(target error) bool { return target == ErrNotConfigured }

// Dest es a dónde va un mensaje: chat y tema ("" o "General" = sin tema).
type Dest struct {
	ChatID string
	Topic  string
}

type Result struct {
	MessageID int `json:"message_id"`
	ThreadID  int `json:"thread_id,omitempty"`
}

type Service struct {
	tg     Sender
	st     *store.Store
	chatID string // TELEGRAM_CHAT_ID: chat sin equipos o de respaldo para default
	log    *slog.Logger
	// topicMu serializa la resolución/creación de temas para no crear duplicados
	// cuando llegan dos mensajes nuevos al mismo tema a la vez. Es raro y barato.
	topicMu sync.Mutex
}

func NewService(tg Sender, st *store.Store, chatID string, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{tg: tg, st: st, chatID: chatID, log: log}
}

// isGeneral: el tema General no lleva message_thread_id (mandar 1 falla).
func isGeneral(topic string) bool {
	return topic == "" || strings.EqualFold(topic, "general")
}

// Route decide a dónde va un mensaje:
//   - chat: el del equipo (team "" = equipo default). Si no hay equipos o
//     default no tiene chat, se usa TELEGRAM_CHAT_ID. Un equipo que no es
//     default y no tiene chat da un error que cumple ErrNotConfigured.
//   - tema: el pedido; si viene vacío y el proyecto tiene ruta en el equipo,
//     el tema de esa ruta.
func (s *Service) Route(team, project, topic string) (Dest, error) {
	d := Dest{ChatID: s.chatID, Topic: topic}
	var t *store.Team
	var err error
	if team == "" {
		t, err = s.st.GetTeamBySlug("default")
	} else {
		t, err = s.st.GetTeam(team)
	}
	switch {
	case errors.Is(err, store.ErrNotFound) && team == "":
		// Sin equipo default: instalación sin equipos, se usa el entorno.
	case err != nil:
		return d, err
	default:
		team = t.ID
		if t.ChatID != "" {
			d.ChatID = t.ChatID
		} else if t.Slug != "default" {
			return d, errTeamNoChat
		}
	}
	if d.ChatID == "" {
		return d, ErrNotConfigured
	}
	if topic == "" && project != "" && team != "" {
		routed, ok, err := s.st.ProjectRoute(team, project)
		if err != nil {
			return d, err
		}
		if ok {
			d.Topic = routed
		}
	}
	return d, nil
}

// Notify valida, formatea y envía. source es "http" o "mcp" (solo para logs).
// Es la única puerta de salida hacia Telegram y regresa el message_id, para que
// una futura interacción bidireccional pueda correlacionar respuestas.
func (s *Service) Notify(ctx context.Context, source string, r Request) (res Result, err error) {
	var dest Dest
	defer func() {
		attrs := []any{
			"source", source, "status", r.Status, "agent", r.Agent,
			"project", r.Project, "topic", dest.Topic, "ok", err == nil,
		}
		if err != nil {
			s.log.Error("notify", append(attrs, "error", err.Error())...)
		} else {
			s.log.Info("notify", append(attrs, "message_id", res.MessageID)...)
		}
	}()

	if err = r.Normalize(); err != nil {
		return res, err
	}
	if dest, err = s.Route(r.TeamID, r.Project, r.Topic); err != nil {
		return res, err
	}
	params := telegram.SendParams{
		Text:                Format(r),
		ParseMode:           "HTML",
		DisableNotification: r.Silent,
	}
	res.MessageID, res.ThreadID, err = s.Send(ctx, dest, params)
	return res, err
}

// Send publica params en el chat y tema de dest: resuelve o crea el tema y, si
// Telegram dice "thread not found", lo recrea y reintenta una vez. Lo usan
// Notify y las preguntas.
func (s *Service) Send(ctx context.Context, dest Dest, params telegram.SendParams) (msgID, threadID int, err error) {
	if dest.ChatID == "" {
		return 0, 0, ErrNotConfigured
	}
	chat, topic := dest.ChatID, dest.Topic
	params.ChatID = chat
	if isGeneral(topic) {
		params.MessageThreadID = 0
		msgID, err = s.tg.SendMessage(ctx, params)
		return msgID, 0, err
	}
	threadID, err = s.resolveTopic(ctx, chat, topic)
	if err != nil {
		return 0, 0, err
	}
	params.MessageThreadID = threadID
	msgID, err = s.tg.SendMessage(ctx, params)
	if telegram.IsThreadNotFound(err) {
		s.log.Warn("topic: thread ya no existe, recreando", "chat_id", chat, "topic", topic, "thread_id", threadID)
		threadID, err = s.recreateTopic(ctx, chat, topic, threadID)
		if err != nil {
			return 0, 0, err
		}
		params.MessageThreadID = threadID
		msgID, err = s.tg.SendMessage(ctx, params)
	}
	return msgID, threadID, err
}

// ChatID es el chat de TELEGRAM_CHAT_ID.
func (s *Service) ChatID() string { return s.chatID }

func (s *Service) resolveTopic(ctx context.Context, chat, topic string) (int, error) {
	s.topicMu.Lock()
	defer s.topicMu.Unlock()
	if id, ok := s.st.TopicID(chat, topic); ok {
		return id, nil
	}
	return s.createLocked(ctx, chat, topic)
}

func (s *Service) recreateTopic(ctx context.Context, chat, topic string, stale int) (int, error) {
	s.topicMu.Lock()
	defer s.topicMu.Unlock()
	// Otro request pudo haberlo recreado ya.
	if id, ok := s.st.TopicID(chat, topic); ok && id != stale {
		return id, nil
	}
	if err := s.st.DeleteTopicIf(chat, topic, stale); err != nil {
		return 0, err
	}
	return s.createLocked(ctx, chat, topic)
}

func (s *Service) createLocked(ctx context.Context, chat, topic string) (int, error) {
	id, err := s.tg.CreateForumTopic(ctx, chat, topic)
	if err != nil {
		return 0, err
	}
	s.log.Info("topic creado", "chat_id", chat, "topic", topic, "thread_id", id)
	if err := s.st.SetTopic(chat, topic, id); err != nil {
		// El tema existe en Telegram; el mensaje sí puede salir. Solo avisamos.
		s.log.Error("topic: no se pudo persistir", "chat_id", chat, "topic", topic, "error", err.Error())
	}
	return id, nil
}

// Configured indica si el equipo default (o la instalación sin equipos) tiene
// a dónde mandar mensajes.
func (s *Service) Configured() bool {
	_, err := s.Route("", "", "")
	return err == nil
}
