package web_test

import (
	"io/fs"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	webfs "github.com/husmin-fajrin/db-panel/web"
)

// wantCSP is the panel's Content-Security-Policy: nothing by default, and
// each kind of resource the UI loads allowed from the panel itself.
const wantCSP = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; " +
	"font-src 'self'; connect-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; " +
	"form-action 'self'; worker-src 'none'; manifest-src 'self'"

// cspFallback is the fetch directive a directive falls back to when the
// policy does not name it (CSP level 3); the last step is default-src.
var cspFallback = map[string]string{
	"script-src-elem": "script-src",
	"script-src":      "default-src",
	"style-src-elem":  "style-src",
	"style-src":       "default-src",
	"img-src":         "default-src",
	"font-src":        "default-src",
	"connect-src":     "default-src",
	"media-src":       "default-src",
	"object-src":      "default-src",
	"manifest-src":    "default-src",
	"frame-src":       "child-src",
	"child-src":       "default-src",
	"worker-src":      "child-src",
}

type csp map[string][]string

func parseCSP(t *testing.T, v string) csp {
	t.Helper()
	p := csp{}
	for _, d := range strings.Split(v, ";") {
		f := strings.Fields(d)
		if len(f) == 0 {
			continue
		}
		if _, dup := p[f[0]]; dup {
			t.Fatalf("CSP names %s twice: %q", f[0], v)
		}
		p[f[0]] = f[1:]
	}
	return p
}

// sources returns the source list that governs directive, following the
// fallbacks; nil when nothing governs it (no restriction).
func (p csp) sources(directive string) []string {
	for d := directive; d != ""; d = cspFallback[d] {
		if s, ok := p[d]; ok {
			return s
		}
	}
	return nil
}

// allows reports whether directive lets the page load ref: a same-origin
// path under 'self', a data: URL under data:. Anything else (another
// origin, a template value the test cannot see, such as a whole URL from
// an action, an inline resource) is refused.
func (p csp) allows(directive, ref string) bool {
	has := func(s string) bool {
		for _, v := range p.sources(directive) {
			if v == s {
				return true
			}
		}
		return false
	}
	ref = strings.TrimSpace(ref)
	switch {
	case strings.HasPrefix(ref, "data:"):
		return has("data:")
	case len(ref) > 1 && ref[0] == '/' && ref[1] != '/' && ref[1] != action:
		// A template value after a literal "/x" stays on the panel.
		return has("'self'")
	case ref == "/":
		return has("'self'")
	}
	return false
}

// action stands for a Go template action ({{...}}) in a scanned template,
// so the quotes inside an action do not end an attribute value and its
// words are not read as attribute names.
const action = '\x00'

var (
	reAction   = regexp.MustCompile(`(?s)\{\{.*?\}\}`)
	reTag      = regexp.MustCompile(`(?s)<([a-zA-Z][a-zA-Z0-9-]*)(\s(?:[^>"']|"[^"]*"|'[^']*')*)?/?>`)
	reAttr     = regexp.MustCompile(`([:@a-zA-Z_][-a-zA-Z0-9_:.@]*)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>]+)))?`)
	reComment  = regexp.MustCompile(`(?s)\{\{/\*.*?\*/\}\}|<!--.*?-->`)
	reCSSURL   = regexp.MustCompile(`url\(\s*(?:"([^"]*)"|'([^']*)'|([^)"']*))\s*\)`)
	reFontFace = regexp.MustCompile(`@font-face\s*\{[^}]*\}`)
	reImport   = regexp.MustCompile(`@import\s+(?:url\()?\s*["']?([^"')\s;]+)`)
	reConnect  = regexp.MustCompile(`\b(fetch|new\s+EventSource|new\s+WebSocket|sendBeacon)\s*\(\s*([^,)]*)`)
)

// tagAttrs parses the attributes of one tag (Go template actions in the
// tag are kept as text).
func tagAttrs(s string) map[string]string {
	attrs := map[string]string{}
	for _, m := range reAttr.FindAllStringSubmatch(s, -1) {
		attrs[strings.ToLower(m[1])] = m[2] + m[3] + m[4]
	}
	return attrs
}

