// Package telegram es un cliente mínimo de la Bot API: solo lo que usa atc.
//
// El token va en la ruta de cada URL (/bot<TOKEN>/método), y net/http lo incluye
// en sus errores (*url.Error). Por eso todo error que sale de este paquete pasa
// por redact antes de devolverse.
package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

const (
	DefaultTimeout     = 10 * time.Second
	DefaultMaxAttempts = 3
	maxRetryAfter      = 60 * time.Second
)

type Client struct {
	base        string
	token       string
	hc          *http.Client
	timeout     time.Duration // por intento
	log         *slog.Logger
	maxAttempts int
	backoffBase time.Duration
	// sleep se puede sustituir en tests.
	sleep func(ctx context.Context, d time.Duration) error
}

type Option func(*Client)

// WithBackoffBase cambia la espera base del backoff exponencial (tests).
func WithBackoffBase(d time.Duration) Option { return func(c *Client) { c.backoffBase = d } }

// WithSleep sustituye la función de espera (tests).
func WithSleep(f func(context.Context, time.Duration) error) Option {
	return func(c *Client) { c.sleep = f }
}

func New(base, token string, log *slog.Logger, opts ...Option) *Client {
	if log == nil {
		log = slog.Default()
	}
	c := &Client{
		base:        strings.TrimRight(base, "/"),
		token:       token,
		hc:          &http.Client{},
		timeout:     DefaultTimeout,
		log:         log,
		maxAttempts: DefaultMaxAttempts,
		backoffBase: 500 * time.Millisecond,
		sleep:       sleepCtx,
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// APIError es una respuesta ok=false de Telegram.
type APIError struct {
	Method          string
	Code            int
	Description     string
	RetryAfter      int
	MigrateToChatID int64
}

func (e *APIError) Error() string {
	return fmt.Sprintf("telegram %s: %d %s", e.Method, e.Code, e.Description)
}

// IsThreadNotFound indica que el message_thread_id ya no existe (tema borrado).
func IsThreadNotFound(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Code == 400 &&
		strings.Contains(strings.ToLower(ae.Description), "thread not found")
}

type apiResponse struct {
	OK          bool            `json:"ok"`
	Result      json.RawMessage `json:"result"`
	ErrorCode   int             `json:"error_code"`
	Description string          `json:"description"`
	Parameters  *struct {
		RetryAfter      int   `json:"retry_after"`
		MigrateToChatID int64 `json:"migrate_to_chat_id"`
	} `json:"parameters"`
}

func (c *Client) redact(err error) error {
	if err == nil || c.token == "" {
		return err
	}
	msg := err.Error()
	if !strings.Contains(msg, c.token) {
		return err
	}
	return errors.New(strings.ReplaceAll(msg, c.token, "<redacted>"))
}

// call ejecuta un método con reintentos: 429 respeta retry_after; 5xx y errores
// de red usan backoff exponencial. Máximo maxAttempts intentos en total.
func (c *Client) call(ctx context.Context, method string, params, result any) error {
	return c.callWith(ctx, method, params, result, c.maxAttempts, c.timeout)
}

func (c *Client) callWith(ctx context.Context, method string, params, result any, attempts int, timeout time.Duration) error {
	body, err := json.Marshal(params)
	if err != nil {
		return err
	}
	url := c.base + "/bot" + c.token + "/" + method

	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		wait, err := c.once(ctx, method, url, body, result, attempt, timeout)
		if err == nil {
			return nil
		}
		lastErr = err
		if wait < 0 || attempt == attempts {
			break
		}
		c.log.Warn("telegram retry", "method", method, "attempt", attempt, "wait", wait.String(), "error", err.Error())
		if err := c.sleep(ctx, wait); err != nil {
			return c.redact(err)
		}
	}
	return lastErr
}

// once hace un intento. wait >= 0 significa "reintentable tras esperar wait".
func (c *Client) once(parent context.Context, method, url string, body []byte, result any, attempt int, timeout time.Duration) (time.Duration, error) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return -1, c.redact(err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.hc.Do(req)
	if err != nil {
		if parent.Err() != nil {
			return -1, c.redact(err)
		}
		return c.backoff(attempt), c.redact(err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return c.backoff(attempt), c.redact(err)
	}

	var ar apiResponse
	if err := json.Unmarshal(raw, &ar); err != nil {
		if resp.StatusCode >= 500 {
			return c.backoff(attempt), fmt.Errorf("telegram %s: HTTP %d", method, resp.StatusCode)
		}
		return -1, fmt.Errorf("telegram %s: respuesta no JSON (HTTP %d)", method, resp.StatusCode)
	}
	if ar.OK {
		if result != nil && len(ar.Result) > 0 {
			if err := json.Unmarshal(ar.Result, result); err != nil {
				return -1, fmt.Errorf("telegram %s: decodificando result: %w", method, err)
			}
		}
		return 0, nil
	}

	code := ar.ErrorCode
	if code == 0 {
		code = resp.StatusCode
	}
	ae := &APIError{Method: method, Code: code, Description: ar.Description}
	if ar.Parameters != nil {
		ae.RetryAfter = ar.Parameters.RetryAfter
		ae.MigrateToChatID = ar.Parameters.MigrateToChatID
	}

	switch {
	case code == http.StatusTooManyRequests:
		d := time.Duration(ae.RetryAfter) * time.Second
		if d <= 0 {
			d = c.backoff(attempt)
		}
		return min(d, maxRetryAfter), ae
	case code >= 500:
		return c.backoff(attempt), ae
	case ae.MigrateToChatID != 0:
		c.log.Warn("telegram: el grupo migró de chat_id; actualiza TELEGRAM_CHAT_ID en .env y reinicia",
			"new_chat_id", ae.MigrateToChatID)
		return -1, ae
	default:
		return -1, ae
	}
}

// backoff exponencial: base, 2·base, 4·base…
func (c *Client) backoff(attempt int) time.Duration { return c.backoffBase << (attempt - 1) }

// InlineButton es un botón de inline keyboard (solo callback_data).
type InlineButton struct {
	Text         string `json:"text"`
	CallbackData string `json:"callback_data"`
}

type InlineKeyboard struct {
	InlineKeyboard [][]InlineButton `json:"inline_keyboard"`
}

// ForceReply abre el campo de respuesta en el cliente de Telegram.
type ForceReply struct {
	ForceReply            bool   `json:"force_reply"`
	InputFieldPlaceholder string `json:"input_field_placeholder,omitempty"`
	Selective             bool   `json:"selective,omitempty"`
}

type ReplyParameters struct {
	MessageID                int  `json:"message_id"`
	AllowSendingWithoutReply bool `json:"allow_sending_without_reply,omitempty"`
}

type LinkPreviewOptions struct {
	IsDisabled bool `json:"is_disabled"`
}

// SendParams son los campos de sendMessage que usamos.
type SendParams struct {
	ChatID              string              `json:"chat_id"`
	Text                string              `json:"text"`
	ParseMode           string              `json:"parse_mode,omitempty"`
	MessageThreadID     int                 `json:"message_thread_id,omitempty"`
	DisableNotification bool                `json:"disable_notification,omitempty"`
	LinkPreviewOptions  *LinkPreviewOptions `json:"link_preview_options,omitempty"`
	ReplyMarkup         any                 `json:"reply_markup,omitempty"`
	ReplyParameters     *ReplyParameters    `json:"reply_parameters,omitempty"`
}

// SendMessage envía un mensaje y regresa su message_id.
func (c *Client) SendMessage(ctx context.Context, p SendParams) (int, error) {
	var msg struct {
		MessageID int `json:"message_id"`
	}
	if err := c.call(ctx, "sendMessage", p, &msg); err != nil {
		return 0, err
	}
	return msg.MessageID, nil
}

// EditParams son los campos de editMessageText que usamos.
type EditParams struct {
	ChatID             string              `json:"chat_id"`
	MessageID          int                 `json:"message_id"`
	Text               string              `json:"text"`
	ParseMode          string              `json:"parse_mode,omitempty"`
	ReplyMarkup        *InlineKeyboard     `json:"reply_markup,omitempty"`
	LinkPreviewOptions *LinkPreviewOptions `json:"link_preview_options,omitempty"`
}

// EditMessageText reemplaza el texto (y quita los botones si ReplyMarkup es nil).
// "message is not modified" no se considera error.
func (c *Client) EditMessageText(ctx context.Context, p EditParams) error {
	err := c.call(ctx, "editMessageText", p, nil)
	var ae *APIError
	if errors.As(err, &ae) && strings.Contains(ae.Description, "message is not modified") {
		return nil
	}
	return err
}

// AnswerCallbackQuery quita el "cargando" del botón y opcionalmente muestra un aviso.
func (c *Client) AnswerCallbackQuery(ctx context.Context, id, text string, alert bool) error {
	p := map[string]any{"callback_query_id": id}
	if text != "" {
		p["text"] = text
		p["show_alert"] = alert
	}
	return c.call(ctx, "answerCallbackQuery", p, nil)
}

// CreateForumTopic crea un tema y regresa su message_thread_id.
func (c *Client) CreateForumTopic(ctx context.Context, chatID, name string) (int, error) {
	var t struct {
		MessageThreadID int `json:"message_thread_id"`
	}
	err := c.call(ctx, "createForumTopic", map[string]string{"chat_id": chatID, "name": name}, &t)
	if err != nil {
		return 0, err
	}
	return t.MessageThreadID, nil
}

// GetMe describe al propio bot. Lo usa el backoffice web para armar el enlace
// "abre @<bot> y presiona Iniciar" cuando un código no llega por privado.
func (c *Client) GetMe(ctx context.Context) (User, error) {
	var u User
	err := c.call(ctx, "getMe", map[string]any{}, &u)
	return u, err
}

type User struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Username  string `json:"username"`
}

// DisplayName: "Nombre Apellido" o @username.
func (u User) DisplayName() string {
	n := strings.TrimSpace(u.FirstName + " " + u.LastName)
	if n == "" && u.Username != "" {
		return "@" + u.Username
	}
	if n == "" {
		return fmt.Sprint(u.ID)
	}
	return n
}

type Chat struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`
	Type  string `json:"type"`
}

type Message struct {
	MessageID       int      `json:"message_id"`
	MessageThreadID int      `json:"message_thread_id"`
	From            *User    `json:"from"`
	Chat            *Chat    `json:"chat"`
	Text            string   `json:"text"`
	ReplyToMessage  *Message `json:"reply_to_message"`
}

type CallbackQuery struct {
	ID      string   `json:"id"`
	From    User     `json:"from"`
	Message *Message `json:"message"`
	Data    string   `json:"data"`
}

type Update struct {
	UpdateID      int            `json:"update_id"`
	Message       *Message       `json:"message"`
	EditedMessage *Message       `json:"edited_message"`
	ChannelPost   *Message       `json:"channel_post"`
	CallbackQuery *CallbackQuery `json:"callback_query"`
	MyChatMember  *struct {
		Chat *Chat `json:"chat"`
	} `json:"my_chat_member"`
}

// GetUpdates hace un long poll: Telegram retiene la petición hasta wait (máx. 50 s)
// o hasta que llega algo. offset confirma (y descarta) todo lo anterior a él.
// Un solo intento: el poller decide cuándo reintentar.
func (c *Client) GetUpdates(ctx context.Context, offset int, wait time.Duration) ([]Update, error) {
	p := map[string]any{
		"timeout":         int(wait / time.Second),
		"limit":           100,
		"allowed_updates": []string{"message", "callback_query", "my_chat_member"},
	}
	if offset > 0 {
		p["offset"] = offset
	}
	var ups []Update
	err := c.callWith(ctx, "getUpdates", p, &ups, 1, wait+c.timeout)
	return ups, err
}
