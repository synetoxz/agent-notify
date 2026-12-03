// atc (Agent Traffic Control): servicio de notificaciones y preguntas de agentes vía Telegram.
//
//	atc serve        levanta HTTP (/healthz, /notify, /mcp)
//	atc whoami [s]   pide al servicio en marcha escuchar s seg. y lista chats/usuarios vistos
//	atc healthcheck  GET /healthz local; exit 0/1 (HEALTHCHECK de Docker)
//	atc team|member|project|key …   administra equipos, miembros, proyectos y llaves (ver 'atc team help')
//	atc audit [--team t] [--actor a] [--action x] [--limit n]   consulta la bitácora de auditoría
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"text/tabwriter"
	"time"

	"atc/internal/ask"
	"atc/internal/config"
	"atc/internal/httpapi"
	"atc/internal/mcpserver"
	"atc/internal/notify"
	"atc/internal/store"
	"atc/internal/telegram"
	"atc/internal/web"
)

var version = "dev"

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	cfg, err := config.Load()
	if err != nil {
		fatal(log, err)
	}
	switch cmd {
	case "serve":
		err = serve(cfg, log)
	case "whoami":
		err = whoami(cfg)
	case "healthcheck":
		err = healthcheck(cfg)
	case "version":
		fmt.Println(version)
	case "team", "member", "project", "key", "audit":
		runAdmin(cfg, cmd, os.Args[2:])
		return
	default:
		err = fmt.Errorf("subcomando desconocido %q (serve | whoami | healthcheck | team | member | project | key | audit | version)", cmd)
	}
	if err != nil {
		fatal(log, err)
	}
}

func fatal(log *slog.Logger, err error) {
	log.Error("fatal", "error", err.Error())
	os.Exit(1)
}

func serve(cfg config.Config, log *slog.Logger) error {
	for _, d := range cfg.Deprecated {
		log.Warn("config: variable obsoleta", "vieja", d[0], "nueva", d[1])
	}
	if err := cfg.ValidateServe(); err != nil {
		return err
	}
	st, err := store.Open(filepath.Join(cfg.DataDir, "agent-notify.db" /* nombre histórico: no se cambia para no partir instalaciones */), filepath.Join(cfg.DataDir, "topics.json"))
	if err != nil {
		return err
	}
	defer st.Close()

	boot, err := st.BootstrapDefault(cfg.ChatID, cfg.AllowedUserIDs, time.Now())
	if err != nil {
		return fmt.Errorf("bootstrap: %w", err)
	}
	// Siempre una línea: al actualizar, created:false confirma que se montó la
	// base existente (ver docs/deploy.md).
	log.Info("bootstrap", "team", "default", "created", boot.Created, "chat_set", boot.ChatSet, "added_approvers", boot.AddedMembers, "adopted_questions", boot.Adopted, "topics_copied", boot.TopicsCopied)

	if cfg.ChatID == "" {
		log.Warn("modo configuración: falta TELEGRAM_CHAT_ID; los envíos responden 503. Corre 'atc whoami' para obtenerlo")
	}
	if len(cfg.AllowedUserIDs) == 0 {
		log.Warn("TELEGRAM_ALLOWED_USER_IDS vacío: nadie puede responder preguntas (usa whoami para obtener ids)")
	}

	tg := telegram.New(cfg.APIBase, cfg.BotToken, log)
	svc := notify.NewService(tg, st, cfg.ChatID, log)
	asks := ask.New(tg, svc, st, ask.Config{Allowed: cfg.AllowedUserIDs,
		DefaultTTL: cfg.QuestionTTL, MaxTTL: cfg.QuestionMaxTTL}, log)
	poller := ask.NewPoller(tg, st, asks.HandleUpdate, asks.Pending,
		ask.PollerConfig{Mode: cfg.PollMode, Wait: cfg.PollWait, Interval: cfg.PollInterval}, log)
	asks.OnCreate = poller.Wake

	// Backoffice web (issue #22): solo si ATC_UI no está en off. Las sesiones
	// web usan cookies propias y no sirven para las rutas del API.
	var webSvc *web.Service
	if cfg.UI {
		webSvc = web.New(web.Deps{Store: st, Sender: svc, Bot: tg, Admins: cfg.AllowedUserIDs,
			Ask: asks, Listener: poller, PublicURL: cfg.PublicURL, Log: log})
	} else {
		log.Info("ui", "enabled", false)
	}

	handler := httpapi.New(httpapi.Deps{Notify: svc, Ask: asks, Poller: poller, APIToken: cfg.APIToken, Keys: st, Store: st,
		MCP: mcpserver.New(svc, asks, version, log), Web: webSvc, Log: log})

	srv := &http.Server{
		Addr:              fmt.Sprintf(":%d", cfg.Port),
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      120 * time.Second, // envíos con reintentos, ?wait=50 y /admin/seen?listen=80
		IdleTimeout:       120 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go poller.Run(ctx)
	go asks.RunExpirer(ctx, 15*time.Second)
	go purgeLoop(ctx, st, webSvc, cfg.AuditRetentionDays, log)

	errc := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", srv.Addr, "version", version, "api_base", cfg.APIBase,
			"poll_mode", cfg.PollMode, "poll_wait", cfg.PollWait.String(), "allowed_users", len(cfg.AllowedUserIDs))
		errc <- srv.ListenAndServe()
	}()

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down")
	sctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// purgeLoop borra cada hora lo vencido (códigos de login, sesiones web
