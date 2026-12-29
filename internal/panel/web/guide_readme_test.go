package web_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"html"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
)

// guideTable is the guide page's fourteen guides, in order: their <h2> title
// (### in the README) and their anchor.
var guideTable = []struct{ id, title string }{
	{"promote-darurat", "Promote darurat"},
	{"bangun-ulang-master-lama", "Bangun ulang master lama"},
	{"jadwal-cadangan", "Memindahkan jadwal cadangan sesudah promote"},
	{"perpanjang-sertifikat", "Memperpanjang sertifikat"},
	{"lepas-kunci-dengan-tangan", "Melepas kunci master lama dengan tangan"},
	{"master-terkunci-tanpa-promote", "Master terkunci padahal tidak ada promote"},
	{"pakai-lagi-server-dikarantina", "Memakai lagi server yang dihapus saat masih dikarantina"},
	{"baris-merah", "Memperbaiki baris merah"},
	{"replika-di-luar-panel", "Replika yang tersambung di luar alur panel"},
	{"bekas-replika-mandiri", "Memakai bekas replika sebagai server mandiri"},
	{"pemasangan-agent-berhenti", "Pemasangan agent berhenti"},
	{"replika-ditahan", "Replika yang ditahan sesudah promote batal"},
	{"alamat-replika-berubah", "Alamat replika berubah"},
	{"versi-mysql", "Versi MySQL yang belum diuji"},
}

// guideB4 is B4 (spec 5.11), the condition of the guide
// "Memakai bekas replika sebagai server mandiri", written above its SQL.
const guideB4 = "Buka hanya bila server ini akan dipakai aplikasi sebagai server mandiri dan master lamanya tidak lagi " +
	"dipakai aplikasi mana pun. Bila master sedang tumbang dan replika ini harus menggantikannya, jangan lewat jalan " +
	"ini: pakai Promote darurat, yang juga mengkarantina master lama."

// readmeB1 is B1 (spec 5.11) as reworded by the text pass (TX14): what
// Ulangi and Setujui judge again. The README has it in three places, the
// guide page once (with <strong> for the bold marks).
const readmeB1 = "**Ulangi dari tahap ini** pada promote terencana yang gagal sebelum perintah promote dikirim ke kandidat " +
	"membaca lagi daftar **Prasyarat** dan meminta kata sandi panel setiap kali, seperti saat memulainya; bila master " +
	"masih terkunci oleh promote itu, tekan **Buka kunci promote** dulu. **Ulangi dari tahap ini** dan **Setujui** " +
	"pada pekerjaan yang langkah sisanya tidak membuang data (misalnya Buat replika sesudah salinannya jadi, atau " +
	"promote yang perintahnya sudah dikirim ke kandidat) tidak menilai lagi daftar itu. \"Langkah sisanya\" berarti " +
	"langkah yang belum dijalankan pekerjaan itu."

// readmeB5 is B5 (spec 5.11): the scheduled-event check, single quotes
// inside, so it also works under ANSI_QUOTES.
const readmeB5 = `mysql -e "SELECT EVENT_SCHEMA, EVENT_NAME FROM information_schema.EVENTS WHERE STATUS='ENABLED';"`

const (
	guideTemplatePath = "../../../web/templates/panduan.html"
	readmePath        = "../../../README.md"
	gateSourcePath    = "../orchestrator/gate.go"
	gateFormerPath    = "../orchestrator/gate_former_replica.go"
	alertsSourcePath  = "../monitor/alerts.go"
	protoPhrasesPath  = "../../proto/accounts.go"
)

var (
	guideH2Re  = regexp.MustCompile(`<h2[^>]*\bid="([^"]*)"[^>]*>([^<]*)</h2>`)
	guideH3Re  = regexp.MustCompile(`<h3[^>]*>([^<]*)</h3>`)
	guidePreRe = regexp.MustCompile(`(?s)<pre class="perintah">(.*?)</pre>`)
	anyTagRe   = regexp.MustCompile(`<[^>]*>`)
	spacesRe   = regexp.MustCompile(`\s+`)
	formatRe   = regexp.MustCompile(`%[sd]`)
)

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// guideSection is one guide: its title, anchor (page only) and body.
type guideSection struct{ id, title, body string }

// pageGuides splits the guide page (rendered or its template) at its
// <h2 id> headings.
func pageGuides(page string) []guideSection {
	var out []guideSection
	ms := guideH2Re.FindAllStringSubmatchIndex(page, -1)
	for i, m := range ms {
		end := len(page)
		if i+1 < len(ms) {
			end = ms[i+1][0]
		}
		out = append(out, guideSection{id: page[m[2]:m[3]], title: page[m[4]:m[5]], body: page[m[1]:end]})
	}
	return out
}

// readmeGuides is the README's "## Panduan" section split at its ###
// headings.
func readmeGuides(t *testing.T, readme string) []guideSection {
	t.Helper()
	i := strings.Index(readme, "\n## Panduan\n")
	if i < 0 {
		t.Fatal("README has no \"## Panduan\" section")
	}
	sec := readme[i+1:]
	if j := strings.Index(sec[1:], "\n## "); j >= 0 {
		sec = sec[:j+2]
	}
	if !strings.Contains(readme[i:], "\n## Catatan audit\n") || strings.Index(readme, "\n## Catatan audit\n") < i {
		t.Error("\"## Panduan\" is not before \"## Catatan audit\"")
	}
	var out []guideSection
	var cur *guideSection
	for _, line := range strings.Split(sec, "\n") {
		if title, ok := strings.CutPrefix(line, "### "); ok {
			out = append(out, guideSection{title: strings.TrimSpace(title)})
			cur = &out[len(out)-1]
			continue
		}
		if cur != nil {
			cur.body += line + "\n"
		}
	}
	return out
}

// pageCommands is the text of each <pre class="perintah"> of body.
func pageCommands(body string) []string {
	var out []string
	for _, m := range guidePreRe.FindAllStringSubmatch(body, -1) {
		out = append(out, strings.Trim(html.UnescapeString(m[1]), "\n"))
	}
	return out
}

// readmeCommands is the text of each fenced block of body.
func readmeCommands(body string) []string {
	var out []string
	var block []string
	in := false
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case !in && strings.HasPrefix(trimmed, "```"):
			in, block = true, nil
		case in && trimmed == "```":
			in = false
			out = append(out, strings.Join(block, "\n"))
		case in:
			// Blocks inside a list item are indented by the item's width.
			block = append(block, line)
		}
	}
	return dedent(out)
}

// dedent removes from each block the indentation its first line has.
func dedent(blocks []string) []string {
	for i, b := range blocks {
		lines := strings.Split(b, "\n")
		ind := len(lines[0]) - len(strings.TrimLeft(lines[0], " "))
		for j, l := range lines {
			if len(l) >= ind && strings.TrimSpace(l[:ind]) == "" {
				lines[j] = l[ind:]
			}
		}
		blocks[i] = strings.Join(lines, "\n")
	}
	return blocks
}

// plainText is s without tags, unescaped, its white space folded.
func plainText(s string) string {
	return spacesRe.ReplaceAllString(html.UnescapeString(anyTagRe.ReplaceAllString(s, " ")), " ")
}

func TestGuidePageNeedsLogin(t *testing.T) {
	e := newEnv(t)
	rec := e.do("GET", "/panduan", nil, nil)
	wantCode(t, rec, http.StatusSeeOther)
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/login") {
		t.Errorf("Location = %q, want the login page", loc)
	}
	if strings.Contains(rec.Body.String(), "Promote darurat") {
		t.Error("the guide shows without login")
	}
}

func TestGuidePageHasTenGuides(t *testing.T) {
	e := newEnv(t)
	if _, err := e.st.CreateServer("db-rahasia-9"); err != nil {
		t.Fatal(err)
	}
	rec := e.do("GET", "/panduan", nil, e.cookie())
	wantCode(t, rec, http.StatusOK)
	body := rec.Body.String()
	main := between(body, "<main", "</main>")
	if n := strings.Count(main, "<h2"); n != len(guideTable) {
		t.Errorf("page has %d <h2>, want %d", n, len(guideTable))
	}
	got := pageGuides(main)
	if len(got) != len(guideTable) {
		t.Fatalf("guides = %d, want %d:\n%s", len(got), len(guideTable), main)
	}
	for i, g := range guideTable {
		if got[i].id != g.id || got[i].title != g.title {
			t.Errorf("guide %d = %q #%s, want %q #%s", i+1, got[i].title, got[i].id, g.title, g.id)
		}
	}
	// The table of contents above the first guide links every guide.
	toc := main[:strings.Index(main, "<h2")]
	for _, g := range guideTable {
		if !strings.Contains(toc, `href="#`+g.id+`"`) || !strings.Contains(toc, ">"+g.title+"<") {
			t.Errorf("table of contents lacks %q (#%s)", g.title, g.id)
		}
	}
	// Static text: nothing of the installation, no inline script.
	for _, no := range []string{"db-rahasia-9", "<script>", " onclick="} {
		if strings.Contains(main, no) {
			t.Errorf("guide page shows %q", no)
		}
	}
}

// TestGuideMatchesREADME: the README's "## Panduan" has the page's fourteen
// guides, in the same order, and each guide the same commands in the same
// order.
func TestGuideMatchesREADME(t *testing.T) {
	page := pageGuides(readFile(t, guideTemplatePath))
	readme := readmeGuides(t, readFile(t, readmePath))
	if len(page) != len(guideTable) || len(readme) != len(guideTable) {
		t.Fatalf("guides: page %d, README %d, want %d", len(page), len(readme), len(guideTable))
	}
	for i, g := range guideTable {
		if page[i].title != g.title || page[i].id != g.id {
			t.Errorf("page guide %d = %q #%s, want %q #%s", i+1, page[i].title, page[i].id, g.title, g.id)
		}
		if readme[i].title != g.title {
			t.Errorf("README guide %d = %q, want %q", i+1, readme[i].title, g.title)
		}
		pc, rc := pageCommands(page[i].body), readmeCommands(readme[i].body)
		if len(pc) != len(rc) {
			t.Errorf("%s: page has %d commands, README %d:\npage %q\nREADME %q", g.title, len(pc), len(rc), pc, rc)
			continue
		}
		for j := range pc {
			if pc[j] != rc[j] {
				t.Errorf("%s: command %d differs:\npage   %q\nREADME %q", g.title, j+1, pc[j], rc[j])
			}
		}
	}
	// The text around the commands too: each guide reads the same on both
	// sides once tags and Markdown are gone, so a condition written above a
	// command cannot drift.
	for i, g := range guideTable {
		if pp, rp := pageProse(page[i].body), readmeProse(readme[i].body); pp != rp {
			a, b := firstDiff(pp, rp)
			t.Errorf("%s: text differs:\npage   …%s…\nREADME …%s…", g.title, a, b)
		}
	}
	// Every command block of the page is a perintah block (none is missed
	// by the comparison).
	all := readFile(t, guideTemplatePath)
	if n, m := strings.Count(all, "<pre"), strings.Count(all, `<pre class="perintah">`); n != m {
		t.Errorf("page has %d <pre>, of them %d perintah blocks", n, m)
	}
}

