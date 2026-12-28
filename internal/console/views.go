package console

import (
	"context"
	_ "embed"
	"html/template"
	"net/http"
	"strconv"

	"github.com/swipt-automation/swipt/internal/views"
)

// The views page shows an app's interface as Xcode's view debugger does: its views one
// before the other in space, each with the picture of what it draws, and all about the one
// that is chosen.

//go:embed views.html
var viewsSource string

var viewsPage = template.Must(template.New("views").Parse(viewsSource))

// ViewsPath is where the page is served.
const ViewsPath = Path + "/views/"

type viewsAnswer struct {
	Windows []*views.Object `json:"windows,omitempty"`
	// Taken tells one hierarchy from the next, whose pictures are others.
	Taken int64  `json:"taken,omitempty"`
	Error string `json:"error,omitempty"`
}

type objectAnswer struct {
	Properties  []views.Property `json:"properties"`
	Constraints []string         `json:"constraints,omitempty"`
	Error       string           `json:"error,omitempty"`
}

// serveViews answers the page and what it asks for.
func (c *console) serveViews(w http.ResponseWriter, r *http.Request, name string) {
	if name == "" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; img-src 'self'; frame-ancestors 'none'")
		_ = viewsPage.Execute(w, struct{ Token, Base string }{c.options.Token, ViewsPath})
		return
	}
	run, err := c.options.Developer.Run(r.URL.Query().Get("run"))
	if err != nil {
		writeJSON(w, http.StatusOK, viewsAnswer{Error: err.Error()})
		return
	}
	if name == "views" && r.Method == http.MethodPost {
		// It stops the app for some seconds: only the page itself may ask for it.
		if !sameOrigin(r) {
			http.Error(w, "the views are taken by the console's own page", http.StatusForbidden)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), commandWithin)
		defer cancel()
		if _, err = run.TakeViews(ctx); err != nil {
			writeJSON(w, http.StatusOK, viewsAnswer{Error: err.Error()})
			return
		}
	} else if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "this is read with GET", http.StatusMethodNotAllowed)
		return
	}
	taken, found := run.Views()
	if !found {
		writeJSON(w, http.StatusOK, viewsAnswer{Error: "the views were not taken yet"})
		return
	}
	if name == "views" {
		writeJSON(w, http.StatusOK, viewsAnswer{Windows: taken.Windows, Taken: taken.Taken.UnixMilli()})
		return
	}
	object, found := taken.Find(r.URL.Query().Get("object"))
	switch {
	case !found:
		writeJSON(w, http.StatusNotFound, objectAnswer{Error: "the view is not in the hierarchy any more"})
	case name == "object":
		writeJSON(w, http.StatusOK, objectAnswer{Properties: object.Properties(), Constraints: taken.Constraints(object)})
	case name == "picture":
		picture := object.Picture()
		if picture == nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Content-Length", strconv.Itoa(len(picture)))
		// The address names the hierarchy it is of, so it never changes.
		w.Header().Set("Cache-Control", "private, max-age=3600, immutable")
		_, _ = w.Write(picture)
	default:
		http.NotFound(w, r)
	}
}
