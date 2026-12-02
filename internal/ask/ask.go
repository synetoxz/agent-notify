// Package ask implementa preguntas de los agentes al usuario: se publican en
// Telegram con botones (y/o respuesta libre), se responden desde Telegram, y el
// agente consume la respuesta y la confirma (ack).
package ask

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"atc/internal/identity"
	"atc/internal/notify"
	"atc/internal/store"
	"atc/internal/telegram"
)

const (
	MaxOptions     = 10
	MaxOptionLen   = 60
	MaxQuestionLen = 3000
	MaxAnswerLen   = 4096 // el mismo límite del texto de un mensaje de Telegram
	MaxWait        = 50 * time.Second
	textButtonData = "t"

	// Orígenes de una respuesta (answered_via).
	ViaTelegram = "telegram"
	ViaWeb      = "web"
)

var ErrInvalid = errors.New("pregunta inválida")

// TG es lo que las preguntas necesitan de Telegram, además de notify.Service.Send.
type TG interface {
	EditMessageText(ctx context.Context, p telegram.EditParams) error
	AnswerCallbackQuery(ctx context.Context, id, text string, alert bool) error
	SendMessage(ctx context.Context, p telegram.SendParams) (int, error)
}

type Config struct {
	Allowed    map[int64]bool // quién puede responder
	DefaultTTL time.Duration
	MaxTTL     time.Duration
}

type Service struct {
	tg     TG
	sender *notify.Service
	st     *store.Store
	cfg    Config
	log    *slog.Logger
	now    func() time.Time

	mu      sync.Mutex
	waiters map[string][]chan struct{}

	// OnCreate se llama tras publicar una pregunta (el poller se despierta).
	OnCreate func()
}

func New(tg TG, sender *notify.Service, st *store.Store, cfg Config, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	if cfg.DefaultTTL <= 0 {
		cfg.DefaultTTL = time.Hour
	}
	if cfg.MaxTTL <= 0 {
		cfg.MaxTTL = 24 * time.Hour
	}
	return &Service{tg: tg, sender: sender, st: st, cfg: cfg, log: log, now: time.Now,
		waiters: map[string][]chan struct{}{}, OnCreate: func() {}}
}

// Request es la entrada de POST /questions y de la tool MCP ask.
type Request struct {
	Question   string   `json:"question"`
	Options    []string `json:"options,omitempty"`
	AllowText  *bool    `json:"allow_text,omitempty"`
	Title      string   `json:"title,omitempty"`
	Agent      string   `json:"agent,omitempty"`
	Project    string   `json:"project,omitempty"`
	Host       string   `json:"host,omitempty"`
	Topic      string   `json:"topic,omitempty"`
	TTLSeconds int      `json:"ttl_seconds,omitempty"`
	Silent     bool     `json:"silent,omitempty"`

	// TeamID lo fija el servidor a partir de la llave; nunca viene del cliente.
	// "" = equipo default (o sin equipo si no existe).
	TeamID string `json:"-"`
}

