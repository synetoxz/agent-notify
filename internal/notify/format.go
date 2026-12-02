// Package notify contiene la lógica de negocio: validar, formatear y enviar.
// HTTP y MCP llaman a Service.Notify; ninguno sabe de Telegram.
package notify

import (
	"errors"
	"fmt"
	"html"
	"strings"
	"unicode/utf16"
)

const (
	MaxLen          = 4096
	TruncatedSuffix = "…(truncado)"
	MaxTopicLen     = 128
)

var emojis = map[string]string{
	"success": "✅",
	"error":   "❌",
	"info":    "ℹ️",
	"waiting": "⏳",
}

// Request es la entrada común de /notify y de la tool MCP.
type Request struct {
	Message string `json:"message"`
	Title   string `json:"title,omitempty"`
	Status  string `json:"status,omitempty"`
	Agent   string `json:"agent,omitempty"`
	Project string `json:"project,omitempty"`
	Host    string `json:"host,omitempty"`
	Topic   string `json:"topic,omitempty"`
	Silent  bool   `json:"silent,omitempty"`

	// TeamID lo fija el servidor a partir de la llave; nunca viene del cliente.
	TeamID string `json:"-"`
}

var ErrInvalid = errors.New("solicitud inválida")

// Normalize recorta espacios, aplica defaults y valida.
func (r *Request) Normalize() error {
	r.Message = strings.TrimSpace(r.Message)
	r.Title = strings.TrimSpace(r.Title)
	r.Status = strings.ToLower(strings.TrimSpace(r.Status))
	r.Agent = strings.TrimSpace(r.Agent)
	r.Project = strings.TrimSpace(r.Project)
	r.Host = strings.TrimSpace(r.Host)
	r.Topic = strings.TrimSpace(r.Topic)
	if r.Status == "" {
		r.Status = "info"
	}
	if r.Message == "" {
		return fmt.Errorf("%w: message es requerido", ErrInvalid)
	}
	if _, ok := emojis[r.Status]; !ok {
		return fmt.Errorf("%w: status debe ser success, error, info o waiting", ErrInvalid)
	}
	if len([]rune(r.Topic)) > MaxTopicLen {
		return fmt.Errorf("%w: topic excede %d caracteres", ErrInvalid, MaxTopicLen)
	}
	return nil
}

// Emoji regresa el emoji del status (ℹ️ si es desconocido).
func Emoji(status string) string {
	if e, ok := emojis[status]; ok {
		return e
	}
	return emojis["info"]
}

// Escape escapa & < > (y comillas, inocuo) para parse_mode=HTML.
func Escape(s string) string { return html.EscapeString(s) }

// textLen mide como Telegram: unidades UTF-16 del texto visible.
func textLen(s string) int { return len(utf16.Encode([]rune(s))) }

// truncateText recorta s para que mida a lo más n unidades UTF-16, sin partir runas.
func truncateText(s string, n int) string {
	if n <= 0 {
		return ""
	}
	used := 0
	for i, r := range s {
		w := utf16.RuneLen(r)
		if w < 0 {
			w = 1
		}
		if used+w > n {
			return s[:i]
		}
		used += w
	}
	return s
}

// Format arma el HTML del mensaje. El límite de 4096 se calcula sobre el texto
// visible (lo que cuenta Telegram tras parsear el HTML); se recorta el texto
// crudo antes de escaparlo para no partir entidades como &amp;.
func Format(r Request) string {
	var hdrHTML, hdrText strings.Builder

	e := Emoji(r.Status)
	hdrHTML.WriteString(e)
	hdrText.WriteString(e)
	if r.Title != "" {
		hdrHTML.WriteString(" <b>" + Escape(r.Title) + "</b>")
		hdrText.WriteString(" " + r.Title)
	}

	var meta []string
	for _, v := range []string{r.Agent, r.Project, r.Host} {
		if v != "" {
			meta = append(meta, v)
		}
	}
	if len(meta) > 0 {
		m := strings.Join(meta, " · ")
		hdrHTML.WriteString("\n<i>" + Escape(m) + "</i>")
		hdrText.WriteString("\n" + m)
	}

	const sep = "\n\n"
	budget := MaxLen - textLen(hdrText.String()) - textLen(sep)
	body := r.Message
	if textLen(body) > budget {
		body = truncateText(body, budget-textLen(TruncatedSuffix)) + TruncatedSuffix
	}
	return hdrHTML.String() + sep + Escape(body)
}
