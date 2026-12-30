// Package docpages keeps the documentation of the exported packages fit for a
// reader who has nothing else: the Go package registry shows it by itself.
package docpages

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const root = "../.."

// notExported are the folders whose packages are nobody's to import.
var notExported = []string{"internal", "cmd", "lab", "testdata", "bin", "node_modules"}

var (
	id = regexp.MustCompile(`\b([A-Z]{2,}-\d+|[A-Z]\d{1,2}|RR\d+)\b`)
	// standard are the names of standards, which look like ids.
	standard   = regexp.MustCompile(`^(AES|CVE|HTTP|ISO|MD|RFC|SHA|SHA3|TLS|UTF|UTC|WPA)-\d+$`)
	sourceFile = regexp.MustCompile(`[\w./*-]*\w\.(md|go|proto)\b`)
	repoPath   = regexp.MustCompile(`[\w.-]+(/[\w.-]+)+`)
	internal   = regexp.MustCompile(`\binternal/`)
	// link is an address on the web, which a reader can open.
	link = regexp.MustCompile(`https?://\S+`)
)

// leads returns what in text leads a reader of the page alone nowhere: the id of
// a ticket, a requirement or a risk, a source file, a path in this repository but
// for an exported package's, and an internal package.
func leads(text string) []string {
	text = link.ReplaceAllString(text, "")
	found := slices.DeleteFunc(id.FindAllString(text, -1), standard.MatchString)
	found = append(found, sourceFile.FindAllString(text, -1)...)
	found = append(found, internal.FindAllString(text, -1)...)
	for _, p := range repoPath.FindAllString(text, -1) {
		if _, err := os.Stat(filepath.Join(root, p)); err == nil && !exported(p) {
			found = append(found, p)
		}
	}
	slices.Sort(found)
	return slices.Compact(found)
}

// exported reports whether the folder dir, from the root, has a package to import.
func exported(dir string) bool {
	if slices.ContainsFunc(strings.Split(path.Clean(dir), "/"), func(s string) bool { return slices.Contains(notExported, s) }) {
		return false
	}
	files, _ := filepath.Glob(filepath.Join(root, dir, "*.go"))
	return len(files) > 0
}

func TestPagesStandOnTheirOwn(t *testing.T) {
	packages := map[string]bool{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name != root && (slices.Contains(notExported, d.Name()) || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		// Of the tests a page has the examples.
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") && !strings.HasPrefix(d.Name(), "example") {
			return nil
		}
		f, err := parser.ParseFile(fset, name, nil, parser.ParseComments)
		if err != nil {
			return err
		}
		packages[filepath.Dir(name)] = true
		comments := shown(f)
		if strings.HasSuffix(name, "_test.go") {
			comments = f.Comments // an example's body is shown too
		}
		for _, c := range comments {
			for _, l := range leads(c.Text()) {
				t.Errorf("%s: the package's page names %q, which its reader can't open: say what it says", fset.Position(c.Pos()), l)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(packages) < 5 {
		t.Fatalf("found the packages %v alone", packages)
	}
}

// shown are the comments of f, a file of code, that go doc shows.
func shown(f *ast.File) []*ast.CommentGroup {
	all := []*ast.CommentGroup{f.Doc}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Name.IsExported() && (d.Recv == nil || receiverExported(d.Recv)) {
				all = append(all, d.Doc)
			}
		case *ast.GenDecl:
			for _, s := range d.Specs {
				switch s := s.(type) {
				case *ast.ValueSpec:
					if slices.ContainsFunc(s.Names, (*ast.Ident).IsExported) {
						all = append(all, d.Doc, s.Doc, s.Comment)
					}
				case *ast.TypeSpec:
					if s.Name.IsExported() {
						all = append(all, d.Doc, s.Doc, s.Comment)
						all = append(all, members(s.Type)...)
					}
				}
			}
		}
	}
	return slices.DeleteFunc(all, func(c *ast.CommentGroup) bool { return c == nil })
}

func receiverExported(r *ast.FieldList) bool {
	exported := false
	ast.Inspect(r.List[0].Type, func(n ast.Node) bool {
		if i, ok := n.(*ast.Ident); ok && !exported {
			exported = i.IsExported()
			return false
		}
		return true
	})
	return exported
}

func members(t ast.Expr) []*ast.CommentGroup {
	var all []*ast.CommentGroup
	ast.Inspect(t, func(n ast.Node) bool {
		if f, ok := n.(*ast.Field); ok && (len(f.Names) == 0 || slices.ContainsFunc(f.Names, (*ast.Ident).IsExported)) {
			all = append(all, f.Doc, f.Comment)
		}
		return true
	})
	return all
}

func TestLeads(t *testing.T) {
	for text, want := range map[string]int{
		"as AB-123 says":                              1,
		"hides the count (S6), see RR45 and A11":      3,
		"see https://example.net/a/b.go":              0,
		"see docs/guide.md":                           1,
		"see doc.go and api.proto":                    2,
		"only internal/docpages reads it":             2, // as an internal package, and as a path
		"SHA-256, UTF-8, RFC 8032, X25519, IPv4, H2O": 0,
		"writes config.json and out/lists.txt":        0,
	} {
		if got := leads(text); len(got) != want {
			t.Errorf("%q: %q, want %d", text, got, want)
		}
	}
	f, err := parser.ParseFile(token.NewFileSet(), "a.go", `// Package a: one.
package a

// B: two.
type B struct {
	C int // three
	d int // hidden
}

// E: four.
func (*B) E() {}

// hidden
func (b) E() {}

const (
	// F: five.
	F = 1
	g = 2 // hidden
)
`, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, c := range shown(f) {
		texts = append(texts, strings.TrimSpace(c.Text()))
	}
	if got := strings.Join(texts, " "); got != "Package a: one. B: two. three E: four. F: five." {
		t.Errorf("shown: %q", got)
	}
}