func (r *Request) normalize(def, max time.Duration) (time.Duration, bool, error) {
	r.Question = strings.TrimSpace(r.Question)
	r.Title, r.Agent, r.Project = strings.TrimSpace(r.Title), strings.TrimSpace(r.Agent), strings.TrimSpace(r.Project)
	r.Host, r.Topic = strings.TrimSpace(r.Host), strings.TrimSpace(r.Topic)
	if r.Question == "" {
		return 0, false, fmt.Errorf("%w: question es requerido", ErrInvalid)
	}
	if utf8.RuneCountInString(r.Question) > MaxQuestionLen {
		return 0, false, fmt.Errorf("%w: question excede %d caracteres", ErrInvalid, MaxQuestionLen)
	}
	if len(r.Options) > MaxOptions {
		return 0, false, fmt.Errorf("%w: máximo %d opciones", ErrInvalid, MaxOptions)
	}
	opts := r.Options[:0]
	for _, o := range r.Options {
		o = strings.TrimSpace(o)
		if o == "" {
			continue
		}
		if utf8.RuneCountInString(o) > MaxOptionLen {
			return 0, false, fmt.Errorf("%w: la opción %q excede %d caracteres", ErrInvalid, o, MaxOptionLen)
		}
		opts = append(opts, o)
	}
	r.Options = opts
	allowText := len(r.Options) == 0
	if r.AllowText != nil {
		allowText = *r.AllowText
	}
	if len(r.Options) == 0 && !allowText {
		return 0, false, fmt.Errorf("%w: sin opciones, allow_text debe ser true", ErrInvalid)
	}
	ttl := def
	if r.TTLSeconds > 0 {
		ttl = time.Duration(r.TTLSeconds) * time.Second
	}
	if ttl > max {
		return 0, false, fmt.Errorf("%w: ttl máximo %s", ErrInvalid, max)
	}
	if ttl < 30*time.Second {
		return 0, false, fmt.Errorf("%w: ttl mínimo 30s", ErrInvalid)
	}
	return ttl, allowText, nil
}

func newID() string {
	const alphabet = "abcdefghijkmnpqrstuvwxyz23456789"
	b := make([]byte, 10)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(b)
}

func cbData(id, suffix string) string { return "q:" + id + ":" + suffix }

func parseCB(data string) (id, suffix string, ok bool) {
	parts := strings.SplitN(data, ":", 3)
	if len(parts) != 3 || parts[0] != "q" {
		return "", "", false
	}
	return parts[1], parts[2], true
}

func keyboard(id string, options []string, allowText bool) *telegram.InlineKeyboard {
	kb := &telegram.InlineKeyboard{}
	long := false
	for _, o := range options {
		if utf8.RuneCountInString(o) > 20 {
			long = true
		}
	}
	perRow := 3
	if long {
		perRow = 1
	}
	var row []telegram.InlineButton
	for i, o := range options {
		row = append(row, telegram.InlineButton{Text: o, CallbackData: cbData(id, strconv.Itoa(i))})
		if len(row) == perRow {
			kb.InlineKeyboard = append(kb.InlineKeyboard, row)
			row = nil
		}
	}
	if len(row) > 0 {
		kb.InlineKeyboard = append(kb.InlineKeyboard, row)
	}
	if allowText {
		kb.InlineKeyboard = append(kb.InlineKeyboard,
			[]telegram.InlineButton{{Text: "✍️ Otra respuesta", CallbackData: cbData(id, textButtonData)}})
	}
	return kb
}

func humanTTL(d time.Duration) string {
	switch {
	case d >= time.Hour && d%time.Hour == 0:
		return fmt.Sprintf("%d h", d/time.Hour)
	case d >= time.Minute:
		return fmt.Sprintf("%d min", d/time.Minute)
	default:
		return fmt.Sprintf("%d s", d/time.Second)
	}
}