var (
	inlineTagRe  = regexp.MustCompile(`</?(a|strong|code)\b[^>]*>`)
	listMarkRe   = regexp.MustCompile(`(?m)^[ \t]*(\d+\.|-)[ \t]`)
	fenceRe      = regexp.MustCompile("(?m)^[ \t]*```[a-z]*[ \t]*$")
	subHeadingRe = regexp.MustCompile(`(?m)^#{4,6} `)
	mdLinkRe     = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	detailsRe    = regexp.MustCompile(`</?(details|summary)\b[^>]*>`)
	actionRe     = regexp.MustCompile(`\{\{.*?\}\}`)
)

// pageProse is the text of a guide on the page: inline tags dropped, other
// tags a space, entities unescaped, white space folded.
func pageProse(body string) string {
	s := inlineTagRe.ReplaceAllString(actionRe.ReplaceAllString(body, ""), "")
	s = anyTagRe.ReplaceAllString(s, " ")
	return strings.TrimSpace(spacesRe.ReplaceAllString(html.UnescapeString(s), " "))
}

// readmeProse is the text of a guide in the README: list markers, fences,
// sub-heading marks, link targets, <details> tags, bold and code marks
// dropped, white space folded.
func readmeProse(body string) string {
	s := fenceRe.ReplaceAllString(body, " ")
	s = detailsRe.ReplaceAllString(mdLinkRe.ReplaceAllString(s, "$1"), " ")
	s = listMarkRe.ReplaceAllString(s, " ")
	s = subHeadingRe.ReplaceAllString(s, " ")
	s = strings.NewReplacer("**", "", "`", "").Replace(s)
	return strings.TrimSpace(spacesRe.ReplaceAllString(s, " "))
}

// firstDiff is a and b around the first byte where they differ.
func firstDiff(a, b string) (string, string) {
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	from := max(0, i-40)
	return a[from:min(len(a), i+40)], b[from:min(len(b), i+40)]
}

// goConsts is the string constants of the Go file at path, by name, and
// their names in the order they are declared.
func goConsts(t *testing.T, path string) (map[string]string, []string) {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	vals := map[string]string{}
	var order []string
	var eval func(ast.Expr) (string, bool)
	eval = func(x ast.Expr) (string, bool) {
		switch x := x.(type) {
		case *ast.BasicLit:
			if x.Kind != token.STRING {
				return "", false
			}
			s, err := strconv.Unquote(x.Value)
			return s, err == nil
		case *ast.BinaryExpr:
			a, ok1 := eval(x.X)
			b, ok2 := eval(x.Y)
			return a + b, ok1 && ok2 && x.Op == token.ADD
		case *ast.ParenExpr:
			return eval(x.X)
		case *ast.Ident:
			v, ok := vals[x.Name]
			return v, ok
		case *ast.SelectorExpr:
			// proto.Phrase…: a phrase both sides use.
			if pkg, ok := x.X.(*ast.Ident); ok && pkg.Name == "proto" && !strings.HasSuffix(path, protoPhrasesPath) {
				phrases, _ := goConsts(t, protoPhrasesPath)
				v, ok := phrases[x.Sel.Name]
				return v, ok
			}
			if x.Sel.Name == "CandidateNotMaster" {
				orch, _ := goConsts(t, "../orchestrator/promote_unlock.go")
				v, ok := orch[x.Sel.Name]
				return v, ok
			}
			return "", false
		case *ast.CallExpr:
			// errors.New("text"): a text kept in an error variable.
			if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "New" && len(x.Args) == 1 {
				return eval(x.Args[0])
			}
		}
		return "", false
	}
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || (gd.Tok != token.CONST && gd.Tok != token.VAR) {
			continue
		}
		for _, spec := range gd.Specs {
			vs := spec.(*ast.ValueSpec)
			for i, name := range vs.Names {
				if i < len(vs.Values) {
					if s, ok := eval(vs.Values[i]); ok {
						vals[name.Name] = s
						order = append(order, name.Name)
					}
				}
			}
		}
	}
	return vals, order
}

// gateRowTexts is the string constants of gate.go (consts, from goConsts)
// that reach a gate row's Detail or Fix, by name, found by where they flow
// rather than by their names: a constant assigned to .Detail or .Fix, or
// set as Detail, Fix or a verdict's text in a composite literal; the format
// of a fmt.Sprintf there; a local variable assigned to one; and an argument
// of a gate.go function at a parameter that flows to one (red's format,
// combine's and perServer's fix, markRow's detail and fix), repeated until
// nothing more is found.
func gateRowTexts(t *testing.T, consts map[string]string) map[string]string {
	t.Helper()
	funcs := map[string]*ast.FuncDecl{}
	for _, path := range []string{gateSourcePath, gateFormerPath} {
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
				funcs[fd.Name.Name] = fd
			}
		}
	}
	callee := func(c *ast.CallExpr) string {
		switch fn := c.Fun.(type) {
		case *ast.Ident:
			return fn.Name
		case *ast.SelectorExpr:
			return fn.Sel.Name
		}
		return ""
	}
	// textIdents is the identifiers whose value is the text of x: through
	// parentheses, string concatenation and fmt.Sprintf's format; other
	// calls are values, not texts (their text parameters are sinks of
	// their own).
	var textIdents func(x ast.Expr) []*ast.Ident
	textIdents = func(x ast.Expr) []*ast.Ident {
		switch x := x.(type) {
		case *ast.Ident:
			return []*ast.Ident{x}
		case *ast.ParenExpr:
			return textIdents(x.X)
		case *ast.BinaryExpr:
			return append(textIdents(x.X), textIdents(x.Y)...)
		case *ast.CallExpr:
			if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Sprintf" && len(x.Args) > 0 {
				return textIdents(x.Args[0])
			}
		}
		return nil
	}
	textParams := map[string]map[int]bool{} // function name -> parameter index
	found := map[string]string{}
	for changed := true; changed; {
		changed = false
		for name, fd := range funcs {
			params := map[string]int{}
			for _, field := range fd.Type.Params.List {
				for _, n := range field.Names {
					params[n.Name] = len(params)
				}
			}
			locals := map[string][]ast.Expr{}
			var sinks []ast.Expr
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.AssignStmt:
					if len(n.Lhs) != len(n.Rhs) {
						break
					}
					for i, l := range n.Lhs {
						switch l := l.(type) {
						case *ast.Ident:
							locals[l.Name] = append(locals[l.Name], n.Rhs[i])
						case *ast.SelectorExpr:
							if l.Sel.Name == "Detail" || l.Sel.Name == "Fix" {
								sinks = append(sinks, n.Rhs[i])
							}
						}
					}
				case *ast.KeyValueExpr:
					if k, ok := n.Key.(*ast.Ident); ok && (k.Name == "Detail" || k.Name == "Fix" || k.Name == "text") {
						sinks = append(sinks, n.Value)
					}
				case *ast.CallExpr:
					for i, arg := range n.Args {
						if textParams[callee(n)][i] {
							sinks = append(sinks, arg)
						}
					}
				}
				return true
			})
			seen := map[string]bool{}
			var resolve func(id *ast.Ident)
			resolve = func(id *ast.Ident) {
				if seen[id.Name] {
					return
				}
				seen[id.Name] = true
				if i, ok := params[id.Name]; ok {
					if textParams[name] == nil {
						textParams[name] = map[int]bool{}
					}
					if !textParams[name][i] {
						textParams[name][i], changed = true, true
					}
					return
				}
				if rhs, ok := locals[id.Name]; ok {
					for _, x := range rhs {
						for _, id := range textIdents(x) {
							resolve(id)
						}
					}
					return
				}
				if v, ok := consts[id.Name]; ok {
					if _, had := found[id.Name]; !had {
						found[id.Name], changed = v, true
					}
				}
			}
			for _, x := range sinks {
				for _, id := range textIdents(x) {
					resolve(id)
				}
			}
		}
	}
	return found
}

