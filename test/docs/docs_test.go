// Package docs_test keeps the README, docs/reference.md, docs/development.md and docs/acceptance.md honest without a
// stack: every make target they name is defined, the public docs cite no spec IDs (ADR 0002), and every Go test the
// acceptance table names is in the repo.
package docs_test

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const repoRoot = "../.."

// productDocs are the README and the pages its reference material moved into (ADR 0054).
var productDocs = []string{"README.md", "docs/reference.md", "docs/development.md"}

var (
	codeSpan  = regexp.MustCompile("(?s)```.*?```|`[^`\n]+`")
	makeWord  = regexp.MustCompile(`\bmake ([a-z][a-z0-9-]*)`)
	specIDs   = regexp.MustCompile(`FR-SHP-|\bAD[ -]?\d|(?i:spec section)`)
	ruleLine  = regexp.MustCompile(`^([a-z][a-z0-9-]*):`)
	namedTest = regexp.MustCompile("`(Test[A-Za-z0-9_]+)`")
)

func readDoc(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(repoRoot, name)) //nolint:gosec // fixed names under the repo
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// makeTargets lists the targets named as `make <target>` inside code spans and fenced blocks; prose such as "make sure"
// is outside them and ignored.
func makeTargets(doc string) []string {
	seen := map[string]bool{}
	var out []string
	for _, span := range codeSpan.FindAllString(doc, -1) {
		for _, m := range makeWord.FindAllStringSubmatch(span, -1) {
			if !seen[m[1]] {
				seen[m[1]] = true
				out = append(out, m[1])
			}
		}
	}
	return out
}

func TestReadme_MakeTargetsIgnoreProse(t *testing.T) {
	doc := "Please make sure it runs and make a funded card.\n`make up` then `PW_HEADED=1 make test-ui`.\n```sh\nmake demo\n```\n"
	got := strings.Join(makeTargets(doc), ",")
	if got != "up,test-ui,demo" {
		t.Fatalf("targets = %q, want up,test-ui,demo", got)
	}
}

// makefileTargets asks make for its rule database without running any recipe: `make -n` is not enough, because make
// runs a recipe line that contains $(MAKE) even under -n, and test-e2e's line starts a Compose stack. Naming a target
// that does not exist stops make with an error after it has printed the database.
func makefileTargets(t *testing.T) map[string]bool {
	t.Helper()
	cmd := exec.Command("make", "-pqRr", "-f", "Makefile", "no-such-target")
	cmd.Dir = repoRoot
	out, _ := cmd.Output() // exits 2 by design
	targets := map[string]bool{}
	lines := strings.Split(string(out), "\n")
	for i, l := range lines {
		if m := ruleLine.FindStringSubmatch(l); m != nil && (i == 0 || lines[i-1] != "# Not a target:") {
			targets[m[1]] = true
		}
	}
	if !targets["test"] {
		t.Fatalf("make's rule database lists no `test` target; got %d targets", len(targets))
	}
	return targets
}

func TestReadme_MakeTargetsExist(t *testing.T) {
	if _, err := exec.LookPath("make"); err != nil {
		t.Skip("make is not on PATH")
	}
	real := makefileTargets(t)
	for _, name := range productDocs {
		named := makeTargets(readDoc(t, name))
		if len(named) == 0 {
			t.Fatalf("%s names no make target", name)
		}
		for _, target := range named {
			if !real[target] {
				t.Errorf("%s names `make %s`, which the Makefile does not define", name, target)
			}
		}
	}
}

// The log scan skips when SHOP3_E2E_COMPOSE_PROJECT is unset, so a cross-app run that leaves it out passes without
// scanning anything. `make -n` prints the recipe without running it (it has no $(MAKE) line).
func TestMakefile_CrossAppSetsComposeProject(t *testing.T) {
	if _, err := exec.LookPath("make"); err != nil {
		t.Skip("make is not on PATH")
	}
	cmd := exec.Command("make", "-n", "test-cross-app")
	cmd.Dir = repoRoot
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("make -n test-cross-app: %v", err)
	}
	const want = "SHOP3_E2E_COMPOSE_PROJECT=${SHOP3_E2E_COMPOSE_PROJECT:-shop3} go test -tags e2e"
	if !strings.Contains(string(out), want) {
		t.Fatalf("the scan's go test command does not set the compose project; want %q in:\n%s", want, out)
	}
}

func TestReadme_NoSpecIDsPatternFindsThem(t *testing.T) {
	for _, bad := range []string{"see FR-SHP-12", "per AD7", "AD 7", "spec section 5", "Spec Section 5"} {
		if !specIDs.MatchString(bad) {
			t.Errorf("%q should match", bad)
		}
	}
	for _, ok := range []string{"ADR 0040 says", "P1 to P6, B1 to B5", "add the key", "a spec is private"} {
		if specIDs.MatchString(ok) {
			t.Errorf("%q should not match", ok)
		}
	}
}

func TestReadme_NoSpecIDs(t *testing.T) {
	for _, name := range append([]string{"docs/acceptance.md"}, productDocs...) {
		for i, line := range strings.Split(readDoc(t, name), "\n") {
			if m := specIDs.FindString(line); m != "" {
				t.Errorf("%s:%d cites %q; public docs cite no spec IDs", name, i+1, m)
			}
		}
	}
}

func TestReadme_DemoScript(t *testing.T) {
	doc := readDoc(t, "docs/development.md")
	for _, want := range []string{
		"## Demo script",
		"`make test-ui`",
		"`make demo`",
		"The hosted URL and the demo video are not in this repository",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("docs/development.md lacks %q", want)
		}
	}
}

// TestAcceptance_NamedTestsExist: a test name written in the acceptance table must be a real Go test, so a rename
// cannot leave the table citing a test that is gone.
func TestAcceptance_NamedTestsExist(t *testing.T) {
	names := namedTest.FindAllStringSubmatch(readDoc(t, "docs/acceptance.md"), -1)
	if len(names) == 0 {
		t.Fatal("docs/acceptance.md names no test")
	}
	var sources []string
	err := filepath.WalkDir(repoRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "node_modules" || d.Name() == ".git") {
			return fs.SkipDir
		}
		if strings.HasSuffix(path, "_test.go") {
			raw, rerr := os.ReadFile(path) //nolint:gosec // walking the repo's own tree
			if rerr != nil {
				return rerr
			}
			sources = append(sources, string(raw))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(sources, "\n")
	for _, m := range names {
		if !strings.Contains(all, "func "+m[1]+"(") {
			t.Errorf("docs/acceptance.md names %s, which is not a test in the repo", m[1])
		}
	}
}

func TestAcceptance_B4AndB5Pass(t *testing.T) {
	lines := strings.Split(readDoc(t, "docs/acceptance.md"), "\n")
	for _, id := range []string{"B4", "B5"} {
		found := false
		for _, l := range lines {
			if strings.HasPrefix(l, "| "+id+" | passes |") {
				found = true
			}
		}
		if !found {
			t.Errorf("docs/acceptance.md has no status row `| %s | passes |`", id)
		}
	}
}
