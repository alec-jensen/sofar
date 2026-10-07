package archtest

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// S19.15 and S19.16: SimpleFIN is the only live provider, and it sits behind the provider seam. Nothing that holds
// budget math, the ledger or the learning code may know about it, and no second adapter may exist.
func TestS19_15_SimpleFINIsTheOnlyLiveProviderAndSitsBehindTheSeam(t *testing.T) {
	entries, err := os.ReadDir("../provider")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() && e.Name() != "simplefin" {
			t.Errorf("internal/provider/%s is a second provider adapter; sofar is SimpleFIN only (S19.16)", e.Name())
		}
	}
	for _, pkg := range []string{"budget", "money", "civil", "ledger", "ingest", "recompute", "categorize", "rules", "matching", "reimburse", "links", "recurring", "play", "reports", "alerts"} {
		out, err := exec.Command("go", "list", "-deps", "-json", "../"+pkg).Output()
		if err != nil {
			t.Fatalf("go list %s: %v", pkg, err)
		}
		dec := json.NewDecoder(strings.NewReader(string(out)))
		for dec.More() {
			var p struct{ ImportPath string }
			if err = dec.Decode(&p); err != nil {
				t.Fatal(err)
			}
			if strings.HasSuffix(p.ImportPath, "internal/provider/simplefin") {
				t.Errorf("internal/%s depends on the SimpleFIN adapter; it must only see the provider seam (S19.15)", pkg)
			}
		}
	}
}

// S0a: the app's words are lowercase, calm and casual with no exclamation points. This reads every string the web app
// shows (outside tests) and refuses an exclamation point that ends a word in prose.
func TestS0a_WebCopyHasNoExclamationPoints(t *testing.T) {
	re := regexp.MustCompile(`[A-Za-z0-9)]!(?:["'` + "`" + `<. ,]|$)`)
	skip := regexp.MustCompile(`!==|!=|\)!\.|\]!\.|[a-z]!\.`) // not-equal and non-null assertions in code
	err := filepath.Walk("../../web/src", func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !(strings.HasSuffix(path, ".tsx") || strings.HasSuffix(path, ".ts")) || strings.Contains(path, ".test.") {
			return err
		}
		b, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		for i, line := range strings.Split(string(b), "\n") {
			trim := strings.TrimSpace(line)
			if strings.HasPrefix(trim, "//") || strings.HasPrefix(trim, "*") || strings.HasPrefix(trim, "/*") {
				continue
			}
			// look only inside string literals and JSX text
			for _, m := range re.FindAllStringIndex(line, -1) {
				seg := line[m[0]:m[1]]
				if skip.MatchString(line[maxInt(0, m[0]-1):minInt(len(line), m[1]+1)]) || strings.Contains(seg, "!=") {
					continue
				}
				if inQuotes(line, m[0]) {
					t.Errorf("%s:%d has an exclamation point in copy: %s", path, i+1, strings.TrimSpace(line))
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func inQuotes(line string, pos int) bool {
	open := rune(0)
	for i, r := range line {
		if i >= pos {
			break
		}
		switch {
		case open == 0 && (r == '"' || r == '\'' || r == '`'):
			open = r
		case open != 0 && r == open:
			open = 0
		}
	}
	return open != 0
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