// textFragments is the literal parts of a format text: what a guide quoting
// it with placeholders for its values must hold.
func textFragments(format string) []string {
	var out []string
	for _, p := range formatRe.Split(strings.ReplaceAll(format, "%%", "%"), -1) {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// TestGuideRedRowsMatchGate: "Memperbaiki baris merah" has one
// sub-section per precondition row, titled with the row's label
// (TestGuideCoversAllGateTexts checks the texts it quotes).
func TestGuideRedRowsMatchGate(t *testing.T) {
	gate, order := gateConsts(t)
	var labels []string
	for _, name := range order {
		if strings.HasPrefix(name, "label") {
			labels = append(labels, gate[name])
		}
	}
	if len(labels) != 14 {
		t.Fatalf("gate.go: %d labels; the parse missed some", len(labels))
	}
	page, readme := redRowsGuide(t)
	var pageH3, readmeH4 []string
	for _, m := range guideH3Re.FindAllStringSubmatch(page.body, -1) {
		pageH3 = append(pageH3, html.UnescapeString(m[1]))
	}
	for _, line := range strings.Split(readme.body, "\n") {
		if h, ok := strings.CutPrefix(line, "#### "); ok {
			readmeH4 = append(readmeH4, strings.TrimSpace(h))
		}
	}
	if strings.Join(pageH3, "|") != strings.Join(labels, "|") {
		t.Errorf("page sub-sections = %q, want the rows' labels %q", pageH3, labels)
	}
	if strings.Join(readmeH4, "|") != strings.Join(labels, "|") {
		t.Errorf("README sub-sections = %q, want the rows' labels %q", readmeH4, labels)
	}
}

// gateConsts is the string constants of the gate's two files, gate.go's
// first (the order the rows' labels are listed in).
func gateConsts(t *testing.T) (map[string]string, []string) {
	t.Helper()
	vals, order := goConsts(t, gateSourcePath)
	more, moreOrder := goConsts(t, gateFormerPath)
	for _, name := range moreOrder {
		if _, dup := vals[name]; dup {
			t.Fatalf("%s is declared in both gate files", name)
		}
		vals[name] = more[name]
		order = append(order, name)
	}
	return vals, order
}

// redRowsGuide is "Memperbaiki baris merah" on the guide page and in the
// README.
func redRowsGuide(t *testing.T) (page, readme guideSection) {
	t.Helper()
	for _, g := range pageGuides(readFile(t, guideTemplatePath)) {
		if g.id == "baris-merah" {
			page = g
		}
	}
	for _, g := range readmeGuides(t, readFile(t, readmePath)) {
		if g.title == "Memperbaiki baris merah" {
			readme = g
		}
	}
	return page, readme
}

// gateConstsNotRows are the string constants of gate.go named text… that
// reach no row's Detail or Fix (textG0 names the red rows in GateError).
var gateConstsNotRows = map[string]bool{"textG0": true}

// TestGuideCoversAllGateTexts: "Memperbaiki baris merah" on the guide page
// and in the README quotes every text that reaches a row's Detail or Fix
// (gateRowTexts: found by where the constant flows, whatever its name), and
// the backup row's texts from alerts.go. The search is checked against
// texts known to reach a row only through a parameter (perServer,
// combine, markRow, red) or fmt.Sprintf, and against every constant named
// text…, so a constant it misses fails here rather than going unquoted.
func TestGuideCoversAllGateTexts(t *testing.T) {
	gate, order := gateConsts(t)
	texts := gateRowTexts(t, gate)
	for _, name := range []string{"textG1f", "textG2s", "textG6f", "textG10af", "textG10bf", "textG12a", "textG13f",
		"textG8uf", "textG5c", "textG11w", "textG10s", "textP395", "textP396"} {
		if _, ok := texts[name]; !ok {
			t.Errorf("gateRowTexts misses %s", name)
		}
	}
	for _, name := range order {
		_, found := texts[name]
		switch {
		case gateConstsNotRows[name] && found:
			t.Errorf("%s is listed as no row's text but reaches one", name)
		case strings.HasPrefix(name, "text") && !gateConstsNotRows[name] && !found:
			t.Errorf("gate.go's %s reaches no row's Detail or Fix by gateRowTexts", name)
		}
	}
	alerts, _ := goConsts(t, alertsSourcePath)
	for _, name := range []string{"backupStaleText", "backupEmptyFileText", "backupNoneText", "backupUnreadableText",
		"BackupTruncatedText"} {
		if alerts[name] == "" {
			t.Fatalf("alerts.go has no %s", name)
		}
		texts[name] = alerts[name]
	}

	page, readme := redRowsGuide(t)
	pageText, readmeText := plainText(page.body), spacesRe.ReplaceAllString(readme.body, " ")
	for name, text := range texts {
		for _, frag := range textFragments(text) {
			if !strings.Contains(pageText, frag) {
				t.Errorf("page does not quote %s: lacks %q", name, frag)
			}
			if !strings.Contains(readmeText, frag) {
				t.Errorf("README does not quote %s: lacks %q", name, frag)
			}
		}
	}
}

// redAccount is a gate whose account row is red (G6a, G6f).
func redAccount(orchestrator.GateInput) (orchestrator.GateResult, error) {
	return orchestrator.GateResult{Rows: []orchestrator.GateRow{
		{Key: "agent_version", Label: "Versi agent"},
		{Key: "account", Label: "Akun panel", Status: orchestrator.GateRed, Detail: "Agent di db-calon masuk ke MySQL sebagai root.",
			Fix: "Buat akun MySQL khusus panel lalu hubungkan lagi (Panduan, \"Memperbaiki baris merah\"). Bila akunnya " +
				"sudah diganti di server, klik Segarkan di kartu MySQL halaman server itu."},
	}}, nil
}

const (
	linkPromote = `<a class="link" href="/panduan#promote-darurat">Panduan: Promote darurat</a>`
	linkRebuild = `<a class="link" href="/panduan#bangun-ulang-master-lama">Panduan: Bangun ulang master lama</a>`
	linkAccount = `<a class="link" href="/panduan#baris-merah">Panduan: Memperbaiki baris merah</a>`
	linkBackup  = `<a class="link" href="/panduan#jadwal-cadangan">Panduan: Memindahkan jadwal cadangan sesudah promote</a>`
	linkFormer  = `Panduan: "<a class="link" href="/panduan#bekas-replika-mandiri">Memakai bekas replika sebagai server mandiri</a>"`
	wantD8      = "Pindahkan jadwal cadangan (backup) ke master baru, lalu isi folder cadangan di halaman servernya."
)

func TestScreensLinkToGuides(t *testing.T) {
	// The emergency promote screen; not the planned one.
	e, f, _ := promoteEnv(t)
	c := e.cookie()
	f.setView(emergencyView())
	rec := e.do("GET", "/masters/1/promote", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, linkPromote)
	f.setView(plannedView())
	rec = e.do("GET", "/masters/1/promote", nil, c)
	wantNoBody(t, rec, "/panduan#promote-darurat")

	// G6f: the red account row, inside its row; not on another row.
	f.setGate(redAccount)
	rec = e.do("GET", "/masters/1/promote", nil, c)
	wantCode(t, rec, http.StatusOK)
	row := between(rec.Body.String(), `data-gate-row="account"`, "</li>")
	if !strings.Contains(row, linkAccount) {
		t.Errorf("red account row has no link to the guide:\n%s", row)
	}
	f.setGate(yellowOnly)
	rec = e.do("GET", "/masters/1/promote", nil, c)
	wantNoBody(t, rec, "/panduan#baris-merah")

	// The rebuild form.
	e2, _ := rebuildEnvF(t)
	rec = e2.do("GET", "/masters/2/replicas/new?bangun-ulang=1", nil, e2.cookie())
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, linkRebuild)

	// The cutover screen: D8 and its link.
	e3, _, _ := promotedEnv(t)
	rec = e3.do("GET", "/masters/2/cutover", nil, e3.cookie())
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, wantD8, linkBackup)

	// The Lepas replika dialog (P7).
	e4, _, _ := controlEnv(t)
	rec = e4.do("GET", "/replicas/2", nil, e4.cookie())
	wantCode(t, rec, http.StatusOK)
	choice := between(rec.Body.String(), `<dialog id="modal-detach"`, "</dialog>")
	if !strings.Contains(choice, linkFormer) {
		t.Errorf("the detach choice has no link to the guide:\n%s", choice)
	}

	// Every anchor is on the guide page.
	rec = e3.do("GET", "/panduan", nil, e3.cookie())
	wantCode(t, rec, http.StatusOK)
	for _, id := range []string{"promote-darurat", "bangun-ulang-master-lama", "baris-merah", "jadwal-cadangan",
		"bekas-replika-mandiri"} {
		wantBody(t, rec, `id="`+id+`"`)
	}
}

// TestReadmeGuideB1 compares B1 whole: three times in the README (the
// "Prasyarat" section, the guide "Memperbaiki baris merah", and
// "Keamanan"), once on the guide page, and no older wording left.
func TestReadmeGuideB1(t *testing.T) {
	readme := spacesRe.ReplaceAllString(readFile(t, readmePath), " ")
	if n := strings.Count(readme, readmeB1); n != 3 {
		t.Errorf("README has B1 %d times, want 3:\n%s", n, readmeB1)
	}
	page := spacesRe.ReplaceAllString(readFile(t, guideTemplatePath), " ")
	page = strings.NewReplacer("<strong>", "**", "</strong>", "**").Replace(page)
	if n := strings.Count(page, readmeB1); n != 1 {
		t.Errorf("guide page has B1 %d times, want 1", n)
	}
	for name, s := range map[string]string{"README": readme, "guide page": page} {
		for _, old := range []string{"gagal sebelum master diganti membaca lagi", "promote yang masternya sudah diganti) tidak menilai"} {
			if strings.Contains(s, old) {
				t.Errorf("%s still has the older B1 wording %q", name, old)
			}
		}
	}
}

// TestReadmeGuideB5 checks the scheduled-event command is B5 everywhere it
// is written: the README's two copies of the manual unlock steps and the
// guide page, and nowhere in the older double-quoted form.
func TestReadmeGuideB5(t *testing.T) {
	readme, page := readFile(t, readmePath), html.UnescapeString(readFile(t, guideTemplatePath))
	if n := strings.Count(readme, readmeB5); n != 2 {
		t.Errorf("README has B5 %d times, want 2", n)
	}
	if n := strings.Count(page, readmeB5); n != 1 {
		t.Errorf("guide page has B5 %d times, want 1", n)
	}
	for name, s := range map[string]string{"README": readme, "guide page": page} {
		if strings.Contains(s, `STATUS="ENABLED"`) {
			t.Errorf("%s still has the double-quoted event check", name)
		}
	}
}

// TestReadmeUpgradeStep5 checks the README carries spec 5.12 upgrade step 5
// exactly, once.
func TestReadmeUpgradeStep5(t *testing.T) {
	const step5 = `Bila baris cadangan sebuah server menjadi merah dengan teks "berada di bawah direktori sistem" (T22b), ` +
		`pilih folder lain di halaman server itu. /usr/local tetap diterima.`
	readme := spacesRe.ReplaceAllString(readFile(t, readmePath), " ")
	if n := strings.Count(readme, step5); n != 1 {
		t.Errorf("README has upgrade step 5 %d times, want 1", n)
	}
}

// TestGuideHeldAlertSentenceIsTrue (review M3): the guide says which
// statuses the held status opens the replica-stopped alert with: Berhenti
// and Berhenti (di luar panel), the ones that open it (monitor.stopped);
// Dihentikan does not, and the guide does not say it does.
func TestGuideHeldAlertSentenceIsTrue(t *testing.T) {
	const good = "seperti Berhenti dan Berhenti (di luar panel)"
	page := pageProse(readFile(t, guideTemplatePath))
	readme := readmeProse(readFile(t, readmePath))
	for name, text := range map[string]string{"panduan.html": page, "README.md": readme} {
		if strings.Contains(text, "seperti Dihentikan") {
			t.Errorf("%s says the held status opens the alert like Dihentikan, which never opens it", name)
		}
		if !strings.Contains(text, "Status ini membuka peringatan replikasi berhenti, "+good) {
			t.Errorf("%s lacks the sentence %q", name, "Status ini membuka peringatan replikasi berhenti, "+good)
		}
	}
}

