// Subcomandos de administración (atc team|member|project|key):
// llaman al servicio local (http://127.0.0.1:$ATC_PORT) con el bearer
// ATC_API_TOKEN. Uso: docker compose exec atc /atc team list
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"atc/internal/config"
)

// runAdmin imprime los errores en stderr y sale con 1.
func runAdmin(cfg config.Config, cmd string, args []string) {
	if err := runAdminCmd(cfg, cmd, args); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func runAdminCmd(cfg config.Config, cmd string, args []string) error {
	if cfg.APIToken == "" {
		return errors.New("falta ATC_API_TOKEN en .env")
	}
	// audit no lleva subcomando, solo flags.
	if cmd == "audit" {
		if len(args) > 0 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
			fmt.Fprint(os.Stderr, adminUsage(cmd))
			return nil
		}
		return runAudit(cfg, args)
	}
	sub := ""
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	disp := map[string]func(config.Config, []string) error{
		"team":    runTeam,
		"member":  runMember,
		"project": runProject,
		"key":     runKey,
	}[cmd]
	if sub == "" || sub == "-h" || sub == "--help" || sub == "help" {
		fmt.Fprint(os.Stderr, adminUsage(cmd))
		return nil
	}
	return disp(cfg, append([]string{sub}, args...))
}

func adminUsage(cmd string) string {
	switch cmd {
	case "team":
		return `Uso: atc team <sub> [args]

  list                     lista equipos
  create <slug> <nombre> [--chat <id>]   crea un equipo
  update <team> [--slug s] [--name n] [--chat id]   actualiza (solo lo que pase)
  delete <team>            borra el equipo (acepta id o slug)

`
	case "member":
		return `Uso: atc member <sub> [args]

  list <team>              lista miembros del equipo
  add <team> <nombre> [--tg <user_id>] [--role aprobador|admin|observador]   (default aprobador)
  update <id> [--name n] [--tg id] [--role r]
  remove <id>              borra el miembro

`
	case "project":
		return `Uso: atc project <sub> [args]

  list <team>              lista proyectos del equipo
  add <team> <nombre> [--topic t]   crea un proyecto
  remove <id>              borra el proyecto

`
	case "key":
		return `Uso: atc key <sub> [args]

  list <team>              lista llaves del equipo (incluye revocadas)
  create <team> <nombre> [--scopes notify,ask]   crea una llave (default notify,ask)
  revoke <id>              revoca la llave

`
	case "audit":
		return `Uso: atc audit [flags]

  --team t      equipo (id o slug)
  --actor a     actor exacto (admin-token, web:<id>, key:<id>…)
  --action x    acción exacta (team.create, member.add, key.revoke, login.ok…)
  --since f     desde esa fecha (YYYY-MM-DD o RFC3339)
  --limit n     cuántos eventos (default 100, máx. 1000)

`
	default:
		return ""
	}
}

// ---------- audit ----------

// runAudit consulta GET /v1/admin/audit con los filtros y lo imprime como
// tabla. Uso: atc audit [--team t] [--actor a] [--action x] [--since f] [--limit n]
func runAudit(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("audit", flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprint(os.Stderr, adminUsage("audit")) }
	team := fs.String("team", "", "equipo (id o slug)")
	actor := fs.String("actor", "", "actor exacto (admin-token, web:<id>, key:<id>…)")
	action := fs.String("action", "", "acción exacta (team.create, login.ok…)")
	since := fs.String("since", "", "desde (YYYY-MM-DD o RFC3339)")
	limit := fs.Int("limit", 100, "cuántos eventos (máx. 1000)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	v := url.Values{}
	if *team != "" {
		v.Set("team", *team)
	}
	if *actor != "" {
		v.Set("actor", *actor)
	}
	if *action != "" {
		v.Set("action", *action)
	}
	if *since != "" {
		v.Set("since", *since)
	}
	if *limit > 0 {
		v.Set("limit", strconv.Itoa(*limit))
	}
	status, m, err := apiCall(cfg, http.MethodGet, "/v1/admin/audit?"+v.Encode(), nil)
	if err != nil {
		return err
	}
	if m, err = mustOK(status, m); err != nil {
		return err
	}
	tw := newTable()
	fmt.Fprintln(tw, "FECHA\tACTOR\tTEAM\tACTION\tTARGET\tDETAIL")
	for _, e := range m["audit"].([]any) {
		x := e.(map[string]any)
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", ftime(x["at"]), x["actor"], x["team_id"],
			x["action"], x["target"], x["detail"])
	}
	return tw.Flush()
}

