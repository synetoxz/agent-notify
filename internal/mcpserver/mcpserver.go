// Package mcpserver expone las tools MCP (notify, ask, get_answer, ack_answer, cancel_question)
// por streamable HTTP.
package mcpserver

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agent-notify/internal/ask"
	"agent-notify/internal/identity"
	"agent-notify/internal/notify"
	"agent-notify/internal/store"
)

const notifyDescription = `Envía una notificación por Telegram al usuario (al grupo configurado).

Úsala SOLO en estos casos:
- Terminaste una tarea larga que el usuario pidió (status "success", o "error" si falló).
- Estás bloqueado y no puedes continuar sin el usuario (status "error").
- Necesitas que el usuario sepa algo importante, sin pedirle respuesta (status "info").

Si necesitas una DECISIÓN del usuario, usa "ask" en lugar de esta tool.
NO la uses por cada paso, por avances intermedios ni para tareas cortas en las que el usuario está presente.
Escribe un mensaje breve y accionable: qué hiciste o qué necesitas, y dónde (repo/rama/archivo).`

const askDescription = `Hace una pregunta al usuario por Telegram y regresa un id para leer la respuesta.

Úsala cuando necesites una decisión o aprobación del usuario y él NO está atendiendo esta sesión
(p. ej. una tarea larga desatendida). Si el usuario está presente en el chat, pregúntale ahí.

- options: 2-10 respuestas cortas (aparecen como botones). Ej. ["Sí, despliega", "No", "Espera"].
- allow_text: true para que también pueda escribir una respuesta libre (default: true si no hay options).
- ttl_seconds: cuánto esperar antes de que expire (default 1 h, máx. 24 h).
- wait_seconds: espera opcional (máx. 50) por la respuesta antes de regresar.

Flujo: ask → get_answer(id, wait_seconds=50) en ciclo mientras status sea "pending" →
actúa según answer → ack_answer(id) para marcarla como consumida. Si status es "expired",
decide un default seguro (normalmente NO hacer la acción riesgosa) e infórmalo.
Las respuestas sin ack se pueden recuperar con list_unacked tras un reinicio.`

type NotifyInput struct {
	Message string `json:"message" jsonschema:"texto de la notificación: qué pasó o qué necesitas del usuario"`
	Status  string `json:"status,omitempty" jsonschema:"success | error | info | waiting (default info)"`
	Title   string `json:"title,omitempty" jsonschema:"título corto opcional"`
	Project string `json:"project,omitempty" jsonschema:"nombre del repo o proyecto"`
	Topic   string `json:"topic,omitempty" jsonschema:"tema del grupo de Telegram; se crea si no existe. Omítelo para usar General"`
	Agent   string `json:"agent,omitempty" jsonschema:"tu nombre de agente: claude-code, opencode, kiro…"`
	Silent  bool   `json:"silent,omitempty" jsonschema:"true para notificar sin sonido"`
}

type NotifyOutput struct {
	OK        bool `json:"ok"`
	MessageID int  `json:"message_id"`
}

type AskInput struct {
	Question    string   `json:"question" jsonschema:"la pregunta, con el contexto mínimo para decidir desde el celular"`
	Options     []string `json:"options,omitempty" jsonschema:"respuestas posibles (botones), máx. 10, cada una ≤ 60 caracteres"`
	AllowText   *bool    `json:"allow_text,omitempty" jsonschema:"permitir respuesta libre además de los botones"`
	Title       string   `json:"title,omitempty" jsonschema:"título corto opcional"`
	Project     string   `json:"project,omitempty" jsonschema:"nombre del repo o proyecto"`
	Topic       string   `json:"topic,omitempty" jsonschema:"tema del grupo de Telegram; omítelo para General"`
	Agent       string   `json:"agent,omitempty" jsonschema:"tu nombre de agente: claude-code, opencode, kiro…"`
	TTLSeconds  int      `json:"ttl_seconds,omitempty" jsonschema:"segundos antes de expirar (30 a 86400; default 3600)"`
	WaitSeconds int      `json:"wait_seconds,omitempty" jsonschema:"segundos a esperar la respuesta antes de regresar (0-50)"`
}