// Ask publica la pregunta y regresa su estado inicial (pending).
func (s *Service) Ask(ctx context.Context, source string, r Request) (*store.Question, error) {
	team := r.TeamID
	if team == "" {
		team = s.defaultTeam()
	}
	dest, err := s.sender.Route(team, r.Project, r.Topic)
	if err != nil {
		return nil, err
	}
	if len(s.approvers(team)) == 0 {
		return nil, fmt.Errorf("%w: nadie puede responder en este equipo; agrega aprobadores (o TELEGRAM_ALLOWED_USER_IDS)", ErrInvalid)
	}
	ttl, allowText, err := r.normalize(s.cfg.DefaultTTL, s.cfg.MaxTTL)
	if err != nil {
		return nil, err
	}
	now := s.now()
	q := &store.Question{
		ID: newID(), ChatID: dest.ChatID, Question: r.Question, Options: r.Options, AllowText: allowText,
		Agent: r.Agent, Project: r.Project, Host: r.Host, Topic: dest.Topic, Status: store.StatusPending,
		CreatedAt: now, ExpiresAt: now.Add(ttl), TeamID: team,
	}
	// Se inserta antes de enviar: un clic muy rápido ya encuentra la pregunta.
	if err := s.st.InsertQuestion(q); err != nil {
		return nil, err
	}

	html := notify.Format(notify.Request{Message: r.Question, Title: r.Title, Status: "waiting",
		Agent: r.Agent, Project: r.Project, Host: r.Host})
	hint := "Elige una opción"
	if allowText && len(r.Options) == 0 {
		hint = "Responde a este mensaje (reply) con tu respuesta"
	} else if allowText {
		hint = "Elige una opción o escribe otra respuesta"
	}
	html += "\n\n<i>" + hint + " · expira en " + humanTTL(ttl) + "</i>"

	params := telegram.SendParams{Text: html, ParseMode: "HTML", DisableNotification: r.Silent,
		LinkPreviewOptions: &telegram.LinkPreviewOptions{IsDisabled: true}}
	if len(r.Options) > 0 {
		params.ReplyMarkup = keyboard(q.ID, r.Options, allowText)
	} else {
		params.ReplyMarkup = telegram.ForceReply{ForceReply: true, InputFieldPlaceholder: "Tu respuesta"}
	}

	msgID, threadID, err := s.sender.Send(ctx, dest, params)
	if err != nil {
		_, _ = s.st.Resolve(q.ID, store.StatusCancelled)
		s.log.Error("ask", "source", source, "agent", r.Agent, "project", r.Project, "ok", false, "error", err.Error())
		return nil, err
	}
	prompt := 0
	if len(r.Options) == 0 {
		prompt = msgID
	}
	if err := s.st.MarkSent(q.ID, threadID, msgID, prompt, html); err != nil {
		return nil, err
	}
	q.ThreadID, q.MessageID, q.PromptMsgID, q.HTML = threadID, msgID, prompt, html
	s.log.Info("ask", "source", source, "id", q.ID, "agent", r.Agent, "project", r.Project,
		"topic", r.Topic, "options", len(r.Options), "allow_text", allowText, "ok", true, "message_id", msgID)
	s.OnCreate()
	return q, nil
}

// Get regresa la pregunta; si sigue pendiente y wait > 0, espera hasta que se
// resuelva o pase wait (máx. 50 s): el agente no tiene que preguntar a cada rato.
// defaultTeam regresa el id del equipo default, o "" si no existe.
func (s *Service) defaultTeam() string {
	t, err := s.st.GetTeamBySlug("default")
	if err != nil {
		return ""
	}
	return t.ID
}

// approvers regresa quién puede responder las preguntas del equipo. Sin
// equipo (preguntas de versiones anteriores) se usa TELEGRAM_ALLOWED_USER_IDS.
func (s *Service) approvers(team string) map[int64]bool {
	if team == "" {
		return s.cfg.Allowed
	}
	ids, err := s.st.ApproverIDs(team)
	if err != nil {
		s.log.Error("ask: aprobadores del equipo", "team", team, "error", err.Error())
		return nil
	}
	return ids
}

// canAnswer indica si el usuario puede responder la pregunta.
func (s *Service) canAnswer(q *store.Question, userID int64) bool {
	return s.approvers(q.TeamID)[userID]
}

// memberOf indica si el usuario es miembro del equipo (cualquier rol). Para
// AnswerWeb: quien ni siquiera es miembro recibe ErrNotFound (no delata que
// la pregunta existe), igual que en las lecturas.
func (s *Service) memberOf(team string, userID int64) bool {
	ms, err := s.st.MembershipsFor(userID)
	if err != nil {
		s.log.Error("ask: membresías del usuario", "team", team, "user_id", userID, "error", err.Error())
		return false
	}
	for _, m := range ms {
		if m.TeamID == team {
			return true
		}
	}
	return false
}