// cerradas hace más de 30 días) y el estado interno de los límites por IP.
// La bitácora de auditoría se purga una vez al día con la retención dada
// (0 días = no purgar): al arrancar y luego cada 24 horas.
func purgeLoop(ctx context.Context, st *store.Store, webSvc *web.Service, auditDays int, log *slog.Logger) {
	purgeAudit := func() {
		if auditDays <= 0 {
			return
		}
		n, err := st.PurgeAudit(time.Now().AddDate(0, 0, -auditDays))
		if err != nil {
			log.Error("purge", "audit_error", err.Error())
			return
		}
		if n > 0 {
			log.Info("purge", "audit", n, "retention_days", auditDays)
		}
	}
	purgeAudit() // el arranque limpia lo acumulado mientras estuvo apagado
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	day := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			codes, sessions, err := st.PurgeExpired(time.Now())
			if err != nil {
				log.Error("purge", "error", err.Error())
				continue
			}
			if webSvc != nil {
				webSvc.Cleanup()
			}
			if codes > 0 || sessions > 0 {
				log.Info("purge", "codes", codes, "sessions", sessions)
			}
			day++
			if day >= 24 {
				day = 0
				purgeAudit()
			}
		}
	}
}

// whoami consulta al servicio en ejecución (que es el único que puede leer de
// Telegram): lo pone a escuchar unos segundos y lista chats y usuarios vistos.
// Uso: docker compose exec atc /atc whoami [segundos]
func whoami(cfg config.Config) error {
	if cfg.APIToken == "" {
		return errors.New("falta ATC_API_TOKEN en .env")
	}
	listen := 60
	if len(os.Args) > 2 {
		if n, err := strconv.Atoi(os.Args[2]); err == nil && n >= 0 && n <= 80 {
			listen = n
		}
	}
	fmt.Printf("Escuchando %d s: manda ahora /start@<usuario_de_tu_bot> en el grupo…\n", listen)
	req, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/admin/seen?listen=%d", cfg.Port, listen), nil)
	req.Header.Set("Authorization", "Bearer "+cfg.APIToken)
	resp, err := (&http.Client{Timeout: time.Duration(listen+15) * time.Second}).Do(req)
	if err != nil {
		return fmt.Errorf("el servicio no responde (¿está arriba? usa 'docker compose exec'): %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("/admin/seen: HTTP %d", resp.StatusCode)
	}
	var out struct {
		Chats []store.SeenChat `json:"chats"`
		Users []store.SeenUser `json:"users"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return err
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "\nCHAT_ID\tTITLE\tTYPE\tLAST_SEEN")
	for _, c := range out.Chats {
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\n", c.ID, c.Title, c.Type, c.LastSeen.Format(time.DateTime))
	}
	fmt.Fprintln(tw, "\nUSER_ID\tNAME\tUSERNAME\tALLOWED\tLAST_SEEN")
	for _, u := range out.Users {
		fmt.Fprintf(tw, "%d\t%s\t%s\t%v\t%s\n", u.ID, u.Name, u.Username, cfg.AllowedUserIDs[u.ID], u.LastSeen.Format(time.DateTime))
	}
	tw.Flush()
	fmt.Println("\nTELEGRAM_CHAT_ID = el chat del supergrupo (-100…). TELEGRAM_ALLOWED_USER_IDS = ids separados por coma.")
	return nil
}

func healthcheck(cfg config.Config) error {
	c := &http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get(fmt.Sprintf("http://127.0.0.1:%d/healthz", cfg.Port))
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("healthz: HTTP %d", resp.StatusCode)
	}
	return nil
}
