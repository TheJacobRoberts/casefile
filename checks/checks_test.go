package checks

import (
	"bufio"
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const root = ".."

// repoFiles lists tracked and untracked, not ignored, files, so a change is
// checked before it is committed.
func repoFiles(t *testing.T) []string {
	t.Helper()
	cmd := exec.Command("git", "ls-files", "--cached", "--others", "--exclude-standard")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git ls-files: %v", err)
	}
	var files []string
	for _, f := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if _, err := os.Stat(filepath.Join(root, f)); err == nil { // skip deleted, not yet staged
			files = append(files, f)
		}
	}
	return files
}

// TestLintExclusionsAreAnchored: golangci-lint path exclusions are regular
// expressions matched anywhere in the path, so `gen` also matched
// `internal/triage/agent.go` and silently unlinted five files. Every path
// exclusion must start with ^.
func TestLintExclusionsAreAnchored(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(root, ".golangci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Linters struct {
			Exclusions struct {
				Paths []string `yaml:"paths"`
			} `yaml:"exclusions"`
		} `yaml:"linters"`
		Formatters struct {
			Exclusions struct {
				Paths []string `yaml:"paths"`
			} `yaml:"exclusions"`
		} `yaml:"formatters"`
	}
	if err := yaml.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	paths := append(cfg.Linters.Exclusions.Paths, cfg.Formatters.Exclusions.Paths...)
	if len(paths) == 0 {
		t.Fatal("no exclusion paths parsed; has the config layout changed?")
	}
	for _, p := range paths {
		if !strings.HasPrefix(p, "^") {
			t.Errorf(".golangci.yml exclusion path %q is unanchored: it matches anywhere in a path; start it with ^", p)
		}
	}
}

// brokerNameArgs maps a call (package selector and function) to the indexes of
// its arguments that name a topic or consumer group on the broker; -1 means
// every argument from the previous index on.
var brokerNameArgs = map[string][]int{
	"kafka.Consume":           {3, 4},
	"kafka.EnsureTopics":      {4, -1},
	"kgo.ConsumeTopics":       {0, -1},
	"kgo.ConsumerGroup":       {0},
	"kgo.DefaultProduceTopic": {0},
}

// TestKafkaTestsUseUniqueNames: the test packages share one Redpanda, so a
// test that consumes, creates or subscribes with a fixed topic or group name
// reads an earlier run's records or offsets and fails under -count=2. Names
// must come from testsupport.Topic and testsupport.Group (or, to read a real
// production topic deliberately, a kafka.Topic... constant). A call that
// never reaches the shared broker opts out with a comment containing
// "checks:fixed-name-ok" on its line or the line above, saying why.
func TestKafkaTestsUseUniqueNames(t *testing.T) {
	fset := token.NewFileSet()
	for _, f := range repoFiles(t) {
		if !strings.HasSuffix(f, "_test.go") || strings.HasPrefix(f, "checks/") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(root, f), nil, parser.ParseComments)
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		optOut := map[int]bool{}
		for _, cg := range file.Comments {
			for _, c := range cg.List {
				if strings.Contains(c.Text, "checks:fixed-name-ok") {
					line := fset.Position(c.Pos()).Line
					optOut[line], optOut[line+1] = true, true
				}
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkg, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			idx, ok := brokerNameArgs[pkg.Name+"."+sel.Sel.Name]
			if !ok || optOut[fset.Position(call.Pos()).Line] {
				return true
			}
			for _, i := range expand(idx, len(call.Args)) {
				if lit, ok := fixedString(call.Args[i]); ok {
					t.Errorf("%s: %s.%s gets the fixed name %q; use testsupport.Topic or testsupport.Group so repeat runs on the shared broker do not collide",
						fset.Position(call.Args[i].Pos()), pkg.Name, sel.Sel.Name, lit)
				}
			}
			return true
		})
	}
}

