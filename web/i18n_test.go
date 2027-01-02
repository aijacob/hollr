package web

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const literal = `"(?:[^"\\]|\\.)*"`

var (
	literalRe = regexp.MustCompile(literal)
	entryRe   = regexp.MustCompile(`(` + literal + `):\s*(` + literal + `)`)
	// t("…") and t(x ? "…" : "…")
	plainRe   = regexp.MustCompile(`\bt\((` + literal + `)`)
	choiceRe  = regexp.MustCompile(`\bt\([^"()]*(?:"[^"]*"[^"()?]*)?\?\s*(` + literal + `)\s*:\s*(` + literal + `)`)
	lookupRe  = regexp.MustCompile(`\bt\(\{([^}]*)\}`)
	valueRe   = regexp.MustCompile(`:\s*(` + literal + `)`)
	goTextRe  = regexp.MustCompile(`(?:Invalid|need|PermanentError\{|"error": |msg.ID, "unknown", )\(?(` + literal + `)`)
	goPermsRe = regexp.MustCompile(`\{"[a-z]+:[a-z_]+", (` + literal + `), (` + literal + `)\}`)
	varRe     = regexp.MustCompile(`\{\{?[\w.]+\}?\}`)
	verbRe    = regexp.MustCompile(`%(?:\[\d\])?[sqdv]`)
)

// tables of labels that reach t() through a variable
var labelTables = []string{"CH", "SECTIONS", "ACTION_LABELS", "FIELD_LABELS", "OPS", "statusIcon", "PROBLEMS", "CHECKS", "STATUS_TABS", "PRI", "nav", "jumps", "names", "rows"}

// Everything a person can read in the app, error messages included, has an
// Arabic translation that keeps the same values.
func TestArabicIsComplete(t *testing.T) {
	src, err := FS.ReadFile("app/js/i18n.js")
	if err != nil {
		t.Fatal(err)
	}
	ar := map[string]string{}
	for _, m := range entryRe.FindAllStringSubmatch(string(src), -1) {
		k := unquote(t, m[1])
		if _, dup := ar[k]; dup {
			t.Errorf("translated twice: %q", k)
		}
		ar[k] = unquote(t, m[2])
	}
	missing := map[string]string{}
	need := func(where, lit string) {
		s := unquote(t, lit)
		if strings.TrimSpace(s) == "" || !regexp.MustCompile(`[A-Za-z]`).MatchString(varRe.ReplaceAllString(s, "")) {
			return
		}
		got, ok := ar[s]
		if !ok {
			missing[s] = where
			return
		}
		for _, re := range []*regexp.Regexp{varRe, verbRe} {
			want, have := re.FindAllString(s, -1), re.FindAllString(got, -1)
			if re == verbRe { // a translation may reorder values with %[2]s
				if len(want) != len(have) {
					t.Errorf("%q has %d values, its translation %d", s, len(want), len(have))
				}
				continue
			}
			slices.Sort(want)
			slices.Sort(have)
			if !slices.Equal(slices.Compact(want), slices.Compact(have)) {
				t.Errorf("%q and its translation use different values: %v, %v", s, want, have)
			}
		}
	}

	scripts, _ := fs.Glob(FS, "app/js/*.js")
	for _, f := range scripts {
		if strings.HasSuffix(f, "i18n.js") {
			continue
		}
		b, _ := FS.ReadFile(f)
		js := string(b)
		for _, m := range plainRe.FindAllStringSubmatch(js, -1) {
			need(f, m[1])
		}
		for _, m := range choiceRe.FindAllStringSubmatch(js, -1) {
			need(f, m[1])
			need(f, m[2])
		}
		for _, m := range lookupRe.FindAllStringSubmatch(js, -1) {
			for _, v := range valueRe.FindAllStringSubmatch(m[1], -1) {
				need(f, v[1])
			}
		}
		for _, name := range labelTables {
			_, rest, ok := strings.Cut(js, "const "+name+" = ")
			if !ok {
				continue
			}
			end := regexp.MustCompile(`[\]}];\n`).FindStringIndex(rest)
			for _, lit := range literalRe.FindAllString(rest[:end[0]], -1) {
				s := unquote(t, lit)
				isLabel := name == "OPS" || (s != "" && (strings.Contains(s, " ") || s[0] >= 'A' && s[0] <= 'Z')) && !strings.HasPrefix(s, "/")
				if name == "rows" && !regexp.MustCompile(`^[A-Z][a-z]+( |$)`).MatchString(s) || strings.HasPrefix(s, "Ctrl ") || s == "Esc" {
					isLabel = false
				}
				if isLabel {
					need(f+" "+name, lit)
				}
			}
		}
	}
	for _, dir := range []string{"../internal/core", "../internal/server"} {
		files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			b, _ := os.ReadFile(f)
			for _, m := range goTextRe.FindAllStringSubmatch(string(b), -1) {
				if m[1] != `"%s"` && !strings.HasSuffix(m[1], ` "`) { // not the start of a longer text
					need(f, m[1])
				}
			}
			for _, m := range goPermsRe.FindAllStringSubmatch(string(b), -1) {
				need(f, m[1])
				need(f, m[2])
			}
		}
	}
	keys := []string{}
	for k := range missing {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b string) int { return strings.Compare(missing[a]+a, missing[b]+b) })
	for _, k := range keys {
		t.Errorf("no Arabic for %q (%s)", k, missing[k])
	}
}

func unquote(t *testing.T, lit string) string {
	t.Helper()
	s, err := strconv.Unquote(lit)
	if err != nil {
		t.Fatalf("%s: %v", lit, err)
	}
	return s
}
