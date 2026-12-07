package app

import (
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	siteSEOStart = "<!-- starindex:seo:start -->"
	siteSEOEnd   = "<!-- starindex:seo:end -->"
)

func (a *App) serveSiteShell(w http.ResponseWriter, r *http.Request, file string) {
	// The installer and legacy builds can still serve their standalone shell.
	if a.DB == nil || strings.HasSuffix(r.URL.Path, "/index.html") {
		http.ServeFile(w, r, file)
		return
	}
	source, err := os.ReadFile(file)
	if err != nil {
		http.ServeFile(w, r, file)
		return
	}
	before, rest, start := strings.Cut(string(source), siteSEOStart)
	_, after, end := strings.Cut(rest, siteSEOEnd)
	if !start || !end {
		http.ServeFile(w, r, file)
		return
	}

	head := siteSEOHead(a.Settings(), r.URL.Path == "/")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// index.html's mtime does not change when a setting changes.
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeContent(w, r, "index.html", time.Time{}, strings.NewReader(before+head+after))
}

func siteSEOHead(settings Row, home bool) string {
	name := strings.TrimSpace(str(settings["site_name"]))
	title := strings.TrimSpace(str(settings["seo_title"]))
	if title == "" {
		title = name
	}
	description := strings.TrimSpace(str(settings["seo_description"]))
	if description == "" {
		description = strings.TrimSpace(str(settings["site_description"]))
	}
	pageTitle := name
	if home {
		pageTitle = title
	}
	meta := func(name, value string) string {
		return `<meta name="` + name + `" content="` + escape(value) + `">`
	}
	return strings.Join([]string{
		"",
		"<title>" + escape(pageTitle) + "</title>",
		meta("description", description),
		meta("keywords", strings.TrimSpace(str(settings["seo_keywords"]))),
		meta("starindex:site-name", name),
		meta("starindex:seo-title", title),
		"",
	}, "\n")
}