func expand(idx []int, n int) []int {
	var out []int
	for k, i := range idx {
		if i == -1 {
			for j := idx[k-1] + 1; j < n; j++ {
				out = append(out, j)
			}
			continue
		}
		if i < n {
			out = append(out, i)
		}
	}
	return out
}

// fixedString reports whether e is a string literal, or an identifier declared
// in the same file with a string literal value.
func fixedString(e ast.Expr) (string, bool) {
	switch v := e.(type) {
	case *ast.BasicLit:
		if v.Kind == token.STRING {
			s, err := strconv.Unquote(v.Value)
			return s, err == nil
		}
	case *ast.Ident:
		if v.Obj == nil {
			return "", false
		}
		switch d := v.Obj.Decl.(type) {
		case *ast.ValueSpec:
			for i, name := range d.Names {
				if name.Name == v.Name && i < len(d.Values) {
					return fixedString(d.Values[i])
				}
			}
		case *ast.AssignStmt:
			for i, lhs := range d.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && id.Name == v.Name && len(d.Rhs) == len(d.Lhs) {
					if lit, ok := d.Rhs[i].(*ast.BasicLit); ok {
						return fixedString(lit)
					}
				}
			}
		}
	}
	return "", false
}

// banned is text that must not appear in tracked files: the private build plan
// and its personal and career content, and the conversational voice of a chat
// with the user. A rule's allow lists files that may mention it.
var banned = []struct {
	re    *regexp.Regexp
	why   string
	allow []string
}{
	{regexp.MustCompile(`PLAN\.local`), "names the gitignored private plan", steering},
	{regexp.MustCompile(`(?i)\b(original|build|private) plan\b`), "refers to the private plan; describe the system as built", steering},
	{regexp.MustCompile(`(?i)\b(career|portfolio|recruit\w*|hiring|job (hunt|search|application)s?|interview(s|ing)?|learning goals?|skills? to learn)\b`), "career or personal content from the private plan", steering},
	{regexp.MustCompile(`(?i)\b(you said|I recall|tell me before|the user's default)\b`), "conversational voice; write docs in a neutral voice", nil},
	{regexp.MustCompile(`(?i)[a-z0-9._%+-]+@(gmail|googlemail|outlook|hotmail|yahoo|icloud|proton|protonmail)\.(com|me)\b`), "a personal email address", nil},
}

// steering files state the plan rule itself, so they may name the plan.
var steering = []string{"CLAUDE.md", "CODING_STANDARDS.md", ".claude/agents/"}

var textExt = map[string]bool{".md": true, ".go": true, ".yml": true, ".yaml": true, ".sh": true, ".tf": true, ".tftpl": true, ".ts": true, ".tsx": true, ".js": true, ".json": true, ".sql": true, ".proto": true, ".txt": true, "": true}

// TestNoPrivateOrConversationalText scans every tracked text file for the
// banned phrases above. The plan is gitignored and its personal details must
// never reach the repository; docs are written for readers, not as replies.
func TestNoPrivateOrConversationalText(t *testing.T) {
	for _, f := range repoFiles(t) {
		if !textExt[filepath.Ext(f)] || strings.HasPrefix(f, "gen/") || strings.HasPrefix(f, "checks/") || strings.HasSuffix(f, "package-lock.json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(root, f))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.IndexByte(b, 0) >= 0 {
			continue // binary
		}
		sc := bufio.NewScanner(bytes.NewReader(b))
		sc.Buffer(make([]byte, 1<<20), 1<<24)
		for n := 1; sc.Scan(); n++ {
			for _, r := range banned {
				if m := r.re.FindString(sc.Text()); m != "" && !allowed(f, r.allow) {
					t.Errorf("%s:%d: %q: %s", f, n, m, r.why)
				}
			}
		}
		if err := sc.Err(); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
	}
}

func allowed(f string, allow []string) bool {
	for _, a := range allow {
		if f == a || strings.HasSuffix(a, "/") && strings.HasPrefix(f, a) {
			return true
		}
	}
	return false
}
