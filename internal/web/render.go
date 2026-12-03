// Pantallas del backoffice (issues #22 y #23): login, "revisa tu Telegram",
// el inicio (equipos visibles con pendientes y uso de llaves), la pantalla de
// un equipo (miembros, proyectos y llaves), la respuesta de creación de una
// llave y el error genérico.
//
// html/template + embed.FS; sin JS. Todo dato del usuario pasa por el escape
// automático de html/template (no se usa template.HTML). El CSS vive en
// /ui/assets/style.css porque el CSP no permite estilos en línea.
package web

import (
	"embed"
	"html/template"
	"net/http"
)

//go:embed templates/*.html
var templatesFS embed.FS

// cssFS es el CSS embebido (se sirve como archivo): mínimo, legible, con modo
// claro y oscuro (prefers-color-scheme) y usable en el celular.
const cssFS = `:root{color-scheme:light dark}
*{box-sizing:border-box}
body{font-family:system-ui,sans-serif;max-width:44rem;margin:2rem auto 4rem;padding:0 1rem;
  line-height:1.45;color:#1c2733;background:#fbfcfe}
h1{font-size:1.35rem}h2{font-size:1.1rem;margin-top:2rem}h3{font-size:1rem}
a{color:#1a6dd6}
nav{margin-bottom:1.5rem;font-size:.95rem}
.badge{display:inline-block;font-size:.78rem;font-weight:600;border-radius:.75rem;
  padding:.05rem .55rem;vertical-align:middle;background:#eef1f5;color:#3a4351;border:1px solid #c6cdd6}
table{border-collapse:collapse;width:100%;margin:.5rem 0 1rem;font-size:.95rem}
th,td{text-align:left;padding:.4rem .5rem;border-bottom:1px solid #d8dee7;vertical-align:top}
th{color:#5b6470;font-weight:600;font-size:.85rem}
form{margin:.5rem 0}
fieldset{border:0;padding:0;margin:.5rem 0}
fieldset label{display:inline-block;font-weight:400;margin:0 .75rem 0 0}
input,select,textarea{font-size:1rem;padding:.4rem;border:1px solid #c6cdd6;border-radius:.375rem;
  color:inherit;background:inherit;max-width:100%}
label{font-weight:600;display:block;margin:.5rem 0 .15rem;font-size:.9rem}
button{font-size:.95rem;padding:.4rem .8rem;cursor:pointer;background:#1a6dd6;color:#fff;
  border:0;border-radius:.375rem;margin:.15rem .25rem .15rem 0}
button.sec{background:transparent;color:inherit;border:1px solid #c6cdd6}
button.danger{background:transparent;color:#b3261e;border:1px solid #d3a29f}
.rowform{display:flex;flex-wrap:wrap;gap:.35rem;align-items:end;margin:0}
.rowform label{margin:0;font-size:.8rem;font-weight:400;color:#5b6470}
.err{color:#b3261e}
.okmsg{color:#146c2e}
.callout{border-left:4px solid #1a6dd6;background:#eef4fd;padding:.6rem .9rem;border-radius:.3rem;margin:1rem 0}
.muted{color:#5b6470;font-size:.9rem}
code{font-family:ui-monospace,monospace;font-size:.9rem;overflow-wrap:anywhere}
.token{display:block;padding:.75rem;border:1px dashed #1a6dd6;border-radius:.375rem;
  font-size:1.05rem;margin:.75rem 0}
.card{border:1px solid #d8dee7;border-radius:.5rem;padding:.75rem 1rem;margin:.75rem 0}
section{margin-bottom:1rem}
@media (max-width:600px){
  body{margin-top:1rem}
  th,td{padding:.3rem .25rem;font-size:.88rem}
  input,select{max-width:100%}
}
@media (prefers-color-scheme:dark){
  body{color:#e8ecf2;background:#14181f}
  a{color:#7db1f5}
  .badge{background:#232a35;color:#c4ccd8;border-color:#3a4351}
  th,td{border-color:#2c333e}
  th,.muted,.rowform label{color:#98a1ae}
  input,select,textarea{border-color:#3a4351}
  button.sec,button.danger{border-color:#3a4351}
  .card{border-color:#2c333e}
  .okmsg{color:#5dc26d}
  .err{color:#f08c84}
  .token{border-color:#7db1f5}
  .callout{background:#1b2533;border-left-color:#7db1f5}
}`

type pageData struct {
	Title    string
	Error    string // pantalla de error genérica
	Ok       string // mensaje de éxito (PRG, texto fijo)
	Flash    string // mensaje de aviso/error no fatal (PRG, texto fijo)
	BotUser  string
	Name     string
	Admin    bool
	CanAudit bool // ve el enlace a /ui/audit (admin de instancia o de equipo)

	// Pantalla de inicio: equipos visibles con pendientes y llaves.
	Teams []teamCard

	// Grupos conocidos para el select de los formularios de equipo (issue
	// #31): en el inicio para crear equipo; en la pantalla del equipo va en
	// Team.Chats.
	Chats []chatOpt

	// Pantalla de un equipo.
	Team *teamPage

	// Pantallas de preguntas (issue #24): el historial y el detalle.
	Questions *questionsPage
	Question  *questionPage

	// Bitácora de auditoría (issue #25).
	Audit *auditPage

	// Respuesta de crear una llave (token una sola vez).
	NewKey *newKeyPage
}

var pages = map[string]*template.Template{}

func init() {
	base, err := templatesFS.ReadFile("templates/base.html")
	if err != nil {
		panic(err)
	}
	for _, name := range []string{"login", "sent", "home", "error", "team", "key_created", "questions", "question", "audit"} {
		body, err := templatesFS.ReadFile("templates/" + name + ".html")
		if err != nil {
			panic(err)
		}
		t, err := template.New("base.html").Parse(string(base))
		if err != nil {
			panic(err)
		}
		if _, err := t.New(name).Parse(string(body)); err != nil {
			panic(err)
		}
		pages[name] = t
	}
}

// renderPage escribe una página con las cabeceras de caché ya puestas por
// secure(). Los errores de plantilla no deben mandar media página: se loguean
// y se responde un error genérico.
func (s *Service) renderPage(w http.ResponseWriter, status int, name string, data pageData) {
	t := pages[name]
	if t == nil {
		s.renderError(w, http.StatusInternalServerError, "Error interno.")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := t.ExecuteTemplate(w, "base.html", data); err != nil {
		s.Log.Error("web: plantilla", "page", name, "error", err.Error())
	}
}

func (s *Service) renderError(w http.ResponseWriter, status int, msg string) {
	s.renderPage(w, status, "error", pageData{Title: "Error", Error: msg})
}