// quotedTexts lists, by source file and constant, the operator and agent
// texts that the README quotes word for word (the fix wave's and the
// addendum's). Each constant's literal parts (what is left of the text when
// its %s, %d and %v placeholders are cut out) must stand in the README, so a
// reworded text in the code cannot leave an old quote behind.
var quotedTexts = map[string][]string{
	"../monitor/master_data.go": {"textDataIdentity", "textDataBack", "textDataRepair", "textDataRecorded",
		"textDataNotMaster"},
	"../monitor/version.go": {"TextVersionUntested", "TextVersionAccept", "TextVersionUnconfirmed", "TextVersionNotSaved",
		"TextVersionChanged", "TextVersionFork", "TextVersionChangedFork", "TextVersionMarkUnconfirmed"},
	"../../agent/drivers/mysql/install.go": {"textNoRepository", "textAnotherSeries"},
	"../orchestrator/promote_sentbox.go": {"textSentAsk", "textSentNoOp", "textSentBoxUnreadable", "textSentHold", "textSentHoldUnknown",
		"textSentOnlyMaster", "textSentOnlyCand", "textSentBoth", "textSentNoCompare", "textSentCandHolds", "textSentSame",
		"textSentNoCancelHold", "textSentNoCancelUnreadable", "textSentNoCancelPinMaster", "textSentNoCancelLock",
		"textSentNoCancelLockUnknown", "textSentNoCancelOldAgent", "textSentPinQuarantine", "textSentPinOther",
		"textSentCancelConfirm", "textSentContinueConfirm", "textSentContinueConfirmUnreadable", "textSentContinueConfirmHold",
		"textSentContinueConfirmUnknown", "textSentContinueTick", "textSentContinueTickHold", "textSentContinueTickUnknown",
		"textSentNotice", "textSentRefused", "textSentTailOldAgent", "textSentTailUnreadable", "textSentTailAgain",
		"textSentTailAppsOnly", "textSentInvalid", "textSentAsked", "textSentBoxChanged"},
	"../orchestrator/promote_cancelsent.go": {"textCancelLog", "textCancelChanged", "textCancelRefusedTail", "textCancelUnanswered",
		"textCancelOldAgent", "textCancelRefusedAfter", "textRelockRefused"},
	"../orchestrator/promote_decide.go": {"textBoxLead", "textBoxHasAll", "textBoxHasNotAll", "textOpenConfirm", "textOpenTick",
		"textOpenedLog", "textContinueConfirm", "textContinuedLog", "textContinueSkipped", "textUndoOwn", "textBoxOldAgent",
		"textOpenRefusedTail", "textBoxGone", "textCountChanged", "textCountGone", "textBoxUnknownPointer", "textBoxPointer"},
	"../orchestrator/promote_unlock.go": {"textUnlockPromoteRunning", "textLoadLockStandsSent", "textPlannedLockStandsSent"},
	"../orchestrator/gate.go": {"textG10a", "textG2a",
		"textG4g", "textG4f", "textG4gBusy", "textG4gHeld", "textG4gSource"},
	"../orchestrator/promote_candidate.go": {"msgCandidateLoad", "msgCandidateLoadSuperseded"},
	"../orchestrator/promote_sent.go":      {"textSentOverPlannedBox", "textSentOverHeld", "textSentOverQuarantined"},
	"../orchestrator/approval.go":          {"approvalRestartedText", "approvalDebtText", "approvalMayLastText"},
	"../orchestrator/held.go":              {"textHoldReleased", "reasonHeldOther"},
	"../orchestrator/promote_view.go":      {"reasonHeldPlanned", "reasonHeldOthers"},
	"../orchestrator/promote_point.go":     {"textOldMasterWritable"},
	"handlers_held.go": {"textHeld", "textHeldExitStart", "textHeldExitPromoteJob", "textHeldExitMasterDown", "textHeldExitNoChannel",
		"textHeldExitResync", "textHeldExitRepoint", "textHeldExitRepointNoChannel", "textHeldExitPromoteRecord",
		"textHeldExitRepointNoChannelNoAddr", "textHeldQuarantined", "textHeldQuarantinedNoResync", "textHeldNoRow",
		"msgDetachedHeld", "msgDetachedHeldQuarantined", "textResyncHeldOwn", "textResyncHeldMaybe"},
	"handlers_promote.go":         {"textEmergencyHeld", "textEmergencyHeldOwn"},
	"handlers_mysql.go":           {"msgSentLockSuperseded", "msgOldMasterOpened"},
	"../monitor/promote.go":       {"lockKeptNoHostsReason"},
	"../monitor/alerts.go":        {"masterLockedBySentPromote", "masterLockedBySupersededPromote", "masterLockedByRunningPromote"},
	"../orchestrator/controls.go": {"msgDeletePromoteUnfinished", "msgDeletePromoteCandidate", "msgDetachPromoteCandidate"},
	"../../agent/cli.go": {"unlockStaleLockAsk", "unlockStaleLockDone", "unlockStaleLockYa", "unlockStaleLockFailed",
		"unlockMasterRelocked", "unlockMasterFlagsUnread", "setRoleMarkerKept", "setRoleMarkerNoRecord", "lockMasterMarkerWarn",
		"lockMasterMarkerWarnNoExit", "unlockMasterMarkerWarn", "setRoleMySQLUnreadable", "setRoleUnreadableToQuarantined", "textTokenFileRefused", "textTokenFilePaired",
		"textTokenFilePairedElsewhere", "lockMasterDone", "lockMasterDoneElsewhere", "lockMasterDoneUnreadPins",
		"unlockCLILockAsk", "unlockCLILockDone", "unlockCLILockYa", "unlockCLILockFailed",
		"unlockMasterNothing", "unlockMasterSignAsk", "unlockMasterSignBypassed", "unlockMasterCancelled",
		"unlockMasterLockChanged", "setRoleMarkerKeptUnpaired", "textCLILiftHeld", "textNotPairedCause"},
	"../../agent/pair.go": {"textBadAddrBase", "textBadAddrRemote", "textBadAddrLocal", "textPairSpentSure", "textPairSpentMaybe",
		"textPairSpentRemote", "textTokenRefusedLocal", "textPairServerError", "textPairServerErrorLocal"},
	"../../agent/config/config.go": {"ErrNotPaired"},
	"../../agent/drivers/mysql/configure.go": {"textConfigureStaleLock", "errConfigureCLILocked", "errConfigureCLILockedElsewhere",
		"textConfigureCLILockedPinsUnread"},
	"../../agent/drivers/mysql/sign.go":                {"textSignOpenHeld", "textSignOpenHeldAfterOpen", "textSignOpenHeldRestart", "textUnlockSignSeen", "textSignUnlockHeld"},
	"../../agent/drivers/mysql/hold_release.go":        {"textHoldOwnWrites", "textHoldMasterUnread", "textHoldNoAccount", "textHoldNoChannel", "textHoldNotLocked", "textHoldPromotePending", "textHoldSetUnknown", "textHoldNoSourcePin", "textHoldStarterRefused"},
	"../../agent/drivers/mysql/hold_command.go":        {"textCandidateChanged", "textHoldRefused", "textHoldPromoteRunning", "textHoldNotReplica", "textHoldLockHeld", "textHoldStopWaits", "textApprovedSetInvalid"},
	"../../agent/drivers/mysql/promoting_guard.go":     {"textPromotingHeld", "textPromotingHeldHold", "textPromotingUnread"},
	"../../agent/drivers/mysql/promote_unlock_sign.go": {"textCandidateOtherUUID", "textLockChanged", "textCandidateElsewhere", "textSetReadOnlySignHeld"},
	"../../agent/drivers/mysql/promote.go":             {"textResumeUnproved", "textLockedNoChannelUnproved", "textBehindRefusal"},
	"../../agent/drivers/mysql/replica_start.go":       {"textReplicaStartOffHead", "textReplicationRanAgain"},
	"../../agent/drivers/mysql/rebuild_used.go":        {"usedMarkRefusal", "usedAtStartInvalid", "approvalChangedRefusal"},
	"../../agent/drivers/mysql/preflight.go":           {"grantsQuarantinedText"},
	"../../agent/drivers/mysql/tls.go": {"textCheckNoDataDir", "textCheckOpenDataDir", "textCheckAbsent", "textCheckIncomplete",
		"textCheckUnread", "textCheckNotDir", "textCheckBadCert", "textCheckKey", "textCheckVars", "textCheckOtherSerial",
		"textCheckOtherBytes", "textServedNone", "textServedFail", "textServedNoTLS", "textTLSVarsUnread"},
	"../orchestrator/account_texts.go": {"textReplicaCertFailed", "textLinkUnproven", "textReplicaNoMasterCert",
		"textAddNoMasterCert", "textAccountAfterChange", "textCopyAccountMade", "textLinkStillRuns", "textNoCertCause",
		"textAccountReady", "textOldJobCreate", "textOldJobResync", "textOldJobRebuild", "textOldJobAdd", "textOldJobRemove",
		"textMasterReadOnly", "textMasterReadOnlyShort",
		"textRepointAccount", "textRepointFailedState", "textPeerNoCert", "textAddressKept", "textRepointOldAgent",
		"textAddressNotRestored", "textAccountRefused",
		"textRepointMasterOffline",
		"textRepointSuperseding", "textRepointPromoteUnread", "textRepointHeld", "textAttachSuperseding",
		"textAttachPromoteUnread",
		"textRepairAddressChanged", "textRepairRefused", "textRepairDialog", "textRepairKeepsOld", "textRepaired",
		"textRepairMasterOffline", "textRepairOldAddress", "textRepairSQLStopped", "textRepairUnavailable",
		"textRepairCertFailed", "textRepairUnproven", "textRepairApplierError", "textRepairStarted",
		"textRepairKeptBoth", "textRepairSourceShort",
		"textRepairApplierNotRunning", "textAccountRefusedNoButton",
		"textAccountsStillThere", "textDropMasterAway", "textDropNoCause", "textUnknownAccounts",
		"textRepairDropsRecorded",
		"textAccountLogin", "textAccountLoginShort", "textSourceUnreachable", "textNotTheMaster", "textAccountAddressUnsure", "textAccountAddressShort", "textAccountHeld", "textAccountHeldShort", "textAccountOldAgent", "textAccountOldAgentShort"},
	"../orchestrator/prepare_master.go": {"textMasterCertFailed", "textCertNotBack", "textReadyMasterCertFailed",
		"textReadyCertUnchanged", "textPrepareOldAgent", "textPrepareAgain", "textClientCert", "textMasterCertUnproven",
		"textMasterCertUnsure", "textServedOtherSerial", "textMasterCertNotRecorded",
		"textCertUnchanged", "textLegacyAccount", "textCertNewKept", "textCertNewUnsaved", "textCertSaveUnknown", "textCertMySQLUnasked", "textCertStateUnknown"},
	"../../agent/drivers/mysql/promote_marker_rules.go": {"textMarkerOther", "textMarkerAbsent", "textMarkerAbsentLast", "textNonceUsedLast",
		"textBootChangedLast", "textUsedListUnreadLast", "textRekeyRecordChanged", "textMarkerChanged", "textMarkerUnreadFirst",
		"textMarkerUnreadLast", "textNonceUsed", "textBootChanged", "textMarkerNobody", "textUsedListUnread", "textMasterInFactMarker",
		"textNotLockedForThis", "textMarkerOtherKey", "textRekeyed", "textRekeyRecordWriteFailed", "textRulesRecordUnread"},
	"../../agent/drivers/mysql/promote_lock.go":        {"textLockMarkerFailed", "textListedWritableNoOwn", "textListedWritableGuardTail", "textListedWritableUnlockTail"},
	"../../agent/drivers/mysql/load_marker.go":         {"textLoadMarkerKept", "textLoadRecordNotWritten", "textLoadPinsUnread"},
	"../../agent/drivers/mysql/promote_files.go":       {"textRoleWrittenClearFailed", "textRoleWrittenRerun"},
	"../../agent/drivers/mysql/quarantine.go":          {"textSettleMarkerKept", "textLoadKeepBitKept"},
	"../../agent/drivers/mysql/peer.go":                {"textSourceVerifyRequired"},
	"../../agent/drivers/mysql/replica_account.go":     {"textAccountDiffers", "textAccountBlocked"},
	"../orchestrator/release_debt.go":                  {"textDetachAccountKept", "textDetachPromoteOpen", "textDetachDeadDropped", "textDetachDeadKept", "textDetachDeadNoAccount", "textDetachDeadPromoteOpen", "textReleaseDebtUnpaid", "textReleaseDebtHalfDone"},
	"handlers_servers.go":                              {"textAccountsLeft", "textReleaseDebtOpen", "textReleaseDebtRefused", "textReleaseDebtMayBeMaster", "textDeleteWithDebt", "textDeleteDebtRefused", "textDeleteMayBeMaster"},
	"../orchestrator/promote.go":                       {"textUnansweredAtLock"},
	"../../agent/drivers/mysql/promote_unanswered.go":  {"textUnansweredKept", "textUnansweredWritable", "textUnansweredOwn", "textUnansweredLogin", "textUnansweredCert"},
	"../../agent/drivers/mysql/replication_account.go": {"textAccountNoChannel", "textAccountOtherSource"},
	"../orchestrator/create_replica.go": {"textCheckLoginNotReady", "textInstallAgentOld",
		"textCheckLoginNativeMaster", "textCheckLoginNativeReplica", "textCheckLoginNativeWarn",
		"textCheckLoginNativeWarnReplica", "textCheckLoginPluginRefused", "textCheckLoginPluginRefusedReplica"},
	"../../agent/drivers/mysql/copy_cleanup.go": {"textDumpNeedsCheckPassword"},
	"handlers_controls.go":                      {"msgDetachOldPage"},
}

