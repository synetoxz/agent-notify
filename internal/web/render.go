// Pantallas del backoffice (issue #22): login, "revisa tu Telegram" con
// ingreso de código, la página mínima de inicio y un error genérico.
// html/template + embed.FS; sin JS. El CSS vive en /ui/assets/style.css
// porque el CSP no permite estilos en línea.
package web

import (
	"embed"
	"html/template"
	"net/http"
)

//go:embed templates/*.html
var templatesFS embed.FS

// cssFS es el CSS mínimo embebido (se sirve como archivo).
const cssFS = `body{font-family:system-ui,sans-serif;max-width:28rem;margin:3rem auto;padding:0 1rem;color:#1c2733}
h1{font-size:1.25rem}form{display:flex;flex-direction:column;gap:.75rem;margin-top:1rem}
input,button{font-size:1rem;padding:.5rem}button{cursor:pointer;background:#1a6dd6;color:#fff;border:0;border-radius:.375rem}
button.sec{background:#eef1f5;color:#1c2733;border:1px solid #c6cdd6}
label{font-weight:600}.err{color:#b3261e}.hint{color:#5b6470;font-size:.9rem}
ul{margin:.5rem 0;padding-left:1.2rem}.muted{color:#5b6470}`

type pageData struct {
	Title   string
	Error   string
	BotUser string
	Name    string
	Admin   bool
	Roles   []roleView
}

var pages = map[string]*template.Template{}

func init() {
	base, err := templatesFS.ReadFile("templates/base.html")
	if err != nil {
		panic(err)
	}
	for _, name := range []string{"login", "sent", "home", "error"} {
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
// secure(). Los errores de plantilla no deben mandar media página: se loguan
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