// ---------- cliente ----------

// apiCall hace una petición al servicio local y decodifica el JSON.
func apiCall(cfg config.Config, method, path string, body any) (int, map[string]any, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rd = strings.NewReader(string(b))
	}
	req, err := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d%s", cfg.Port, path), rd)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.APIToken)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("el servicio no responde (¿está arriba? usa 'docker compose exec'): %w", err)
	}
	defer resp.Body.Close()
	var m map[string]any
	// UseNumber: los ids de Telegram no deben imprimirse como 1.23e+08.
	dec := json.NewDecoder(resp.Body)
	dec.UseNumber()
	_ = dec.Decode(&m)
	return resp.StatusCode, m, nil
}

// mustOK regresa el cuerpo decodificado o un error con el detalle del servicio.
func mustOK(status int, m map[string]any) (map[string]any, error) {
	if status >= 200 && status < 300 {
		return m, nil
	}
	if msg, ok := m["error"].(string); ok {
		return nil, fmt.Errorf("HTTP %d: %s", status, msg)
	}
	return nil, fmt.Errorf("HTTP %d", status)
}

func newTable() *tabwriter.Writer {
	return tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
}

func ftime(v any) string {
	s, ok := v.(string)
	if !ok {
		return ""
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.Format(time.DateTime)
	}
	return s
}

// ---------- team ----------

func runTeam(cfg config.Config, args []string) error {
	sub, args := args[0], args[1:]
	switch sub {
	case "list":
		status, m, err := apiCall(cfg, http.MethodGet, "/v1/admin/teams", nil)
		if err != nil {
			return err
		}
		if _, err := mustOK(status, m); err != nil {
			return err
		}
		tw := newTable()
		fmt.Fprintln(tw, "ID\tSLUG\tNAME\tCHAT_ID\tCREATED")
		for _, e := range m["teams"].([]any) {
			t := e.(map[string]any)
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", t["id"], t["slug"], t["name"], t["chat_id"], ftime(t["created_at"]))
		}
		return tw.Flush()
	case "create", "update":
		fs := flag.NewFlagSet("team "+sub, flag.ContinueOnError)
		fs.Usage = func() { fmt.Fprint(os.Stderr, adminUsage("team")) }
		chat := fs.String("chat", "", "chat_id del grupo de Telegram")
		var slug, name string
		if sub == "create" {
			if len(args) < 2 {
				return errors.New("falta slug o nombre")
			}
			slug, name, args = args[0], args[1], args[2:]
			if err := fs.Parse(args); err != nil {
				return err
			}
		} else {
			if len(args) < 1 {
				return errors.New("falta el equipo")
			}
			fs.StringVar(&slug, "slug", "", "nuevo slug")
			fs.StringVar(&name, "name", "", "nuevo nombre")
			if err := fs.Parse(args[1:]); err != nil {
				return err
			}
		}
		method, path := http.MethodPost, "/v1/admin/teams"
		body := map[string]any{}
		if sub == "create" {
			body = map[string]any{"slug": slug, "name": name, "chat_id": *chat}
		} else {
			path = "/v1/admin/teams/" + args[0]
			method = http.MethodPatch
			// PATCH parcial: solo manda lo que el usuario cambió.
			if slug != "" {
				body["slug"] = slug
			}
			if name != "" {
				body["name"] = name
			}
			if *chat != "" {
				body["chat_id"] = *chat
			}
		}
		status, m, err := apiCall(cfg, method, path, body)
		if err != nil {
			return err
		}
		if m, err = mustOK(status, m); err != nil {
			return err
		}
		fmt.Printf("equipo %s (id %s, chat %s)\n", m["slug"], m["id"], m["chat_id"])
		return nil
	case "delete":
		if len(args) < 1 {
			fmt.Fprint(os.Stderr, adminUsage("team"))
			return errors.New("falta el equipo")
		}
		status, m, err := apiCall(cfg, http.MethodDelete, "/v1/admin/teams/"+args[0], nil)
		if err != nil {
			return err
		}
		if _, err := mustOK(status, m); err != nil {
			return err
		}
		fmt.Println("equipo borrado")
		return nil
	default:
		fmt.Fprint(os.Stderr, adminUsage("team"))
		return fmt.Errorf("subcomando desconocido %q", sub)
	}
}

// ---------- member ----------