var placeholderRe = regexp.MustCompile(`%\[\d\][sdv]|%[sdv]`)

// TestReadmeQuotesCodeTexts: every literal part of the texts in quotedTexts
// stands in the README, word for word (white space folded, bold and code
// marks dropped). A part of fewer than four words (the pieces between
// placeholders) is skipped: it would match by chance.
func TestReadmeQuotesCodeTexts(t *testing.T) {
	readme := spacesRe.ReplaceAllString(strings.NewReplacer("**", "", "`", "").Replace(readFile(t, readmePath)), " ")
	for path, names := range quotedTexts {
		vals, _ := goConsts(t, path)
		for _, name := range names {
			text, ok := vals[name]
			if !ok {
				t.Errorf("%s: no string constant %s", path, name)
				continue
			}
			for _, frag := range placeholderRe.Split(strings.ReplaceAll(text, "%%", "%"), -1) {
				frag = strings.TrimSpace(strings.TrimLeft(spacesRe.ReplaceAllString(frag, " "), "),.;: "))
				if len(strings.Fields(frag)) < 4 {
					continue
				}
				if !strings.Contains(readme, frag) {
					t.Errorf("README lacks %s of %s: %q", name, path, frag)
				}
			}
		}
	}
}

// accountTexts is P529 to P574, with P551a to P551c: by id, the constants
// that carry it, as "file:constant". P544 is not a constant: it is the text
// of the Lepas replika dialog (accountDialogP544).
var accountTexts = map[string][]string{
	"P529": {"../../agent/drivers/mysql/peer.go:textSourceVerifyRequired"},
	"P530": {"../orchestrator/prepare_master.go:textMasterCertFailed", "../orchestrator/prepare_master.go:textReadyMasterCertFailed",
		"../orchestrator/prepare_master.go:textCertNotBack", "../orchestrator/prepare_master.go:textCertUnchanged"},
	"P531": {"../orchestrator/account_texts.go:textReplicaCertFailed"},
	"P532": {"../orchestrator/prepare_master.go:textClientCert"},
	"P533": {"../orchestrator/account_texts.go:textLinkUnproven", "../orchestrator/account_texts.go:textLinkStillRuns"},
	"P534": {"../orchestrator/account_texts.go:textAccountLogin", "../orchestrator/account_texts.go:textAccountLoginShort"},
	"P535": {"../orchestrator/account_texts.go:textSourceUnreachable", "../orchestrator/account_texts.go:textNotTheMaster"},
	"P536": {"../orchestrator/account_texts.go:textAccountAddressUnsure", "../orchestrator/account_texts.go:textAccountAddressShort"},
	"P537": {"../../agent/drivers/mysql/replica_account.go:textAccountDiffers"},
	"P538": {"../orchestrator/account_texts.go:textAccountHeld", "../orchestrator/account_texts.go:textAccountHeldShort"},
	"P539": {"../orchestrator/account_texts.go:textRepairAddressChanged"},
	"P540": {"../orchestrator/account_texts.go:textRepairRefused"},
	"P541": {"../orchestrator/account_texts.go:textRepairDialog", "../orchestrator/account_texts.go:textRepairDropsRecorded"},
	"P542": {"../orchestrator/account_texts.go:textRepaired"},
	"P543": {"../orchestrator/account_texts.go:textRepairMasterOffline"},
	"P545": {"../orchestrator/release_debt.go:textDetachAccountKept", "../orchestrator/release_debt.go:textDetachPromoteOpen"},
	"P546": {"../orchestrator/account_texts.go:textAccountsStillThere", "../orchestrator/account_texts.go:textDropMasterAway"},
	"P547": {"../orchestrator/release_debt.go:textDetachDeadDropped", "../orchestrator/release_debt.go:textDetachDeadKept",
		"../orchestrator/release_debt.go:textDetachDeadNoAccount", "../orchestrator/release_debt.go:textDetachDeadPromoteOpen"},
	"P548":  {"handlers_servers.go:textAccountsLeft"},
	"P549":  {"../orchestrator/account_texts.go:textUnknownAccounts"},
	"P550":  {"../orchestrator/prepare_master.go:textLegacyAccount"},
	"P551":  {"../orchestrator/gate.go:textG4g", "../orchestrator/gate.go:textG4f"},
	"P551a": {"../orchestrator/gate.go:textG4gBusy"},
	"P551b": {"../orchestrator/gate.go:textG4gHeld"},
	"P551c": {"../orchestrator/gate.go:textG4gSource"},
	"P552": {"../orchestrator/account_texts.go:textRepointAccount", "../orchestrator/account_texts.go:textRepointMasterOffline",
		"../orchestrator/account_texts.go:textRepointOldAgent"},
	"P553": {"../orchestrator/promote.go:textUnansweredAtLock"},
	"P554": {"../../agent/drivers/mysql/promote_unanswered.go:textUnansweredKept",
		"../../agent/drivers/mysql/promote_unanswered.go:textUnansweredWritable",
		"../../agent/drivers/mysql/promote_unanswered.go:textUnansweredOwn",
		"../../agent/drivers/mysql/promote_unanswered.go:textUnansweredLogin",
		"../../agent/drivers/mysql/promote_unanswered.go:textUnansweredCert"},
	"P555": {"../orchestrator/account_texts.go:textRepairOldAddress"},
	"P556": {"../orchestrator/account_texts.go:textAccountOldAgent", "../orchestrator/account_texts.go:textAccountOldAgentShort"},
	"P557": {"../orchestrator/account_texts.go:textAddressKept"},
	"P558": {"../../agent/drivers/mysql/replication_account.go:textAccountNoChannel"},
	"P559": {"../orchestrator/account_texts.go:textReplicaNoMasterCert"},
	"P560": {"../orchestrator/create_replica.go:textCheckLoginNotReady"},
	"P561": {"handlers_servers.go:textReleaseDebtOpen", "handlers_servers.go:textReleaseDebtRefused",
		"handlers_servers.go:textReleaseDebtMayBeMaster"},
	"P562": {"../orchestrator/release_debt.go:textReleaseDebtUnpaid", "../orchestrator/release_debt.go:textReleaseDebtHalfDone"},
	"P563": {"handlers_servers.go:textDeleteWithDebt", "handlers_servers.go:textDeleteDebtRefused",
		"handlers_servers.go:textDeleteMayBeMaster"},
	"P564": {"../orchestrator/account_texts.go:textRepairSQLStopped"},
	"P565": {"../../agent/drivers/mysql/replica_account.go:textAccountBlocked"},
	"P566": {"../../agent/drivers/mysql/replication_account.go:textAccountOtherSource"},
	"P567": {"../../agent/drivers/mysql/copy_cleanup.go:textDumpNeedsCheckPassword"},
	"P568": {"../orchestrator/account_texts.go:textAccountRefused", "../orchestrator/account_texts.go:textAccountRefusedNoButton"},
	"P569": {"handlers_controls.go:msgDetachOldPage"},
	"P570": {"../orchestrator/account_texts.go:textRepairUnavailable"},
	"P571": {"../orchestrator/account_texts.go:textAddNoMasterCert"},
	"P572": {"../orchestrator/account_texts.go:textAccountAfterChange", "../orchestrator/account_texts.go:textNoCertCause",
		"../orchestrator/account_texts.go:textRepairSourceShort"},
	"P573": {"../orchestrator/account_texts.go:textRepairCertFailed"},
	"P574": {"../orchestrator/account_texts.go:textRepairUnproven"},
}

