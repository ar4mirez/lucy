// Package web is the phone-first page lucy serves on its remote transport (LUCY-VIEW-005,
// LUCY-VIEW-007): one HTML page, one script and one style sheet, embedded in the binary, with no
// third-party asset and no inline script, so a strict Content-Security-Policy holds. The page shows
// status and the decisions that wait on the owner, answers and approves them, and follows a run's
// session; everything it shows from the API is set as text, never as markup.
package web

import (
	"embed"
	"html/template"
	"io"
)

//go:embed assets/app.js assets/app.css
var assets embed.FS

//go:embed assets/index.html
var indexHTML string

var index = template.Must(template.New("index").Parse(indexHTML))

// CSP is the Content-Security-Policy every web response carries: only lucy's own script, style and
// API, no inline script or style, no frames, no forms posted elsewhere, no base URL.
const CSP = "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; " +
	"base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// Asset returns an embedded asset by its served name ("app.js" or "app.css") and its content type.
func Asset(name string) ([]byte, string, bool) {
	types := map[string]string{"app.js": "text/javascript; charset=utf-8", "app.css": "text/css; charset=utf-8"}
	ct, ok := types[name]
	if !ok {
		return nil, "", false
	}
	b, err := assets.ReadFile("assets/" + name)
	return b, ct, err == nil
}

// Page writes the page, showing the daemon's certificate fingerprint as text, so the owner checks
// it against lucy devices pair before entering a code.
func Page(w io.Writer, fingerprint string) error {
	return index.Execute(w, struct{ Fingerprint string }{fingerprint})
}