// TestCSPCoversEveryResourceType reads every template, the static CSS and
// the static JS, and checks that each kind of resource they load has a
// directive in the panel's policy that allows it, while everything else
// falls to default-src 'none'. A template, stylesheet or script that adds
// a new kind of resource (an inline style or script, an event handler
// attribute, a frame, a worker, a font from data:, a form posting
// elsewhere) fails here before it fails in a browser.
func TestCSPCoversEveryResourceType(t *testing.T) {
	e := newEnv(t)
	rec := e.do("GET", "/login", nil, nil)
	wantCode(t, rec, http.StatusOK)
	got := rec.Header().Get("Content-Security-Policy")
	if got != wantCSP {
		t.Fatalf("CSP = %q, want %q", got, wantCSP)
	}
	p := parseCSP(t, got)
	if s := p["default-src"]; len(s) != 1 || s[0] != "'none'" {
		t.Fatalf("default-src = %q, want 'none'", s)
	}
	for _, d := range []string{"script-src", "style-src"} {
		for _, s := range p.sources(d) {
			if s == "'unsafe-inline'" || s == "'unsafe-eval'" || s == "data:" || s == "*" {
				t.Errorf("%s allows %s", d, s)
			}
		}
	}
	check := func(where, kind, directive, ref string) {
		t.Helper()
		if !p.allows(directive, ref) {
			t.Errorf("%s: %s %q is not allowed by %s %q", where, kind, ref, directive, p.sources(directive))
		}
	}
	refuse := func(where, what string) {
		t.Helper()
		t.Errorf("%s: %s: the policy has no 'unsafe-inline' and must keep none", where, what)
	}
	seen := map[string]int{}

	// Templates.
	tmpls, err := fs.Glob(webfs.FS, "templates/*.html")
	if err != nil || len(tmpls) == 0 {
		t.Fatalf("templates: %v %v", tmpls, err)
	}
	for _, name := range tmpls {
		b, err := fs.ReadFile(webfs.FS, name)
		if err != nil {
			t.Fatal(err)
		}
		src := reComment.ReplaceAllString(string(b), "")
		src = reAction.ReplaceAllString(src, string(action))
		for _, m := range reTag.FindAllStringSubmatch(src, -1) {
			tag := strings.ToLower(m[1])
			a := tagAttrs(m[2])
			where := name + ": <" + tag + ">"
			for k, v := range a {
				switch {
				case strings.HasPrefix(k, "on"):
					refuse(where, "event handler attribute "+k)
				case k == "style" || k == ":style" || k == "x-bind:style":
					// Alpine sets a bound style with setAttribute, which
					// style-src blocks like a written one.
					refuse(where, "style attribute "+k)
				case k == "x-html":
					refuse(where, "x-html (inserted markup escapes this check)")
				case strings.HasPrefix(strings.TrimSpace(strings.ToLower(v)), "javascript:"):
					refuse(where, "javascript: URL in "+k)
				case k == "data-url":
					seen["connect"]++
					check(where, "fragment fetch", "connect-src", v)
				case k == "srcset" || k == "poster" || k == "background" || k == "formaction":
					t.Errorf("%s: attribute %s loads a resource this test does not classify", where, k)
				}
			}
			switch tag {
			case "script":
				if s, ok := a["src"]; ok {
					seen["script"]++
					check(where, "script", "script-src-elem", s)
				} else if ty := a["type"]; ty != "application/json" {
					refuse(where, "inline script")
				}
			case "style":
				refuse(where, "inline <style>")
			case "link":
				rel, href := strings.ToLower(a["rel"]), a["href"]
				switch {
				case rel == "stylesheet":
					seen["style"]++
					check(where, "stylesheet", "style-src-elem", href)
				case rel == "preload" && a["as"] == "font":
					seen["font"]++
					check(where, "preloaded font", "font-src", href)
				case rel == "preload" && a["as"] == "script":
					check(where, "preloaded script", "script-src-elem", href)
				case rel == "preload" && a["as"] == "style":
					check(where, "preloaded style", "style-src-elem", href)
				case rel == "icon" || rel == "shortcut icon" || rel == "apple-touch-icon":
					check(where, "icon", "img-src", href)
				case rel == "manifest":
					seen["manifest"]++
					check(where, "manifest", "manifest-src", href)
				default:
					t.Errorf("%s: <link rel=%q> is a kind of resource this test does not classify", where, rel)
				}
			case "img":
				seen["img"]++
				check(where, "image", "img-src", a["src"])
			case "input":
				if strings.ToLower(a["type"]) == "image" {
					check(where, "image input", "img-src", a["src"])
				}
			case "image", "use", "feimage":
				href := a["href"] + a["xlink:href"]
				if !strings.HasPrefix(href, "#") {
					check(where, "SVG image", "img-src", href)
				}
			case "iframe", "frame":
				check(where, "frame", "frame-src", a["src"])
			case "object", "embed", "applet":
				check(where, tag, "object-src", a["src"]+a["data"])
			case "audio", "video", "source", "track":
				check(where, tag, "media-src", a["src"])
			case "base":
				t.Errorf("%s: <base> (base-uri 'none')", where)
			case "meta":
				if strings.EqualFold(a["http-equiv"], "refresh") || strings.EqualFold(a["http-equiv"], "content-security-policy") {
					t.Errorf("%s: <meta http-equiv=%q>", where, a["http-equiv"])
				}
			case "form":
				seen["form"]++
				if act, ok := a["action"]; ok {
					check(where, "form action", "form-action", act)
				}
				// No action posts to the page itself.
			}
		}
	}

	// Static CSS and JS, also below static/ (vendor).
	err = fs.WalkDir(webfs.FS, "static", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(webfs.FS, path)
		if err != nil {
			return err
		}
		src := string(b)
		switch {
		case strings.HasSuffix(path, ".css"):
			cssURL := func(m []string) string { return m[1] + m[2] + m[3] }
			fonts := map[string]bool{}
			for _, ff := range reFontFace.FindAllString(src, -1) {
				for _, m := range reCSSURL.FindAllStringSubmatch(ff, -1) {
					seen["font"]++
					fonts[cssURL(m)] = true
					check(path+": @font-face", "font", "font-src", cssURL(m))
				}
			}
			for _, m := range reImport.FindAllStringSubmatch(src, -1) {
				seen["style"]++
				check(path+": @import", "stylesheet", "style-src-elem", m[1])
			}
			for _, m := range reCSSURL.FindAllStringSubmatch(reFontFace.ReplaceAllString(src, ""), -1) {
				// Outside @font-face a url() is an image: a background,
				// a mask, a list marker.
				seen["css-img"]++
				check(path, "CSS image", "img-src", cssURL(m))
			}
		case strings.HasSuffix(path, ".js"):
			vendor := strings.HasPrefix(path, "static/vendor/")
			for _, bad := range []string{"eval(", "new Function", "Worker(", "serviceWorker", "importScripts",
				"import(", "WebSocket", "sendBeacon", "XMLHttpRequest", "new Image", "FontFace", ".src="} {
				if strings.Contains(src, bad) {
					t.Errorf("%s uses %s, which the policy refuses or this test does not classify", path, bad)
				}
			}
			for _, el := range regexp.MustCompile(`createElement\(\s*["'](\w+)["']`).FindAllStringSubmatch(src, -1) {
				switch strings.ToLower(el[1]) {
				case "script", "style", "link", "img", "iframe", "frame", "object", "embed", "audio", "video",
					"source", "base", "meta", "form":
					t.Errorf("%s creates <%s>, a resource this test does not classify", path, el[1])
				}
			}
			if !vendor && regexp.MustCompile(`setAttribute\(\s*["']style["']|\.cssText|insertAdjacentHTML`).MatchString(src) {
				t.Errorf("%s sets a style attribute or inserts markup the template check does not see", path)
			}
			for _, m := range reConnect.FindAllStringSubmatch(src, -1) {
				seen["connect"]++
				arg := strings.TrimSpace(m[2])
				switch {
				case strings.HasPrefix(arg, `"`) || strings.HasPrefix(arg, "'") || strings.HasPrefix(arg, "`"):
					check(path, m[1], "connect-src", strings.Trim(arg, "\"'`"))
				case regexp.MustCompile(`^[A-Za-z_$][\w$]*$`).MatchString(arg):
					// A variable: app.js builds it from a same-origin
					// path (data-url, checked above, or a literal path).
					check(path, m[1]+" ("+arg+")", "connect-src", "/")
				default:
					t.Errorf("%s: %s(%s): a target this test does not classify", path, m[1], arg)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// The scan must find what the UI is known to use, so a broken pattern
	// does not pass by finding nothing.
	for _, k := range []string{"script", "style", "font", "img", "css-img", "connect", "form"} {
		if seen[k] == 0 {
			t.Errorf("found no resource of kind %s: the scan is broken", k)
		}
	}
	// Whatever is not named falls to default-src 'none'.
	for _, d := range []string{"frame-src", "media-src", "child-src"} {
		if p.allows(d, "/static/x") || p.allows(d, "data:x") {
			t.Errorf("%s allows the panel's own resources; want default-src 'none'", d)
		}
	}
}

// TestClearSiteDataOnlyOnLogout: the logout answer tells the browser to
// drop its cache of the logged-in pages; no other answer clears anything.
func TestClearSiteDataOnlyOnLogout(t *testing.T) {
	e := newEnv(t)
	c := e.cookie()
	rec := e.do("POST", "/logout", nil, c)
	wantCode(t, rec, http.StatusSeeOther)
	if got := rec.Header().Values("Clear-Site-Data"); len(got) != 1 || got[0] != `"cache"` {
		t.Errorf("logout: Clear-Site-Data = %q, want [\"cache\"]", got)
	}
	c = e.cookie()
	others := map[string]*http.Cookie{
		"GET /login":               nil,
		"GET /":                    c,
		"GET /servers":             c,
		"GET /sertifikat":          nil,
		"GET /static/app.css":      nil,
		"GET /logout":              c,
		"POST /servers/1/snooze":   c,
		"GET /alerts/count":        c,
		"GET /panduan":             c,
		"GET /static/nope.css":     nil,
		"GET /servers (no cookie)": nil,
	}
	for what, ck := range others {
		method, path, _ := strings.Cut(strings.TrimSuffix(what, " (no cookie)"), " ")
		var form url.Values
		if method == "POST" {
			form = url.Values{"hours": {"1"}}
		}
		rec := e.do(method, path, form, ck)
		if got := rec.Header().Values("Clear-Site-Data"); len(got) != 0 {
			t.Errorf("%s (%d): Clear-Site-Data = %q, want none", what, rec.Code, got)
		}
	}
	// A login answer does not clear either.
	rec = e.do("POST", "/login", url.Values{"username": {"admin"}, "password": {testPassword}}, nil)
	if got := rec.Header().Values("Clear-Site-Data"); len(got) != 0 {
		t.Errorf("POST /login (%d): Clear-Site-Data = %q, want none", rec.Code, got)
	}
}

// TestPublicPagesHideVersion: the pages shown without login (the login
// form, its error answers, the certificate page) do not name the panel's
// version; the pages behind the login still show it in the sidebar.
func TestPublicPagesHideVersion(t *testing.T) {
	e := newEnv(t)
	const version = "v-test"
	public := map[string]struct {
		method string
		path   string
		form   url.Values
		code   int
	}{
		"login form":      {"GET", "/login", nil, http.StatusOK},
		"wrong password":  {"POST", "/login", url.Values{"username": {"admin"}, "password": {"salah"}}, http.StatusOK},
		"name too long":   {"POST", "/login", url.Values{"username": {strings.Repeat("a", 300)}, "password": {"x"}}, http.StatusBadRequest},
		"certificate":     {"GET", "/sertifikat", nil, http.StatusOK},
		"login with next": {"GET", "/login?next=%2Fservers", nil, http.StatusOK},
	}
	for what, r := range public {
		rec := e.do(r.method, r.path, r.form, nil)
		if rec.Code != r.code {
			t.Errorf("%s: status %d, want %d", what, rec.Code, r.code)
		}
		if body := rec.Body.String(); strings.Contains(body, version) {
			i := strings.Index(body, version)
			t.Errorf("%s: page names the version: ...%s...", what, body[max(0, i-80):i+len(version)])
		}
	}
	c := e.cookie()
	for _, path := range []string{"/", "/servers", "/panduan"} {
		rec := e.do("GET", path, nil, c)
		wantCode(t, rec, http.StatusOK)
		wantBody(t, rec, `panel <span class="mono whitespace-nowrap">`+version+`</span>`)
	}
}