// accountDialogP544 is P544 as the Lepas replika dialog writes it.
const accountDialogP544 = "Replikasi di %s dihentikan, dan akun replikasinya di master %s dihapus. MySQL di server ini tetap " +
	"baca-saja dan datanya tidak dihapus. Untuk mengikuti master lagi, server ini harus dibuat ulang dengan Buat replika."

// TestP529ToP574Quoted: every text P529 to P574 (with P551a to P551c) is
// quoted in the README, through quotedTexts, and every button those texts
// name is on a page in a state that shows such a text.
func TestP529ToP574Quoted(t *testing.T) {
	var ids []string
	for i := 529; i <= 574; i++ {
		if i != 544 {
			ids = append(ids, fmt.Sprintf("P%d", i))
		}
	}
	ids = append(ids, "P551a", "P551b", "P551c")
	if len(accountTexts) != len(ids) {
		t.Errorf("accountTexts has %d ids, want %d", len(accountTexts), len(ids))
	}
	readme := spacesRe.ReplaceAllString(strings.NewReplacer("**", "", "`", "").Replace(readFile(t, readmePath)), " ")
	for _, id := range ids {
		if len(accountTexts[id]) == 0 {
			t.Errorf("%s: no constant listed", id)
		}
		for _, ref := range accountTexts[id] {
			path, name, _ := strings.Cut(ref, ":")
			if !slices.Contains(quotedTexts[path], name) {
				t.Errorf("%s: %s of %s is not in quotedTexts", id, name, path)
			}
			vals, _ := goConsts(t, path)
			text, ok := vals[name]
			if !ok {
				t.Errorf("%s: no string constant %s in %s", id, name, path)
				continue
			}
			// Every part, also one TestReadmeQuotesCodeTexts skips as short.
			for _, frag := range placeholderRe.Split(strings.ReplaceAll(text, "%%", "%"), -1) {
				frag = strings.TrimSpace(strings.TrimLeft(spacesRe.ReplaceAllString(frag, " "), "),.;: "))
				if frag != "" && !strings.Contains(readme, frag) {
					t.Errorf("%s: README lacks %q (%s)", id, frag, name)
				}
			}
		}
	}

	// P544: the dialog writes it, and the README quotes it.
	dialog := spacesRe.ReplaceAllString(readFile(t, "../../../web/templates/replica_detail.html"), " ")
	want := strings.Replace(strings.Replace(accountDialogP544, "%s", "{{.Server.Name}}", 1), "%s", "{{.Master.Name}}", 1)
	if !strings.Contains(dialog, want) {
		t.Errorf("the Lepas replika dialog lacks P544: %q", want)
	}
	for _, frag := range strings.Split(accountDialogP544, "%s") {
		if frag = strings.TrimSpace(strings.TrimLeft(frag, ",.; ")); !strings.Contains(readme, frag) {
			t.Errorf("P544: README lacks %q", frag)
		}
	}

	t.Run("buttons", accountTextButtons)
}

// accountTextButtons renders the pages that show the texts P529 to P574 and
// looks for each button one of them names, under that label.
func accountTextButtons(t *testing.T) {
	button := func(body, what, pattern string) {
		t.Helper()
		if !regexp.MustCompile(pattern).MatchString(body) {
			t.Errorf("%s: no %s", what, pattern)
		}
	}
	page := func(e *env, path string) string {
		t.Helper()
		rec := e.do("GET", path, nil, e.cookie())
		wantCode(t, rec, http.StatusOK)
		return rec.Body.String()
	}

	// Ulangi (P530 to P536, P538, P550, P556, P559 and others): the page of
	// a failed job.
	e, f, mon := controlEnv(t)
	const id = "529529529529529529529529529529aa"
	storeJob(t, e.st, id, orchestrator.KindCreateReplica, 2, `{"master_server_id":1}`, store.JobFailed, "Periksa server tujuan")
	button(page(e, "/jobs/"+id), "failed job", `>Ulangi dari tahap ini</button>`)

	// Pasang ulang agent (P552, P556, P557) and Pasang sertifikat MySQL
	// (P533, P551, P557, P559, P571, P572): the server pages.
	button(page(e, "/servers/2"), "server page of the replica", `>Pasang ulang agent</button>`)
	button(page(e, "/servers/1"), "server page of the master", `>Pasang sertifikat MySQL</button>`)

	// Buat replika (P549, P560, P566) and Promote (P543): the master page.
	master := page(e, "/masters/1")
	button(master, "master page", `>Buat replika</a>`)
	button(master, "master page", `>Promote…</a>`)

	// Perbaiki sambungan replikasi (P539, P540, P551, P568), Resync ulang
	// (P558, P566, P574) and Lepas replika (P569): the replica page.
	f.repair = map[int64]orchestrator.RepairOffer{2: {State: orchestrator.RepairOffered, Text: "banner perbaikan"}}
	mon.setView(monitor.View{ServerID: 2, Role: store.RoleReplica, Status: monitor.Status{Code: monitor.StatusSynced}})
	replica := page(e, "/replicas/2")
	button(replica, "replica page", `>Perbaiki sambungan replikasi</button>`)
	button(replica, "replica page", `>Resync ulang</button>`)
	button(replica, "replica page", `>Lepas replika</button>`)

	// Arahkan sekarang (P552): the page of a replica not yet repointed.
	if err := e.st.SetReplicaState(2, store.ReplicaNeedsRepoint, ""); err != nil {
		t.Fatal(err)
	}
	button(page(e, "/replicas/2"), "replica not yet repointed", `>Arahkan sekarang</button>`)
}

// claimTextSource is the text constants and text builders of one Go package
// that carry operator texts P392 up to the highest id in the code (no P406;
// P410 is an audit row, not a red row). A const is named; a builder is a
// function whose string literals of three words or more are its text.
type claimTextSource struct {
	dir    string   // the package, relative to this test
	consts []string // string constants (identifiers resolved inside the package)
	funcs  []string // functions that build a text (every literal is a part of it)
}

const (
	claimAgentDir = "../../agent"
	claimMySQLDir = "../../agent/drivers/mysql"
	claimOrchDir  = "../orchestrator"
	claimMonDir   = "../monitor"
)

