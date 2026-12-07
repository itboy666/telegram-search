package app

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

func TestSiteSEOSettingsAndHTMLMySQL(t *testing.T) {
	a := newCatalogKeywordSearchFixture(t)
	a.Root = t.TempDir()
	build := filepath.Join(a.Root, "public", "build")
	if err := os.MkdirAll(build, 0700); err != nil {
		t.Fatal(err)
	}
	const shell = `<!doctype html><html lang="zh-CN"><head>
<!-- starindex:seo:start -->
<title>旧版星索</title>
<meta name="description" content="旧版描述">
<meta name="keywords" content="">
<meta name="starindex:site-name" content="旧版星索">
<meta name="starindex:seo-title" content="旧版星索">
<!-- starindex:seo:end -->
<script type="module" src="/build/assets/fixture.js"></script>
</head><body><div id="app"></div></body></html>`
	if err := os.WriteFile(filepath.Join(build, "index.html"), []byte(shell), 0600); err != nil {
		t.Fatal(err)
	}
	a.Mux = http.NewServeMux()
	a.Register()
	handler := a.Handler()

	type session struct{ token, csrf string }
	newAdmin := func(name string, super bool, fields Row) session {
		t.Helper()
		id, err := catalogInsert(a.DB, "admins", Row{
			"username": name, "display_name": name, "password_hash": "", "status": 1, "is_super": super, "created_at": now(),
		})
		if err != nil {
			t.Fatal(err)
		}
		if !super {
			role, err := a.catalogSaveRole(Row{
				"name": name, "permissions": []any{"settings.read", "settings.update"}, "fields": Row{"settings": fields},
			}, id, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.DB.Exec("INSERT INTO ts_admin_roles(admin_id,role_id) VALUES(?,?)", id, role["id"]); err != nil {
				t.Fatal(err)
			}
		}
		s := session{randomHex(32), randomHex(24)}
		if _, err := a.catalogTransaction(func(tx *sql.Tx) (Row, error) {
			return nil, insertSession(tx, "admin", id, s.token, s.csrf)
		}); err != nil {
			t.Fatal(err)
		}
		return s
	}
	admin := newAdmin("seo_admin", true, nil)
	reader := newAdmin("seo_reader", false, Row{"seo_description": "read"})
	call := func(s session, method, path string, body Row, want int) *httptest.ResponseRecorder {
		t.Helper()
		var payload string
		if body != nil {
			payload = encode(body)
		}
		r := httptest.NewRequest(method, "https://example.com"+path, strings.NewReader(payload))
		if s.token != "" {
			r.AddCookie(&http.Cookie{Name: "starindex_admin", Value: s.token})
			r.Header.Set("X-CSRF-Token", s.csrf)
		}
		if body != nil {
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Origin", "https://example.com")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s returned %d, want %d: %s", method, path, w.Code, want, w.Body)
		}
		return w
	}
	const settingsPath = "/admin/api/settings"
	save := func(body Row, want int) Row {
		t.Helper()
		return object(decode(call(admin, http.MethodPost, settingsPath, body, want).Body.String())["data"])
	}
	render := func(path string) (string, map[string]string) {
		t.Helper()
		w := call(session{}, http.MethodGet, path, nil, http.StatusOK)
		if !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") ||
			(!strings.Contains(w.Header().Get("Cache-Control"), "no-cache") && !strings.Contains(w.Header().Get("Cache-Control"), "no-store")) {
			t.Fatalf("unexpected SPA headers: %v", w.Header())
		}
		doc, err := html.Parse(w.Body)
		if err != nil {
			t.Fatal(err)
		}
		var titles, scripts int
		var title string
		metadata := map[string]string{}
		var walk func(*html.Node)
		walk = func(node *html.Node) {
			if node.Type == html.ElementNode {
				switch node.Data {
				case "title":
					titles++
					if node.FirstChild != nil {
						title = node.FirstChild.Data
					}
				case "meta":
					var name, content string
					for _, attr := range node.Attr {
						switch attr.Key {
						case "name":
							name = attr.Val
						case "content":
							content = attr.Val
						}
					}
					if name != "" {
						if _, exists := metadata[name]; exists {
							t.Fatalf("duplicate metadata %q", name)
						}
						metadata[name] = content
					}
				case "script":
					scripts++
				}
			}
			for child := node.FirstChild; child != nil; child = child.NextSibling {
				walk(child)
			}
		}
		walk(doc)
		if titles != 1 || scripts != 1 || metadata["injected"] != "" {
			t.Fatalf("SEO HTML structure changed (titles: %d, scripts: %d, metadata: %v)", titles, scripts, metadata)
		}
		return title, metadata
	}

	const siteName = "资源搜索 & 导航"
	const siteDescription = "旧站点配置作为默认描述"
	save(Row{"site_name": siteName, "site_description": siteDescription}, http.StatusOK)
	title, tags := render("/")
	if title != siteName || tags["description"] != siteDescription || tags["keywords"] != "" ||
		tags["starindex:site-name"] != siteName || tags["starindex:seo-title"] != siteName {
		t.Fatalf("website settings fallback not reflected in initial HTML: %q, %v", title, tags)
	}

	values := Row{
		"seo_title":       `中文 & SEO </title><script>alert(1)</script>`,
		"seo_description": `搜索 "群组" & 频道"><meta name="injected" content="forged">`,
		"seo_keywords":    "电报, 资源搜索, Telegram",
	}
	saved := save(values, http.StatusOK)
	for key, value := range values {
		if saved[key] != value {
			t.Fatalf("unexpected saved value for %s: %v", key, saved[key])
		}
	}
	call(session{}, http.MethodPost, settingsPath, values, http.StatusUnauthorized)
	call(reader, http.MethodPost, settingsPath, values, http.StatusForbidden)
	limited := object(decode(call(reader, http.MethodGet, settingsPath, nil, http.StatusOK).Body.String())["data"])
	if limited["seo_description"] != values["seo_description"] || limited["seo_title"] != nil || limited["seo_keywords"] != nil {
		t.Fatalf("admin settings fields ignore RBAC: %v", limited)
	}
	save(Row{"seo_description": "写入途中应回滚", "seo_title": strings.Repeat("字", 121)}, http.StatusUnprocessableEntity)
	for _, key := range []string{"seo_description", "seo_keywords"} {
		save(Row{key: strings.Repeat("字", 301)}, http.StatusUnprocessableEntity)
	}
	title, tags = render("/?search_token=fixture&sort=recent")
	if title != values["seo_title"] || tags["description"] != values["seo_description"] ||
		tags["keywords"] != values["seo_keywords"] || tags["starindex:site-name"] != siteName ||
		tags["starindex:seo-title"] != values["seo_title"] {
		t.Fatalf("saved TDK wasn't reflected in initial HTML: %q, %v", title, tags)
	}
	_, tags = render("/admin/settings")
	if tags["starindex:site-name"] != siteName || tags["starindex:seo-title"] != values["seo_title"] {
		t.Fatalf("settings shell missing metadata for client navigation: %v", tags)
	}

	config := object(decode(call(session{}, http.MethodGet, "/api/public/config", nil, http.StatusOK).Body.String())["data"])
	for key, value := range values {
		if config[key] != value {
			t.Fatalf("public config missing %s: %v", key, config[key])
		}
	}
	save(Row{"seo_title": "", "seo_description": "", "seo_keywords": ""}, http.StatusOK)
	title, tags = render("/")
	if title != siteName || tags["description"] != siteDescription || tags["keywords"] != "" {
		t.Fatalf("clearing TDK did not restore fallbacks: %q, %v", title, tags)
	}
}