// CanAnswer indica si el usuario puede responder las preguntas del equipo
// (misma regla que Telegram: admins y aprobadores del equipo con cuenta de
// Telegram, o TELEGRAM_ALLOWED_USER_IDS para preguntas sin equipo). El
// backoffice web la usa para saber si muestra el formulario; la autoridad
// final sigue siendo AnswerWeb.
func (s *Service) CanAnswer(team string, userID int64) bool {
	return s.approvers(team)[userID]
}

// scoped lee la pregunta y la oculta (ErrNotFound) si es de otro equipo.
// team "" = sin restricción (administrador).
func (s *Service) scoped(team, id string) (*store.Question, error) {
	q, err := s.st.GetQuestion(id)
	if err != nil {
		return nil, err
	}
	if team != "" && q.TeamID != team {
		return nil, store.ErrNotFound
	}
	return q, nil
}

// Get regresa la pregunta; si sigue pendiente espera hasta wait. team limita
// la búsqueda a ese equipo ("" = cualquiera).
func (s *Service) Get(ctx context.Context, team, id string, wait time.Duration) (*store.Question, error) {
	wait = min(max(wait, 0), MaxWait)
	var ch chan struct{}
	if wait > 0 {
		ch = s.subscribe(id)
		defer s.unsubscribe(id, ch)
	}
	q, err := s.scoped(team, id)
	if err != nil || q.Status != store.StatusPending || wait == 0 {
		return q, err
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-ch:
	case <-t.C:
	case <-ctx.Done():
	}
	return s.st.GetQuestion(id)
}

// Ack marca la respuesta como consumida. Solo preguntas ya resueltas.
func (s *Service) Ack(team, id string) (*store.Question, error) {
	q, err := s.scoped(team, id)
	if err != nil {
		return nil, err
	}
	if q.Status == store.StatusPending {
		return nil, fmt.Errorf("%w: la pregunta sigue pendiente; no hay respuesta que confirmar", ErrInvalid)
	}
	if err := s.st.Ack(id, s.now()); err != nil {
		return nil, err
	}
	s.log.Info("ack", "id", id, "agent", q.Agent, "project", q.Project)
	return s.st.GetQuestion(id)
}

// Cancel retira una pregunta pendiente (el agente ya no necesita la respuesta).
func (s *Service) Cancel(ctx context.Context, team, id string) (*store.Question, error) {
	if _, err := s.scoped(team, id); err != nil {
		return nil, err
	}
	ok, err := s.st.Resolve(id, store.StatusCancelled)
	if err != nil {
		return nil, err
	}
	q, err := s.st.GetQuestion(id)
	if err != nil {
		return nil, err
	}
	if ok {
		s.finalize(ctx, q)
		s.broadcast(id)
	}
	return q, nil
}

func (s *Service) List(f store.Filter) ([]*store.Question, error) { return s.st.ListQuestions(f) }

// Pending indica si hay preguntas esperando respuesta (para el poller on-demand).
func (s *Service) Pending() bool {
	n, err := s.st.CountPending()
	return err == nil && n > 0
}

// ExpireDue cierra las preguntas vencidas.
func (s *Service) ExpireDue(ctx context.Context) {
	qs, err := s.st.DueExpired(s.now())
	if err != nil {
		s.log.Error("expire", "error", err.Error())
		return
	}
	for _, q := range qs {
		if ok, _ := s.st.Resolve(q.ID, store.StatusExpired); ok {
			q.Status = store.StatusExpired
			s.finalize(ctx, q)
			s.broadcast(q.ID)
			s.log.Info("expired", "id", q.ID, "agent", q.Agent, "project", q.Project)
		}
	}
}