// claimTextSources lists, by where they live, texts that the discovery below
// cannot find by an id in their name or comment: builders and constants that
// carry no id. Everything that does carry one is found by claimDiscover, so
// a new text with its id is checked without being added here.
var claimTextSources = []claimTextSource{
	{dir: claimMySQLDir, consts: []string{
		// P392, P392a to P392e, P393, P419: refusals of a former replica.
		"textEvidenceRefusal", "textEvidenceClaimed", "textEvidenceUnreadable", "textEvidenceChannel",
		"textCauseSourcePin", "textCauseRecord", "textCauseForeignGTID", "textCauseClaimedLock", "textFormerReplicaNotWritten",
		// P429: the claim refused after the configuration was written, with its forms.
		"textClaimRefused", "textClaimReplica1", "textClaimReplica3", "textClaimClaimed1", "textClaimClaimed3",
		"textClaimUnreadable1", "textClaimUnreadable3", "textStateWritable", "textStateWritableAfterRestart",
		"textStateReadOnly", "textStateUnknown", "textSourceStored", "textSourceNoStored",
		// P430, P435, P436: the load rule; P431: its warnings.
		"textLoadStateRestart", "textLoadStateNow", "textLoadStateOpen", "textLoadStateUnread",
		"textLoadRoleReplica", "textLoadRoleFormerReplica", "textLoadRoleUnassigned",
		"textLoadCauseLock", "textLoadCauseNotRO", "textLoadCauseUnread", "textLoadCauseOther",
		"textLoadExitLock", "textLoadExitNotROUnassigned", "textLoadExitNotROReplica", "textLoadExitUnread", "textLoadExitOther",
		"textLoadCauseSuperMissing", "textLoadExitSuperMissing", "textSourcePinFailedBefore", "textSourcePinLocked",
		"textLoadLockedWhyReplica", "textLoadLockedWhyNote", "textLoadLockedWhyArmed", "textLoadLockedWhyArmedUnread",
		"textLoadLockedWhyLockFile", "textLoadLockedWhyU", "textLoadLockedWhyMarker",
		// P432 (words, what is not done), P433, P437: the release rule.
		"textReleaseWordsReplica", "textReleaseWordsQuarantined", "textReleaseWordsFormer", "textReleaseWordsMaybe",
		"textReleaseWordsNoted", "textReleaseWordsNotedFormer", "textReleaseWordsArmedUnread", "textReleaseWordsArmedUnreadFormer",
		"textReleaseWordsLockFile", "textReleaseWordsU", "textReleaseWordsArmed", "textReleaseWordsArmedFormer",
		"textReleaseNotDoneRestart", "textReleaseNotDoneReset", "textReleaseNotDoneRelease", "textRestartUnread",
		// P471, P472, P475, P476: the note and the armed record.
		"textArmedUnwritable", "textArmedFull", "textArmedUnwritableExit", "textArmedFullExit", "textP471Fmt", "textP472Fmt", "textP472QuarantinedFmt", "textP475Fmt", "textP476Fmt", "textArmedUnreadUUIDFmt",
		// P398 with P398a to P398f, P399, P441, P442, P407, P407b, P421, P422, P443 to P448.
		"textClaimFailedFmt", "causeLockGone", "causeSessionLost", "causeLeaseHeld", "causeClaimHeld", "causeClaimNotTaken",
		"causeClaimGone", "causeLeaseHeldUnknown", "causeClaimHeldUnknown", "causeLeaseHeldAtLastRead", "legacyMarkerGloss",
		"textBootChangedAfterLease", "textUsedListFull", "textUsedListFullClaimed", "textBehindOnlyAfterLease",
		"textExitAfterLease", "textNonceUsedAfterLease", "textUsedListUnreadAfterLease",
		"textRekeyRecordWriteFailedFree", "textRekeyRecordChangedFree", "textMarkerOtherKeyFree", "textMarkerOldForm",
		// P400 to P402, P423, P424, P460: the old master that refuses to open itself.
		"textP400Fmt", "textP400Exit", "textP400Cancel", "textP401", "textP402Held", "textP402Unread", "textP402NoRepl",
		"textP423", "textP424", "textP460",
		// P415, P416, P416a to P416c: a planned promote refused before the lock.
		"textLeaseNotTakenFmt", "textLockRefusedHead", "textLockClaimHeldFmt", "textLockPersistedOff",
		"textLockMarkerUnwritableFmt", "textLockBackupSuffixFmt", "textLockBackupCause",
		// P418, P418a, P449, P450, P451: a leftover marker.
		"textMarkerLeftFmt", "textLeftoverRefusesOpenFmt", "textFlockBusyForMarker", "textOpenUncheckedFmt", "textMarkerLeftNoRetryFmt",
		// P462, P465, P466: the leftover candidate note.
		"textLeftoverNoteFmt", "textLeftoverNoteLockFmt", "textLeftoverNoteNonMasterFmt",
		// P425, P425a, P426, P427, P428, P434: the put-back of super_read_only.
		"textPutBackPendingFmt", "textPutBackPendingQuarantineFmt", "textPutBackCLIFmt", "textPutBackCLIAgent", "textPutBackCLISQL",
		"textBlockerFmt", "textBlockersFail", "stateRunning", "stateWaitsBackup", "stateRollingBack", "stateHoldsBackup",
		"stateIdleTableLock", "actionKilled", "actionWaited", "actionAdminLost", "textBackupHolderKilledFmt",
		"textEscalationQuarantine", "textEscalationRebuildEnd", "textRebuildBackupLockFmt", "textNoBlockerSeen",
		"textMarkerBackupHeldFmt", "textMarkerBackupHeldLiftedFmt",
	}, funcs: []string{
		"textLoadRefused", "textLoadLocked", "textLoadStoredLocked", // P430, P431
		"textReleaseRefused", "textRestartedWritable", // P432, P433
		"textListedReplicaRefused", "textListedReplicaConnected", // P405, P459
		"claimWhy", "markerDescr", // the causes of P400, the glosses of P399
	}},
	{dir: claimAgentDir, consts: []string{
		// P394, P411, P412, P438, P439: root's set-role master.
		"setRoleEvidenceP394", "setRoleEvidenceP394Unreadable", "setRoleEvidenceP394Claimed", "setRoleEvidenceTail",
		"setRoleEvidenceP411", "setRoleEvidenceP412", "setRoleCauseChannel", "setRoleCauseOpen",
		// P404, P461, P413, P414, P417, P452 to P458, P463, P464, P467 to P470, P473, P474: root's unlock-master.
		"textP404", "textP404Claimed", "textP404ClaimHeld", "textP404LeaseLost", "textP404Restart", "textP404OldAgent",
		"textP404Unreadable", "textP404NonMaster", "textP461", "textP413", "textP413Backup", "textP413Timeout", "textP413Odd",
		"textP414", "textP417", "textP417Claim", "textP417Nobody", "textP417ClaimUnread", "textP417PutBack",
		"textP452", "textP452Forced", "textP453Sentence", "textP454", "textP455", "textP457", "textP458", "textP463", "textP464",
		"textNoteKeptRelocked", "textP467", "textP468", "textP473", "textP474", "textPinnedAs", "textPinnedNone", "textP469", "textP470",
	}},
	{dir: claimMySQLDir, consts: []string{
		// P554 with its fills, and P717 to P720: the replicas silent at lock time.
		"textUnansweredKept", "textUnansweredWritable", "textUnansweredOwn", "textUnansweredLogin", "textUnansweredCert",
		"textUnansweredUnknown", "textUnansweredCut", "textUnansweredOthers", "textSilentStillHolds", "textUnansweredCutList", "textUnansweredCutWritable",
	}},
	// P553.
	{dir: claimOrchDir, consts: []string{"textUnansweredAtLock"}},
	{dir: claimOrchDir, consts: []string{"textP393Panel"}, funcs: []string{"textClaimedBox"}},
	{dir: claimMonDir, funcs: []string{"TextLockKeptClaimed"}},
}

// TestP472NamedExitsExist: the exits P472 names exist where they are named
// (ruling R289). The panel form names the card's button, the form's fields
// and its submit button, all in the server page's template, and the guide
// section that tells how to make the account; the quarantined form names
// the root command the agent's CLI dispatches and that README and the guide
// say works only on a quarantined server.
func TestP472NamedExitsExist(t *testing.T) {
	vals, _ := claimTextConsts(t, claimMySQLDir)
	panel, quar := vals["textP472Fmt"], vals["textP472QuarantinedFmt"]
	if panel == "" || quar == "" {
		t.Fatal("textP472Fmt or textP472QuarantinedFmt is missing")
	}
	if strings.Contains(panel, "reset-admin") {
		t.Error("the form for every role but quarantined names reset-admin, which refuses there")
	}
	tmpl := readFile(t, "../../../web/templates/server_detail.html")
	for _, name := range []string{"Hubungkan ulang", "Pengguna MySQL", "Kata sandi", "Hubungkan MySQL"} {
		if !strings.Contains(panel, name) {
			t.Errorf("the panel form does not name %q", name)
		}
	}
	// Each name on the element that carries it, not anywhere in the page.
	for name, re := range map[string]string{
		"the button that opens the form": `<summary class="btn[^>]*>Hubungkan ulang</summary>`,
		"the user field":                 `<span>Pengguna MySQL</span>\s*<input [^>]*name="user"`,
		"the password field":             `<span>Kata sandi</span>\s*<input [^>]*name="password"`,
		"the submit button":              `<button type="submit"(?:[^>{]|\{\{[^}]*\}\})*>Hubungkan MySQL</button>`,
	} {
		if !regexp.MustCompile(re).MatchString(tmpl) {
			t.Errorf("server page lacks %s, which P472 names", name)
		}
	}
	for _, name := range []string{"panel_admin", "Memperbaiki baris merah"} {
		if !strings.Contains(panel, name) {
			t.Errorf("the panel form does not name %q", name)
		}
		if !strings.Contains(readFile(t, guideTemplatePath), name) || !strings.Contains(readFile(t, readmePath), name) {
			t.Errorf("README or the guide lacks %q, which P472 names", name)
		}
	}
	cli := readFile(t, "../../agent/cli.go")
	if !strings.Contains(quar, "sudo dbpanel agent reset-admin") || !strings.Contains(cli, `case "reset-admin":`) {
		t.Error("the quarantined form does not name a command the CLI dispatches")
	}
	for _, where := range []string{guideTemplatePath, readmePath} {
		if !strings.Contains(readFile(t, where), "hanya bekerja di server yang dikarantina") {
			t.Errorf("%s does not say that reset-admin works only on a quarantined server", where)
		}
	}
}

// claimTextConsts is the string constants of the Go files in dir (not their
// tests), identifiers resolved by repeating until nothing more is known.
func claimTextConsts(t *testing.T, dir string) (map[string]string, map[string]*ast.FuncDecl) {
	t.Helper()
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, dir, func(fi os.FileInfo) bool { return !strings.HasSuffix(fi.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatal(err)
	}
	vals := map[string]string{}
	funcs := map[string]*ast.FuncDecl{}
	var eval func(ast.Expr) (string, bool)
	eval = func(x ast.Expr) (string, bool) {
		switch x := x.(type) {
		case *ast.BasicLit:
			if x.Kind != token.STRING {
				return "", false
			}
			s, err := strconv.Unquote(x.Value)
			return s, err == nil
		case *ast.BinaryExpr:
			a, ok1 := eval(x.X)
			b, ok2 := eval(x.Y)
			return a + b, ok1 && ok2 && x.Op == token.ADD
		case *ast.ParenExpr:
			return eval(x.X)
		case *ast.Ident:
			v, ok := vals[x.Name]
			return v, ok
		}
		return "", false
	}
	for _, pkg := range pkgs {
		if strings.HasSuffix(pkg.Name, "_test") {
			continue
		}
		for _, f := range pkg.Files {
			for _, d := range f.Decls {
				if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil && fd.Recv == nil {
					funcs[fd.Name.Name] = fd
				}
			}
		}
		for range 6 {
			for _, f := range pkg.Files {
				for _, d := range f.Decls {
					gd, ok := d.(*ast.GenDecl)
					if !ok || (gd.Tok != token.CONST && gd.Tok != token.VAR) {
						continue
					}
					for _, spec := range gd.Specs {
						vs := spec.(*ast.ValueSpec)
						for i, name := range vs.Names {
							if i < len(vs.Values) {
								if s, ok := eval(vs.Values[i]); ok {
									vals[name.Name] = s
								}
							}
						}
					}
				}
			}
		}
	}
	return vals, funcs
}

// claimFuncTexts is the string literals of fd's body of three words or more
// (a concatenation counts as one literal).
func claimFuncTexts(fd *ast.FuncDecl) []string {
	var out []string
	var lit func(ast.Expr) (string, bool)
	lit = func(x ast.Expr) (string, bool) {
		switch x := x.(type) {
		case *ast.BasicLit:
			if x.Kind != token.STRING {
				return "", false
			}
			s, err := strconv.Unquote(x.Value)
			return s, err == nil
		case *ast.BinaryExpr:
			a, ok1 := lit(x.X)
			b, ok2 := lit(x.Y)
			return a + b, ok1 && ok2 && x.Op == token.ADD
		}
		return "", false
	}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if e, ok := n.(ast.Expr); ok {
			if s, ok := lit(e); ok {
				if len(strings.Fields(s)) >= 3 {
					out = append(out, s)
				}
				return false
			}
		}
		return true
	})
	return out
}

