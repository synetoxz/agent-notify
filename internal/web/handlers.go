// Handlers de /ui: pedir el código, ingresarlo, la pantalla mínima y salir.
// Todos los caminos de POST /ui/login responden igual (misma pantalla, status
// 200 y cookies) exista o no la persona: lo que distingue los casos es solo el
// log, que nunca incluye el código, el nonce ni tokens.
package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"atc/internal/identity"
	"atc/internal/notify"
	"atc/internal/store"
	"atc/internal/telegram"
)

const (
	cookieLogin   = "atc_login"
	cookieSession = "atc_session"
)

// El mensaje que el bot manda por privado con el código.
const codeMsgFmt = "Tu código para entrar a ATC es %s. Vence en 5 minutos. Si no lo pediste, ignóralo."

// loginForm (GET /ui/login): la pantalla para pedir el código.
func (s *Service) loginForm(w http.ResponseWriter, r *http.Request) {
	// Con sesión viva no tiene caso pedir código: directo al backoffice.
	if tok := cookieValue(r, cookieSession); tok != "" {
		if _, err := s.Store.LookupWebSession(tok, s.now(), sessionIdle); err == nil {
			http.Redirect(w, r, "/ui/", http.StatusSeeOther)
			return
		}
	}
	s.renderPage(w, http.StatusOK, "login", pageData{Title: "Entrar", BotUser: s.botUsername(r.Context())})
}

func cookieValue(r *http.Request, name string) string {
	c, err := r.Cookie(name)
	if err != nil {
		return ""
	}
	return c.Value
}