func runMember(cfg config.Config, args []string) error {
	sub, args := args[0], args[1:]
	switch sub {
	case "list":
		if len(args) < 1 {
			fmt.Fprint(os.Stderr, adminUsage("member"))
			return errors.New("falta el equipo")
		}
		status, m, err := apiCall(cfg, http.MethodGet, "/v1/admin/teams/"+args[0]+"/members", nil)
		if err != nil {
			return err
		}
		if m, err = mustOK(status, m); err != nil {
			return err
		}
		tw := newTable()
		fmt.Fprintln(tw, "ID\tNAME\tTELEGRAM_USER_ID\tROLE")
		for _, e := range m["members"].([]any) {
			mb := e.(map[string]any)
			tg := ""
			if mb["telegram_user_id"] != nil {
				tg = fmt.Sprint(mb["telegram_user_id"])
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", mb["id"], mb["name"], tg, mb["role"])
		}
		return tw.Flush()
	case "add":
		fs := flag.NewFlagSet("member add", flag.ContinueOnError)
		fs.Usage = func() { fmt.Fprint(os.Stderr, adminUsage("member")) }
		tg := fs.String("tg", "", "id de usuario de Telegram")
		role := fs.String("role", "aprobador", "rol: aprobador | admin | observador")
		if len(args) < 2 {
			fmt.Fprint(os.Stderr, adminUsage("member"))
			return errors.New("falta el equipo o el nombre")
		}
		team, name, args := args[0], args[1], args[2:]
		if err := fs.Parse(args); err != nil {
			return err
		}
		body := map[string]any{"name": name, "role": *role}
		if *tg != "" {
			id, err := strconv.ParseInt(*tg, 10, 64)
			if err != nil {
				return fmt.Errorf("--tg debe ser un id numérico (es %q)", *tg)
			}
			body["telegram_user_id"] = id
		}
		status, m, err := apiCall(cfg, http.MethodPost, "/v1/admin/teams/"+team+"/members", body)
		if err != nil {
			return err
		}
		if m, err = mustOK(status, m); err != nil {
			return err
		}
		fmt.Printf("miembro %s (id %s, rol %s)\n", m["name"], m["id"], m["role"])
		return nil
	case "update":
		fs := flag.NewFlagSet("member update", flag.ContinueOnError)
		fs.Usage = func() { fmt.Fprint(os.Stderr, adminUsage("member")) }
		name := fs.String("name", "", "nuevo nombre")
		tg := fs.String("tg", "", "id de usuario de Telegram")
		role := fs.String("role", "", "nuevo rol")
		if len(args) < 1 {
			fmt.Fprint(os.Stderr, adminUsage("member"))
			return errors.New("falta el id del miembro")
		}
		id, args := args[0], args[1:]
		if err := fs.Parse(args); err != nil {
			return err
		}
		body := map[string]any{}
		if *name != "" {
			body["name"] = *name
		}
		if *role != "" {
			body["role"] = *role
		}
		if *tg != "" {
			n, err := strconv.ParseInt(*tg, 10, 64)
			if err != nil {
				return fmt.Errorf("--tg debe ser un id numérico (es %q)", *tg)
			}
			body["telegram_user_id"] = n
		}
		status, m, err := apiCall(cfg, http.MethodPatch, "/v1/admin/members/"+id, body)
		if err != nil {
			return err
		}
		if m, err = mustOK(status, m); err != nil {
			return err
		}
		fmt.Printf("miembro %s (id %s, rol %s)\n", m["name"], m["id"], m["role"])
		return nil
	case "remove":
		if len(args) < 1 {
			fmt.Fprint(os.Stderr, adminUsage("member"))
			return errors.New("falta el id del miembro")
		}
		status, m, err := apiCall(cfg, http.MethodDelete, "/v1/admin/members/"+args[0], nil)
		if err != nil {
			return err
		}
		if _, err := mustOK(status, m); err != nil {
			return err
		}
		fmt.Println("miembro borrado")
		return nil
	default:
		fmt.Fprint(os.Stderr, adminUsage("member"))
		return fmt.Errorf("subcomando desconocido %q", sub)
	}
}

// ---------- project ----------

func runProject(cfg config.Config, args []string) error {
	sub, args := args[0], args[1:]
	switch sub {
	case "list":
		if len(args) < 1 {
			fmt.Fprint(os.Stderr, adminUsage("project"))
			return errors.New("falta el equipo")
		}
		status, m, err := apiCall(cfg, http.MethodGet, "/v1/admin/teams/"+args[0]+"/projects", nil)
		if err != nil {
			return err
		}
		if m, err = mustOK(status, m); err != nil {
			return err
		}
		tw := newTable()
		fmt.Fprintln(tw, "ID\tNAME\tTOPIC")
		for _, e := range m["projects"].([]any) {
			p := e.(map[string]any)
			fmt.Fprintf(tw, "%s\t%s\t%s\n", p["id"], p["name"], p["topic"])
		}
		return tw.Flush()
	case "add":
		fs := flag.NewFlagSet("project add", flag.ContinueOnError)
		fs.Usage = func() { fmt.Fprint(os.Stderr, adminUsage("project")) }
		topic := fs.String("topic", "", "nombre del tema de Telegram al que se enruta")
		if len(args) < 2 {
			fmt.Fprint(os.Stderr, adminUsage("project"))
			return errors.New("falta el equipo o el nombre")
		}
		team, name, args := args[0], args[1], args[2:]
		if err := fs.Parse(args); err != nil {
			return err
		}
		body := map[string]any{"name": name, "topic": *topic}
		status, m, err := apiCall(cfg, http.MethodPost, "/v1/admin/teams/"+team+"/projects", body)
		if err != nil {
			return err
		}
		if m, err = mustOK(status, m); err != nil {
			return err
		}
		fmt.Printf("proyecto %s (id %s, tema %s)\n", m["name"], m["id"], m["topic"])
		return nil
	case "remove":
		if len(args) < 1 {
			fmt.Fprint(os.Stderr, adminUsage("project"))
			return errors.New("falta el id del proyecto")
		}
		status, m, err := apiCall(cfg, http.MethodDelete, "/v1/admin/projects/"+args[0], nil)
		if err != nil {
			return err
		}
		if _, err := mustOK(status, m); err != nil {
			return err
		}
		fmt.Println("proyecto borrado")
		return nil
	default:
		fmt.Fprint(os.Stderr, adminUsage("project"))
		return fmt.Errorf("subcomando desconocido %q", sub)
	}
}

// ---------- key ----------

func runKey(cfg config.Config, args []string) error {
	sub, args := args[0], args[1:]
	switch sub {
	case "list":
		if len(args) < 1 {
			fmt.Fprint(os.Stderr, adminUsage("key"))
			return errors.New("falta el equipo")
		}
		status, m, err := apiCall(cfg, http.MethodGet, "/v1/admin/teams/"+args[0]+"/keys", nil)
		if err != nil {
			return err
		}
		if m, err = mustOK(status, m); err != nil {
			return err
		}
		tw := newTable()
		fmt.Fprintln(tw, "ID\tNAME\tPREFIX\tSCOPES\tCREATED\tLAST_USED\tREVOKED")
		for _, e := range m["keys"].([]any) {
			k := e.(map[string]any)
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", k["id"], k["name"], k["prefix"],
				k["scopes"], ftime(k["created_at"]), ftime(k["last_used_at"]), ftime(k["revoked_at"]))
		}
		return tw.Flush()
	case "create":
		fs := flag.NewFlagSet("key create", flag.ContinueOnError)
		fs.Usage = func() { fmt.Fprint(os.Stderr, adminUsage("key")) }
		scopes := fs.String("scopes", "notify,ask", "permisos separados por coma: notify, ask")
		if len(args) < 2 {
			fmt.Fprint(os.Stderr, adminUsage("key"))
			return errors.New("falta el equipo o el nombre")
		}
		team, name, args := args[0], args[1], args[2:]
		if err := fs.Parse(args); err != nil {
			return err
		}
		body := map[string]any{"name": name,
			"scopes": strings.Split(strings.TrimSpace(*scopes), ",")}
		status, m, err := apiCall(cfg, http.MethodPost, "/v1/admin/teams/"+team+"/keys", body)
		if err != nil {
			return err
		}
		if m, err = mustOK(status, m); err != nil {
			return err
		}
		k, _ := m["key"].(map[string]any)
		// El token solo se muestra esta única vez.
		fmt.Println(m["token"])
		fmt.Println("Guárdala ahora: no se puede volver a mostrar.")
		fmt.Printf("\nllave %s (id %s, scopes %s)\n", k["name"], k["id"], k["scopes"])
		return nil
	case "revoke":
		if len(args) < 1 {
			fmt.Fprint(os.Stderr, adminUsage("key"))
			return errors.New("falta el id de la llave")
		}
		status, m, err := apiCall(cfg, http.MethodDelete, "/v1/admin/keys/"+args[0], nil)
		if err != nil {
			return err
		}
		if _, err := mustOK(status, m); err != nil {
			return err
		}
		fmt.Println("llave revocada")
		return nil
	default:
		fmt.Fprint(os.Stderr, adminUsage("key"))
		return fmt.Errorf("subcomando desconocido %q", sub)
	}
}