// RunExpirer revisa vencimientos cada every hasta que ctx termine.
func (s *Service) RunExpirer(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		s.ExpireDue(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// ---------- updates de Telegram ----------

// HandleUpdate procesa un update de Telegram (clic en botón o reply de texto).
func (s *Service) HandleUpdate(ctx context.Context, u telegram.Update) {
	if c := u.CallbackQuery; c != nil {
		s.seeUser(c.From)
		s.handleCallback(ctx, c)
		return
	}
	for _, m := range []*telegram.Message{u.Message, u.EditedMessage, u.ChannelPost} {
		if m == nil {
			continue
		}
		if m.Chat != nil {
			_ = s.st.SeeChat(m.Chat.ID, m.Chat.Title, m.Chat.Type)
		}
		if m.From != nil {
			s.seeUser(*m.From)
		}
		if m == u.Message {
			s.handleReply(ctx, m)
		}
	}
	if u.MyChatMember != nil && u.MyChatMember.Chat != nil {
		c := u.MyChatMember.Chat
		_ = s.st.SeeChat(c.ID, c.Title, c.Type)
	}
}

func (s *Service) seeUser(u telegram.User) {
	if !u.IsBot {
		_ = s.st.SeeUser(u.ID, u.DisplayName(), u.Username)
	}
}

func (s *Service) handleCallback(ctx context.Context, c *telegram.CallbackQuery) {
	id, suffix, ok := parseCB(c.Data)
	if !ok {
		_ = s.tg.AnswerCallbackQuery(ctx, c.ID, "", false)
		return
	}
	q, err := s.st.GetQuestion(id)
	if err != nil {
		_ = s.tg.AnswerCallbackQuery(ctx, c.ID, "Pregunta desconocida.", false)
		return
	}
	if !s.canAnswer(q, c.From.ID) {
		s.log.Warn("respuesta no autorizada", "id", id, "team", q.TeamID, "user_id", c.From.ID, "user", c.From.DisplayName())
		_ = s.tg.AnswerCallbackQuery(ctx, c.ID, "No estás autorizado para responder esta pregunta.", true)
		return
	}
	if q.Status != store.StatusPending {
		_ = s.tg.AnswerCallbackQuery(ctx, c.ID, "Esta pregunta ya está cerrada ("+statusES(q.Status)+").", false)
		return
	}

	if suffix == textButtonData {
		if !q.AllowText {
			_ = s.tg.AnswerCallbackQuery(ctx, c.ID, "Esta pregunta no acepta texto libre.", false)
			return
		}
		prompt, _, err := s.sender.Send(ctx, notify.Dest{ChatID: q.ChatID, Topic: q.Topic}, telegram.SendParams{
			Text:            "✍️ Escribe tu respuesta (reply a este mensaje):\n<i>" + notify.Escape(short(q.Question, 120)) + "</i>",
			ParseMode:       "HTML",
			ReplyMarkup:     telegram.ForceReply{ForceReply: true, InputFieldPlaceholder: "Tu respuesta"},
			ReplyParameters: &telegram.ReplyParameters{MessageID: q.MessageID, AllowSendingWithoutReply: true},
		})
		if err != nil {
			s.log.Error("ask: prompt de texto", "id", id, "error", err.Error())
			_ = s.tg.AnswerCallbackQuery(ctx, c.ID, "No pude abrir la respuesta libre; intenta de nuevo.", true)
			return
		}
		_ = s.st.SetPromptMsgID(id, prompt)
		_ = s.tg.AnswerCallbackQuery(ctx, c.ID, "Escribe tu respuesta como reply.", false)
		return
	}

	idx, err := strconv.Atoi(suffix)
	if err != nil || idx < 0 || idx >= len(q.Options) {
		_ = s.tg.AnswerCallbackQuery(ctx, c.ID, "Opción inválida.", false)
		return
	}
	s.answer(ctx, q, &idx, "", c.From, ViaTelegram)
	_ = s.tg.AnswerCallbackQuery(ctx, c.ID, "Registrado: "+q.Options[idx], false)
}

func (s *Service) handleReply(ctx context.Context, m *telegram.Message) {
	if m.ReplyToMessage == nil || m.From == nil || m.Chat == nil || strings.TrimSpace(m.Text) == "" {
		return
	}
	q, err := s.st.QuestionByMessage(strconv.FormatInt(m.Chat.ID, 10), m.ReplyToMessage.MessageID)
	if err != nil || q.Status != store.StatusPending || !q.AllowText {
		return
	}
	if !s.canAnswer(q, m.From.ID) {
		s.log.Warn("respuesta no autorizada", "id", q.ID, "team", q.TeamID, "user_id", m.From.ID, "user", m.From.DisplayName())
		return
	}
	s.answer(ctx, q, nil, strings.TrimSpace(m.Text), *m.From, ViaTelegram)
}

// answer registra la respuesta si la pregunta sigue pendiente (la primera
// gana, sea de Telegram o de la web) y, si la ganó, edita el mensaje, despierta
// a los waiters y audita. Regresa true solo para el ganador.
func (s *Service) answer(ctx context.Context, q *store.Question, idx *int, text string, by telegram.User, via string) bool {
	ok, err := s.st.Answer(q.ID, idx, text, by.ID, by.DisplayName(), via, s.now())
	if err != nil || !ok {
		return false
	}
	q, err = s.st.GetQuestion(q.ID)
	if err != nil {
		return false
	}
	s.auditAnswer(q, via, by.ID)
	s.log.Info("answered", "id", q.ID, "agent", q.Agent, "project", q.Project, "by", by.ID,
		"kind", kind(idx), "via", via)
	s.finalize(ctx, q)
	s.broadcast(q.ID)
	return true
}

// auditAnswer escribe question.answer en la bitácora. El detalle nunca lleva
// el texto de la respuesta: solo el origen.
func (s *Service) auditAnswer(q *store.Question, via string, byID int64) {
	if err := s.st.Audit(store.AuditEntry{At: s.now(), Actor: via + ":" + strconv.FormatInt(byID, 10),
		TeamID: q.TeamID, Action: "question.answer", Target: q.ID,
		Detail: `{"via":` + strconv.Quote(via) + `}`}); err != nil {
		s.log.Error("ask: no se pudo auditar", "action", "question.answer", "id", q.ID, "error", err.Error())
	}
}

// AnswerWeb registra una respuesta desde el backoffice web (issue #24) con la
// misma regla de autorización y el mismo camino que Telegram: si gana, el
// mensaje de Telegram se edita igual y los waiters se despiertan con la
// respuesta. Es idempotente ante doble clic y carreras: si la pregunta ya se
// respondió (o expiró/canceló), gana la primera respuesta y aquí regresa la
// pregunta con su estado real y store.ErrConflict.
//
// Errores: store.ErrNotFound (no existe o es de otro equipo),
// identity.ErrForbidden (no puede responder), ErrInvalid (idx fuera de rango,
// texto en pregunta que no lo admite, vacío o demasiado largo) y
// store.ErrConflict (ya no está pendiente).
func (s *Service) AnswerWeb(ctx context.Context, team, id string, tgUserID int64, name string, idx *int, text string) (*store.Question, error) {
	q, err := s.scoped(team, id)
	if err != nil {
		return nil, err
	}
	// Un no miembro del equipo recibe ErrNotFound (no delata que la pregunta
	// existe), salvo el admin de instancia (Allowed), que ve todo y recibe
	// ErrForbidden si canAnswer no lo deja responder.
	if q.TeamID != "" && !s.memberOf(q.TeamID, tgUserID) && !s.cfg.Allowed[tgUserID] {
		return nil, store.ErrNotFound
	}
	if !s.canAnswer(q, tgUserID) {
		return q, fmt.Errorf("%w: no puedes responder preguntas de este equipo", identity.ErrForbidden)
	}
	if idx != nil && (*idx < 0 || *idx >= len(q.Options)) {
		return q, fmt.Errorf("%w: opción fuera de rango", ErrInvalid)
	}
	text = strings.TrimSpace(text)
	switch {
	case idx == nil && text == "":
		return q, fmt.Errorf("%w: la respuesta está vacía", ErrInvalid)
	case idx != nil && text != "":
		text = "" // la opción manda
	case text != "":
		if !q.AllowText {
			return q, fmt.Errorf("%w: esta pregunta no acepta texto libre", ErrInvalid)
		}
		if utf8.RuneCountInString(text) > MaxAnswerLen {
			return q, fmt.Errorf("%w: la respuesta excede %d caracteres", ErrInvalid, MaxAnswerLen)
		}
	}
	if q.Status != store.StatusPending {
		return q, fmt.Errorf("%w: la pregunta ya no está pendiente (%s)", store.ErrConflict, statusES(q.Status))
	}
	by := telegram.User{ID: tgUserID, FirstName: name}
	if s.answer(ctx, q, idx, text, by, ViaWeb) {
		fresh, err := s.st.GetQuestion(q.ID)
		if err != nil {
			return q, nil
		}
		return fresh, nil
	}
	// Perdió la carrera: regresa la pregunta tal como quedó (quién ganó).
	if fresh, err := s.st.GetQuestion(q.ID); err == nil {
		return fresh, fmt.Errorf("%w: alguien respondió primero", store.ErrConflict)
	}
	return q, fmt.Errorf("%w: alguien respondió primero", store.ErrConflict)
}

func kind(idx *int) string {
	if idx != nil {
		return "option"
	}
	return "text"
}

// finalize edita el mensaje original: quita botones y deja el resultado.
func (s *Service) finalize(ctx context.Context, q *store.Question) {
	if q.MessageID == 0 {
		return
	}
	// Quita la línea "Elige una opción · expira en …".
	base := q.HTML
	if i := strings.LastIndex(base, "\n\n<i>"); i > 0 {
		base = base[:i]
	}
	var line string
	switch q.Status {
	case store.StatusAnswered:
		ans := q.AnswerText
		if q.AnswerIndex != nil && *q.AnswerIndex < len(q.Options) {
			ans = q.Options[*q.AnswerIndex]
		}
		line = "✅ <b>Respuesta:</b> " + notify.Escape(short(ans, 500)) +
			"\n<i>— " + notify.Escape(q.AnsweredByN) + "</i>"
	case store.StatusExpired:
		line = "⌛ <b>Expiró sin respuesta</b>"
	case store.StatusCancelled:
		line = "🚫 <b>Cancelada por el agente</b>"
	}
	err := s.tg.EditMessageText(ctx, telegram.EditParams{ChatID: q.ChatID, MessageID: q.MessageID,
		Text: base + "\n\n" + line, ParseMode: "HTML",
		LinkPreviewOptions: &telegram.LinkPreviewOptions{IsDisabled: true}})
	if err != nil {
		s.log.Warn("ask: no se pudo editar el mensaje", "id", q.ID, "error", err.Error())
	}
}

func statusES(st string) string {
	switch st {
	case store.StatusAnswered:
		return "ya respondida"
	case store.StatusExpired:
		return "expirada"
	case store.StatusCancelled:
		return "cancelada"
	}
	return st
}

func short(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n]) + "…"
}

// ---------- espera (waiters) ----------

func (s *Service) subscribe(id string) chan struct{} {
	ch := make(chan struct{})
	s.mu.Lock()
	s.waiters[id] = append(s.waiters[id], ch)
	s.mu.Unlock()
	return ch
}

func (s *Service) unsubscribe(id string, ch chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ws := s.waiters[id]
	for i, w := range ws {
		if w == ch {
			s.waiters[id] = append(ws[:i], ws[i+1:]...)
			break
		}
	}
	if len(s.waiters[id]) == 0 {
		delete(s.waiters, id)
	}
}

func (s *Service) broadcast(id string) {
	s.mu.Lock()
	ws := s.waiters[id]
	delete(s.waiters, id)
	s.mu.Unlock()
	for _, ch := range ws {
		close(ch)
	}
}

// Seen lista los chats y usuarios que el bot ha visto (para whoami).
func (s *Service) Seen() ([]store.SeenChat, []store.SeenUser, error) { return s.st.Seen() }

// SetNow sustituye el reloj (tests).
func (s *Service) SetNow(f func() time.Time) { s.now = f }
