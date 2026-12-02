package ask

import (
	"time"

	"atc/internal/store"
)

type Person struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type Answer struct {
	OptionIndex *int      `json:"option_index,omitempty"`
	Option      string    `json:"option,omitempty"`
	Text        string    `json:"text,omitempty"`
	By          Person    `json:"by"`
	At          time.Time `json:"at"`
	// AnsweredVia: "telegram" o "web". Vacío en respuestas de versiones
	// anteriores (campo opcional, no rompe consumidores existentes).
	AnsweredVia string `json:"answered_via,omitempty"`
}

// View es la representación pública de una pregunta (HTTP y MCP).
type View struct {
	ID        string    `json:"id"`
	Status    string    `json:"status"`
	Question  string    `json:"question"`
	Options   []string  `json:"options"`
	AllowText bool      `json:"allow_text"`
	Answer    *Answer   `json:"answer,omitempty"`
	Acked     bool      `json:"acked"`
	AckedAt   time.Time `json:"acked_at,omitzero"`
	Agent     string    `json:"agent,omitempty"`
	Project   string    `json:"project,omitempty"`
	Topic     string    `json:"topic,omitempty"`
	MessageID int       `json:"message_id"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

func ToView(q *store.Question) View {
	v := View{ID: q.ID, Status: q.Status, Question: q.Question, Options: q.Options, AllowText: q.AllowText,
		Acked: !q.AckedAt.IsZero(), AckedAt: q.AckedAt, Agent: q.Agent, Project: q.Project, Topic: q.Topic,
		MessageID: q.MessageID, CreatedAt: q.CreatedAt, ExpiresAt: q.ExpiresAt}
	if v.Options == nil {
		v.Options = []string{}
	}
	if q.Status == store.StatusAnswered {
		a := &Answer{OptionIndex: q.AnswerIndex, Text: q.AnswerText, AnsweredVia: q.AnswerVia,
			By: Person{ID: q.AnsweredBy, Name: q.AnsweredByN}, At: q.AnsweredAt}
		if q.AnswerIndex != nil && *q.AnswerIndex < len(q.Options) {
			a.Option = q.Options[*q.AnswerIndex]
		}
		v.Answer = a
	}
	return v
}