// loginRequest (POST /ui/login): resuelve el usuario, crea el código y lo
// manda por privado. La respuesta es idéntica exista o no la persona, y
// también si falló el envío o el límite de la base; solo el log distingue.
func (s *Service) loginRequest(w http.ResponseWriter, r *http.Request) {
	if !s.limCode.allow(ipOf(r)) {
		s.renderError(w, http.StatusTooManyRequests,
			"Demasiadas solicitudes desde tu conexión. Espera unos minutos e inténtalo de nuevo.")
		return
	}
	// Si el navegador ya trae un nonce (reenvió el formulario), se reusa: así
	// el código que ya le llegó sigue sirviendo aunque el nuevo pedido caiga en
	// el límite de un código por minuto.
	nonce := cookieValue(r, cookieLogin)
	if !validNonce(nonce) {
		var err error
		if nonce, err = nonceCookie(); err != nil {
			s.Log.Error("web: nonce", "error", err.Error())
			s.renderError(w, http.StatusInternalServerError, "Error interno.")
			return
		}
	}
	// La cookie se pone siempre, exista o no el usuario (las respuestas son
	// indistinguibles; el navegador guarda el nonce por si el usuario reenvía
	// el formulario).
	http.SetCookie(w, &http.Cookie{
		Name: cookieLogin, Value: nonce, Path: "/", MaxAge: int(loginNonceTTL.Seconds()),
		HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
	// El código se emite y se manda en segundo plano: si la respuesta esperara
	// a Telegram, tardaría más para las cuentas reales y el tiempo revelaría
	// quién es miembro.
	user, ip := r.FormValue("user"), ipOf(r)
	s.inflight.Add(1)
	go func() {
		defer s.inflight.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		s.issueCode(ctx, user, ip, nonce)
	}()
	s.renderSent(w, r)
}

// Wait espera a que terminen los envíos de código en curso (tests y apagado).
func (s *Service) Wait() { s.inflight.Wait() }

// issueCode resuelve el usuario y, si tiene acceso, crea el código ligado al
// navegador y lo manda por privado. Los caminos que no mandan nada dejan el
// log como única diferencia: nunca la respuesta.
func (s *Service) issueCode(ctx context.Context, user, ip, nonce string) {
	tgID, ok := s.resolveUser(user)
	if !ok {
		s.Log.Info("login: pedido sin cuenta reconocida", "remote", ip)
		return
	}
	if !s.eligible(tgID) {
		s.Log.Info("login: pedido sin acceso", "remote", ip)
		return
	}
	code, err := s.Store.CreateLoginCode(tgID, nonce, s.now(), codeTTL)
	switch {
	case errors.Is(err, store.ErrRateLimited):
		s.Log.Info("login: código pedido hace poco", "remote", ip)
		return
	case err != nil:
		s.Log.Error("login: no se pudo crear el código", "error", err.Error(), "remote", ip)
		return
	}
	if s.Sender == nil {
		s.Log.Error("login: sin salida de mensajes; el código no se mandó")
		return
	}
	_, _, err = s.Sender.Send(ctx, notify.Dest{ChatID: strconv.FormatInt(tgID, 10)},
		telegram.SendParams{Text: notify.Escape(sprintfCode(code)), ParseMode: "HTML"})
	if err != nil {
		// El error ya viene redactado por el cliente de Telegram. No se
		// loguean params: llevan el código.
		s.Log.Warn("login: el mensaje privado no salió", "error", err.Error(), "remote", ip)
		return
	}
	s.Log.Info("login: código mandado por privado", "remote", ip)
}

func sprintfCode(code string) string { return fmt.Sprintf(codeMsgFmt, code) }

func (s *Service) renderSent(w http.ResponseWriter, r *http.Request) {
	s.renderPage(w, http.StatusOK, "sent", pageData{
		Title: "Revisa tu Telegram", BotUser: s.botUsername(r.Context()),
	})
}

// loginCode (POST /ui/login/code): consume el código ligado al navegador y
// crea la sesión web.
func (s *Service) loginCode(w http.ResponseWriter, r *http.Request) {
	if !s.limTry.allow(ipOf(r)) {
		s.renderError(w, http.StatusTooManyRequests,
			"Demasiados intentos desde tu conexión. Espera unos minutos e inténtalo de nuevo.")
		return
	}
	nonce := cookieValue(r, cookieLogin)
	code := strings.TrimSpace(r.FormValue("code"))
	tgID, err := s.Store.ConsumeLoginCodeByBrowser(nonce, code, s.now())
	if err != nil {
		reason := reasonOf(err)
		s.auditLogin("login.fail", 0, r, map[string]string{"reason": reason})
		s.Log.Info("login: código rechazado", "reason", reason, "remote", ipOf(r))
		s.renderPage(w, http.StatusOK, "sent", pageData{
			Title: "Revisa tu Telegram", BotUser: s.botUsername(r.Context()),
			Error: "Código incorrecto o vencido. Pide uno nuevo en la página de entrar.",
		})
		return
	}
	// El acceso pudo haber cambiado entre el pedido del código y este momento.
	if !s.eligible(tgID) {
		s.auditLogin("login.fail", tgID, r, map[string]string{"reason": "sin acceso"})
		s.Log.Info("login: acceso retirado antes de entrar", "remote", ipOf(r))
		s.renderError(w, http.StatusForbidden, "Tu cuenta ya no tiene acceso. Pregunta al administrador.")
		return
	}
	token, _, err := s.Store.CreateWebSession(tgID, r.UserAgent(), s.now(), sessionMax)
	if err != nil {
		s.Log.Error("login: no se pudo crear la sesión", "error", err.Error())
		s.renderError(w, http.StatusInternalServerError, "Error interno.")
		return
	}
	secure := strings.HasPrefix(s.PublicURL, "https://")
	http.SetCookie(w, &http.Cookie{
		Name: cookieSession, Value: token, Path: "/", MaxAge: int(sessionMax.Seconds()),
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: secure,
	})
	// Rota (borra) la cookie del pedido de código: ya cumplió su papel.
	http.SetCookie(w, &http.Cookie{
		Name: cookieLogin, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: secure,
	})
	s.auditLogin("login.ok", tgID, r, nil)
	s.Log.Info("login: sesión creada", "remote", ipOf(r))
	http.Redirect(w, r, "/ui/", http.StatusSeeOther)
}

func reasonOf(err error) string {
	switch {
	case errors.Is(err, store.ErrExpired):
		return "vencido"
	case errors.Is(err, store.ErrNotFound):
		return "sin código"
	default:
		return "incorrecto"
	}
}

// auditLogin escribe en la bitácora un evento con actor web:<id> (login.ok,
// login.fail, logout). Nunca incluye el código ni el nonce: solo el motivo
// genérico.
func (s *Service) auditLogin(action string, tgID int64, r *http.Request, detail map[string]string) {
	actor := "web"
	if tgID != 0 {
		actor = "web:" + strconv.FormatInt(tgID, 10)
	}
	d := "{}"
	if len(detail) > 0 {
		if b, err := json.Marshal(detail); err == nil {
			d = string(b)
		}
	}
	if err := s.Store.Audit(store.AuditEntry{At: s.now(), Actor: actor, Action: action,
		Target: strconv.FormatInt(tgID, 10), Detail: d}); err != nil {
		s.Log.Error("web: no se pudo auditar", "action", action, "error", err.Error())
	}
}

// home (GET /ui/): los equipos visibles para el usuario y, por cada uno,
// preguntas pendientes y uso de llaves. Los roles se calculan en cada request
// (los trae uiAuth), así que reflejan al momento lo que dice la tabla members.
func (s *Service) home(w http.ResponseWriter, r *http.Request) {
	id, ok := identity.From(r.Context())
	if !ok || !id.IsWeb() {
		http.Redirect(w, r, "/ui/login", http.StatusSeeOther)
		return
	}
	name := s.webUserName(id.WebUserID)
	canAudit := id.Admin
	for _, role := range id.Teams {
		if role == store.RoleAdmin {
			canAudit = true
		}
	}
	ts, err := s.admin.ListTeams(id)
	if err != nil {
		s.Log.Error("web: no se pudo listar los equipos", "err", err)
	}
	cards := make([]teamCard, 0, len(ts))
	for _, t := range ts {
		role := id.Role(t.ID)
		if id.Admin {
			role = "admin de instancia"
		}
		card := teamCard{Slug: t.Slug, Name: t.Name, Role: role}
		if qs, err := s.Store.ListQuestions(store.Filter{TeamID: t.ID, Status: store.StatusPending, Limit: 200}); err == nil {
			card.Pending = len(qs)
		}
		if ks, err := s.Store.ListAgentKeys(t.ID); err == nil {
			for _, k := range ks {
				if k.RevokedAt != nil {
					continue
				}
				card.ActiveKeys++
				if k.LastUsedAt != nil && (card.LastUsed == nil || k.LastUsedAt.After(*card.LastUsed)) {
					card.LastUsed = k.LastUsedAt
				}
			}
		}
		card.LastUsedTxt = fmtTime(card.LastUsed)
		cards = append(cards, card)
	}
	slices.SortFunc(cards, func(a, b teamCard) int { return strings.Compare(a.Name, b.Name) })
	// Issue #31: el admin de instancia elige el grupo del equipo nuevo entre
	// los que el bot ya vio (con los asignados marcados).
	var chats []chatOpt
	if id.Admin {
		chats = s.loadChats(id, "")
	}
	okMsg, flash := flashOf(r)
	s.renderPage(w, http.StatusOK, "home", pageData{
		Title: "Equipos", Name: name, BotUser: s.botUsername(r.Context()),
		Admin: id.Admin, CanAudit: canAudit,
		Ok: okMsg, Flash: flash, Teams: cards, Chats: chats,
	})
}

// logout (POST /ui/logout): revoca la sesión y borra la cookie. Queda en la
// bitácora como logout con actor web:<id> (si había sesión válida).
func (s *Service) logout(w http.ResponseWriter, r *http.Request) {
	if tok := cookieValue(r, cookieSession); tok != "" {
		if ws, err := s.Store.LookupWebSession(tok, s.now(), sessionIdle); err == nil {
			if err := s.Store.RevokeWebSession(ws.ID, s.now()); err != nil {
				s.Log.Error("logout: no se pudo revocar", "error", err.Error())
			}
			s.auditLogin("logout", ws.TelegramUserID, r, nil)
		}
	}
	secure := strings.HasPrefix(s.PublicURL, "https://")
	http.SetCookie(w, &http.Cookie{
		Name: cookieSession, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: secure,
	})
	http.Redirect(w, r, "/ui/login", http.StatusSeeOther)
}

// style sirve el CSS embebido (el CSP 'self' no permite <style> en línea).
func (s *Service) style(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	_, _ = w.Write([]byte(cssFS))
}