var claimPlaceholderRe = regexp.MustCompile(`%\[\d\][sdvwq]|%[sdvwq]`)

// TestGuideCoversClaimTexts: "Memperbaiki baris merah" on the guide page and
// in the README quotes every literal part (what is left when the %s, %d, %v,
// %w and %q places are cut out; every non-empty part, as in the gate test) of
// every operator text of this plan: the ones claimDiscover finds in the code
// by their ids (P392 up to P699, and P310), and the few claimTextSources
// names. Code marks and bold marks are left out on both sides. The test
// checks quoting only; that each exit a quoted text names exists and works
// as typed is checked by the writer on a real server and written in the
// task report, not claimed here.
func TestGuideCoversClaimTexts(t *testing.T) {
	page, readme := redRowsGuide(t)
	strip := strings.NewReplacer("`", "", "**", "")
	pageText := spacesRe.ReplaceAllString(strip.Replace(plainText(page.body)), " ")
	readmeText := spacesRe.ReplaceAllString(strip.Replace(readme.body), " ")
	checked := 0
	check := func(where, name, text string) {
		for _, p := range claimPlaceholderRe.Split(strings.ReplaceAll(text, "%%", "%"), -1) {
			frag := strings.TrimSpace(spacesRe.ReplaceAllString(strip.Replace(p), " "))
			// As in the gate test: every non-empty piece must be quoted.
			if frag == "" {
				continue
			}
			checked++
			if !strings.Contains(pageText, frag) {
				t.Errorf("page does not quote %s of %s: lacks %q", name, where, frag)
			}
			if !strings.Contains(readmeText, frag) {
				t.Errorf("README does not quote %s of %s: lacks %q", name, where, frag)
			}
		}
	}
	for _, src := range claimTextSources {
		vals, funcs := claimTextConsts(t, src.dir)
		for _, name := range src.consts {
			text, ok := vals[name]
			if !ok {
				t.Errorf("%s: no string constant %s", src.dir, name)
				continue
			}
			check(src.dir, name, text)
		}
		for _, name := range src.funcs {
			fd, ok := funcs[name]
			if !ok {
				t.Errorf("%s: no function %s", src.dir, name)
				continue
			}
			texts := claimFuncTexts(fd)
			if len(texts) == 0 {
				t.Errorf("%s: function %s has no text literal", src.dir, name)
			}
			for _, text := range texts {
				check(src.dir, name+"()", text)
			}
		}
	}

	// The discovery: every string constant and text builder that carries one
	// of the ids in its name or comment, found the way the gate test finds
	// its texts (by what the code says it is, not by a typed name), must be
	// quoted too, or be named in claimNotRedRow with the reason.
	found := 0
	for _, dir := range claimScanDirs {
		vals, funcs := claimTextConsts(t, dir)
		consts, builders := claimDiscover(t, dir)
		for _, name := range consts {
			text, ok := vals[name]
			if !ok {
				continue
			}
			found++
			if _, skip := claimNotRedRow[dir+":"+name]; skip {
				continue
			}
			check(dir, name, text)
		}
		for _, name := range builders {
			fd, ok := funcs[name]
			if !ok {
				continue
			}
			found++
			if _, skip := claimNotRedRow[dir+":"+name]; skip {
				continue
			}
			for _, text := range claimFuncTexts(fd) {
				check(dir, name+"()", text)
			}
		}
	}
	if found == 0 || checked == 0 {
		t.Errorf("the discovery found %d texts and %d parts were checked; it lost its way", found, checked)
	}
	for key := range claimNotRedRow {
		dir, name, _ := strings.Cut(key, ":")
		consts, builders := claimDiscover(t, dir)
		if !slices.Contains(consts, name) && !slices.Contains(builders, name) {
			t.Errorf("claimNotRedRow names %s, which the discovery no longer finds; remove it", key)
		}
	}

	// Texts that belong to no red row are quoted in the README where the
	// feature is described (Lepas replika, the audit log), not in the guide.
	whole := spacesRe.ReplaceAllString(strip.Replace(readFile(t, readmePath)), " ")
	for _, src := range []struct {
		dir, fn string
		isFunc  bool
	}{
		{claimOrchDir, "textDetachNoReplAccountStopped", true},
		{"../agentapi", "textPairFailedAt", false},
	} {
		vals, funcs := claimTextConsts(t, src.dir)
		var texts []string
		if src.isFunc {
			fd, ok := funcs[src.fn]
			if !ok {
				t.Errorf("%s: no function %s", src.dir, src.fn)
				continue
			}
			texts = claimFuncTexts(fd)
		} else {
			texts = []string{vals[src.fn]}
		}
		for _, text := range texts {
			for _, p := range claimPlaceholderRe.Split(strings.ReplaceAll(text, "%%", "%"), -1) {
				frag := strings.TrimSpace(spacesRe.ReplaceAllString(strip.Replace(p), " "))
				if frag != "" && !strings.Contains(whole, frag) {
					t.Errorf("README does not quote %s of %s: lacks %q", src.fn, src.dir, frag)
				}
			}
		}
	}
}

// claimScanDirs are the packages whose operator texts carry plan ids.
var claimScanDirs = []string{claimAgentDir, claimMySQLDir, claimOrchDir, claimMonDir}

// claimIDRe is an id of the operator texts of this plan, P392 up to P699,
// and P310, whose causes this plan added.
var claimIDRe = regexp.MustCompile(`\bP(310|39[2-9]|[456][0-9]{2})[a-z]?\b`)

// claimNameIDRe is the id inside a constant's name (textP404Claimed).
var claimNameIDRe = regexp.MustCompile(`P(310|39[2-9]|[456][0-9]{2})`)

// claimNotRedRow are discovered texts that are not red-row or terminal
// texts, by "dir:name", with why: a log line, a text that reaches no
// operator, or a text quoted where its feature is described (README only).
var claimNotRedRow = map[string]string{
	"../../agent/drivers/mysql:claimCauseLeaseLost": "a stored cause code; the screen shows it as claimWhy's \"sesi sewa terputus pada <waktu>\"",
	"../orchestrator:keyFormerReplica":              "a gate row key, not a text",
}

// claimDiscover is the names of the string constants of dir (not its tests)
// whose name, own comment or declaration group's comment carries a plan id,
// and of its functions that return a string and whose doc comment carries
// one. That is how a text of this plan is declared (every text names its id),
// so a new one is found without being typed into a list.
func claimDiscover(t *testing.T, dir string) (consts, builders []string) {
	t.Helper()
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, dir, func(fi os.FileInfo) bool { return !strings.HasSuffix(fi.Name(), "_test.go") }, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, pkg := range pkgs {
		if strings.HasSuffix(pkg.Name, "_test") {
			continue
		}
		for _, f := range pkg.Files {
			for _, d := range f.Decls {
				switch d := d.(type) {
				case *ast.GenDecl:
					if d.Tok != token.CONST && d.Tok != token.VAR {
						continue
					}
					for _, spec := range d.Specs {
						vs := spec.(*ast.ValueSpec)
						var doc string
						for _, g := range []*ast.CommentGroup{d.Doc, vs.Doc, vs.Comment} {
							if g != nil {
								doc += g.Text()
							}
						}
						for _, n := range vs.Names {
							if (claimIDRe.MatchString(doc) || claimNameIDRe.MatchString(n.Name)) && !seen[n.Name] {
								seen[n.Name] = true
								consts = append(consts, n.Name)
								// The constants its value is built from are part of the text.
								for _, v := range vs.Values {
									ast.Inspect(v, func(x ast.Node) bool {
										if id, ok := x.(*ast.Ident); ok && !seen[id.Name] && strings.HasPrefix(id.Name, "text") {
											seen[id.Name] = true
											consts = append(consts, id.Name)
										}
										return true
									})
								}
							}
						}
					}
				case *ast.FuncDecl:
					if d.Recv != nil || d.Doc == nil || !claimIDRe.MatchString(d.Doc.Text()) {
						continue
					}
					if r := d.Type.Results; r != nil && len(r.List) >= 1 {
						if id, ok := r.List[0].Type.(*ast.Ident); ok && id.Name == "string" {
							builders = append(builders, d.Name.Name)
						}
					}
				}
			}
		}
	}
	return consts, builders
}

// TestNoPlanIDInTemplates: no page text names a plan id (P417, P418, ...);
// an operator cannot look one up. Comments are not shown, and a box
// identifier compared in an action is a single word ("P143k"), not a text.
func TestNoPlanIDInTemplates(t *testing.T) {
	files, err := filepath.Glob("../../../web/templates/*.html")
	if err != nil || len(files) == 0 {
		t.Fatalf("templates: %v, %v", files, err)
	}
	for _, f := range files {
		if id := planIDShown(readFile(t, f)); id != "" {
			t.Errorf("%s: page text names a plan id %q", filepath.Base(f), id)
		}
	}
	for text, want := range map[string]string{
		"<p>lihat P418a</p>": "P418a", `{{template "x" "lihat P418"}}`: "P418", `<p title="P417">`: "P417",
		`{{/* P418 */}}<!-- P417 -->{{if eq .Box "P143k"}}x{{end}}`: "",
	} {
		if got := planIDShown(text); got != want {
			t.Errorf("planIDShown(%q) = %q, want %q", text, got, want)
		}
	}
}

var (
	tmplCommentRe = regexp.MustCompile(`(?s)\{\{-?\s*/\*.*?\*/\s*-?\}\}|<!--.*?-->`)
	tmplBoxIDRe   = regexp.MustCompile(`"P[0-9]{3}[a-z]?"`)
	tmplActionRe  = regexp.MustCompile(`(?s)\{\{.*?\}\}`)
	tmplPlanIDRe  = regexp.MustCompile(`\bP[0-9]{3}[a-z]?\b`)
)

// planIDShown is the first plan id in the shown text of a template, "" when
// there is none.
func planIDShown(tmpl string) string {
	tmpl = tmplCommentRe.ReplaceAllString(tmpl, "")
	tmpl = tmplActionRe.ReplaceAllStringFunc(tmpl, func(a string) string { return tmplBoxIDRe.ReplaceAllString(a, "") })
	return tmplPlanIDRe.FindString(tmpl)
}
