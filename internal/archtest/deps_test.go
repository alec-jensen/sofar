// Package archtest enforces the package dependency rules of docs/architecture.md A4.
package archtest

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
)

const module = "github.com/alec-jensen/sofar/internal/"

// pure packages may import only these internal packages.
var allowed = map[string][]string{
	"money":  {},
	"civil":  {},
	"budget": {"money", "civil"},
	"debt":   {"money", "civil"},
}

func TestA4_PurePackagesImportNothingElseInternal(t *testing.T) {
	for pkg, ok := range allowed {
		out, err := exec.Command("go", "list", "-json", "../"+pkg).Output()
		if err != nil {
			t.Fatalf("go list %s: %v", pkg, err)
		}
		var info struct{ Imports, TestImports []string }
		if err = json.Unmarshal(out, &info); err != nil {
			t.Fatal(err)
		}
		for _, imp := range append(info.Imports, info.TestImports...) {
			if !strings.HasPrefix(imp, module) {
				continue
			}
			name := strings.TrimPrefix(imp, module)
			fine := false
			for _, a := range ok {
				fine = fine || name == a
			}
			if !fine {
				t.Errorf("internal/%s must not import internal/%s (architecture A4)", pkg, name)
			}
		}
	}
}

func TestA4_PurePackagesDoNotDoIO(t *testing.T) {
	banned := []string{"database/sql", "net/http", "os", "io/ioutil", "log"}
	for pkg := range allowed {
		out, err := exec.Command("go", "list", "-json", "../"+pkg).Output()
		if err != nil {
			t.Fatal(err)
		}
		var info struct{ Imports []string }
		if err = json.Unmarshal(out, &info); err != nil {
			t.Fatal(err)
		}
		for _, imp := range info.Imports {
			for _, b := range banned {
				if imp == b {
					t.Errorf("internal/%s imports %s: the engine must be free of I/O", pkg, b)
				}
			}
		}
	}
}

// The grove reads facts through a read-only repository and writes only its own tables (S19.25, A9.11): the play
// core may import money, civil and budget types and nothing that can write the ledger or budget tables.
func TestS19_25_PlayCoreHasNoWritePathsIntoTheBudget(t *testing.T) {
	out, err := exec.Command("go", "list", "-json", "../play").Output()
	if err != nil {
		t.Fatal(err)
	}
	var info struct{ Imports, TestImports []string }
	if err = json.Unmarshal(out, &info); err != nil {
		t.Fatal(err)
	}
	ok := map[string]bool{"money": true, "civil": true, "budget": true}
	for _, imp := range append(info.Imports, info.TestImports...) {
		if !strings.HasPrefix(imp, module) {
			continue
		}
		name := strings.TrimPrefix(imp, module)
		if !ok[name] && name != "play" && !strings.HasPrefix(name, "testkit") && !strings.HasPrefix(name, "play/") {
			t.Errorf("internal/play must not import internal/%s: the grove has no write path into the budget", name)
		}
	}
}

// Nothing in the budget engine or recompute may import the grove: play reads the budget, never the reverse.
func TestS19_25_NothingInTheBudgetPathImportsPlay(t *testing.T) {
	for _, pkg := range []string{"budget", "recompute", "ledger", "links", "budgetcfg", "recurring"} {
		out, err := exec.Command("go", "list", "-json", "../"+pkg).Output()
		if err != nil {
			t.Fatal(err)
		}
		var info struct{ Imports []string }
		json.Unmarshal(out, &info)
		for _, imp := range info.Imports {
			if strings.HasPrefix(imp, module+"play") {
				t.Errorf("internal/%s imports the play layer", pkg)
			}
		}
	}
}