type IDInput struct {
	ID string `json:"id" jsonschema:"id de la pregunta (lo regresa ask)"`
}

type GetInput struct {
	ID          string `json:"id" jsonschema:"id de la pregunta (lo regresa ask)"`
	WaitSeconds int    `json:"wait_seconds,omitempty" jsonschema:"si sigue pendiente, esperar hasta N segundos (0-50, default 50)"`
}

type ListInput struct {
	Agent   string `json:"agent,omitempty" jsonschema:"filtrar por agente"`
	Project string `json:"project,omitempty" jsonschema:"filtrar por proyecto"`
}

type ListOutput struct {
	Questions []ask.View `json:"questions"`
}

// New regresa el http.Handler para montar en /mcp.
// Stateless: cada POST es independiente, así un reinicio del contenedor no
// invalida las sesiones de los agentes conectados.
func New(svc *notify.Service, asks *ask.Service, version string, log *slog.Logger) http.Handler {
	server := mcp.NewServer(&mcp.Implementation{Name: "agent-notify", Version: version}, nil)

	mcp.AddTool(server, &mcp.Tool{Name: "notify", Description: notifyDescription},
		func(ctx context.Context, req *mcp.CallToolRequest, in NotifyInput) (*mcp.CallToolResult, NotifyOutput, error) {
			id, err := require(req, identity.ScopeNotify)
			if err != nil {
				return nil, NotifyOutput{}, err
			}
			res, err := svc.Notify(ctx, id.Source("mcp"), notify.Request{
				Message: in.Message, Status: in.Status, Title: in.Title, Project: in.Project,
				Topic: in.Topic, Agent: in.Agent, Silent: in.Silent,
			})
			if err != nil {
				return nil, NotifyOutput{}, err
			}
			return nil, NotifyOutput{OK: true, MessageID: res.MessageID}, nil
		})

	if asks != nil {
		mcp.AddTool(server, &mcp.Tool{Name: "ask", Description: askDescription},
			func(ctx context.Context, req *mcp.CallToolRequest, in AskInput) (*mcp.CallToolResult, ask.View, error) {
				id, err := require(req, identity.ScopeAsk)
				if err != nil {
					return nil, ask.View{}, err
				}
				q, err := asks.Ask(ctx, id.Source("mcp"), ask.Request{Question: in.Question, Options: in.Options,
					AllowText: in.AllowText, Title: in.Title, Agent: in.Agent, Project: in.Project,
					Topic: in.Topic, TTLSeconds: in.TTLSeconds, TeamID: id.TeamID})
				if err != nil {
					return nil, ask.View{}, err
				}
				if in.WaitSeconds > 0 {
					if q, err = asks.Get(ctx, id.TeamID, q.ID, time.Duration(in.WaitSeconds)*time.Second); err != nil {
						return nil, ask.View{}, err
					}
				}
				return nil, ask.ToView(q), nil
			})

		mcp.AddTool(server, &mcp.Tool{Name: "get_answer", Description: "Lee el estado de una pregunta hecha con ask. " +
			"Si sigue \"pending\", espera hasta wait_seconds (default 50) a que el usuario responda. " +
			"Status: pending | answered | expired | cancelled. Tras actuar sobre la respuesta, llama ack_answer."},
			func(ctx context.Context, req *mcp.CallToolRequest, in GetInput) (*mcp.CallToolResult, ask.View, error) {
				id, err := require(req, identity.ScopeAsk)
				if err != nil {
					return nil, ask.View{}, err
				}
				wait := in.WaitSeconds
				if wait == 0 {
					wait = 50
				}
				q, err := asks.Get(ctx, id.TeamID, in.ID, time.Duration(wait)*time.Second)
				if err != nil {
					return nil, ask.View{}, err
				}
				return nil, ask.ToView(q), nil
			})

		mcp.AddTool(server, &mcp.Tool{Name: "ack_answer", Description: "Marca como consumida la respuesta " +
			"(o la expiración) de una pregunta. Llámala después de actuar según la respuesta; las que no tienen ack " +
			"aparecen en list_unacked."},
			func(ctx context.Context, req *mcp.CallToolRequest, in IDInput) (*mcp.CallToolResult, ask.View, error) {
				id, err := require(req, identity.ScopeAsk)
				if err != nil {
					return nil, ask.View{}, err
				}
				q, err := asks.Ack(id.TeamID, in.ID)
				if err != nil {
					return nil, ask.View{}, err
				}
				return nil, ask.ToView(q), nil
			})

		mcp.AddTool(server, &mcp.Tool{Name: "cancel_question", Description: "Retira una pregunta pendiente " +
			"que ya no necesitas (el mensaje en Telegram queda marcado como cancelado)."},
			func(ctx context.Context, req *mcp.CallToolRequest, in IDInput) (*mcp.CallToolResult, ask.View, error) {
				id, err := require(req, identity.ScopeAsk)
				if err != nil {
					return nil, ask.View{}, err
				}
				q, err := asks.Cancel(ctx, id.TeamID, in.ID)
				if err != nil {
					return nil, ask.View{}, err
				}
				return nil, ask.ToView(q), nil
			})

		mcp.AddTool(server, &mcp.Tool{Name: "list_unacked", Description: "Lista preguntas ya resueltas " +
			"(respondidas, expiradas o canceladas) cuya respuesta aún no tiene ack. Úsala al retomar trabajo " +
			"para no perder decisiones del usuario."},
			func(ctx context.Context, req *mcp.CallToolRequest, in ListInput) (*mcp.CallToolResult, ListOutput, error) {
				id, err := require(req, identity.ScopeAsk)
				if err != nil {
					return nil, ListOutput{}, err
				}
				qs, err := asks.List(storeFilter(id.TeamID, in))
				if err != nil {
					return nil, ListOutput{}, err
				}
				out := ListOutput{Questions: []ask.View{}}
				for _, q := range qs {
					out.Questions = append(out.Questions, ask.ToView(q))
				}
				return nil, out, nil
			})
	}

	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true, Logger: log})
	// La autenticación ya la hizo httpapi y dejó la identidad en el contexto.
	// RequireBearerToken la pasa a las tools en req.Extra.TokenInfo; sin
	// identidad, la petición se rechaza (falla cerrado).
	return sdkauth.RequireBearerToken(func(ctx context.Context, _ string, _ *http.Request) (*sdkauth.TokenInfo, error) {
		id, ok := identity.From(ctx)
		if !ok {
			return nil, sdkauth.ErrInvalidToken
		}
		sub := "admin"
		if !id.Admin {
			sub = "key:" + id.KeyID
		}
		return &sdkauth.TokenInfo{UserID: sub, Extra: map[string]any{identityKey: id}}, nil
	}, &sdkauth.RequireBearerTokenOptions{AllowMissingExpiration: true})(h)
}

const identityKey = "identity"

// require lee la identidad que puso el middleware y exige el permiso.
func require(req *mcp.CallToolRequest, scope string) (identity.Identity, error) {
	var id identity.Identity
	ok := false
	if req != nil && req.Extra != nil && req.Extra.TokenInfo != nil {
		id, ok = req.Extra.TokenInfo.Extra[identityKey].(identity.Identity)
	}
	if !ok {
		return id, fmt.Errorf("%w: petición sin identidad", identity.ErrForbidden)
	}
	return id, id.Require(scope)
}

func storeFilter(team string, in ListInput) store.Filter {
	return store.Filter{TeamID: team, Unacked: true, Agent: in.Agent, Project: in.Project}
}
