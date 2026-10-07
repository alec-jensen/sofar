package api

import (
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/alec-jensen/sofar/internal/tokens"
)

// A9.9: the routes an API token can reach are an explicit list. A new route is closed to tokens until it is added here
// on purpose, so a bare "write" token can never reach settings, channels, push, receipts' reader, bank connections,
// imports or sync, which can point the server's outbound requests somewhere new.
func TestA9_9_TokenReachableSurfaceIsAnExplicitList(t *testing.T) {
	src, err := os.ReadFile("router.go")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`m\.Handle\("(?:GET|POST|PUT|PATCH|DELETE) /api/v1/([a-z-]+)`)
	segs := map[string]bool{}
	for _, m := range re.FindAllStringSubmatch(string(src), -1) {
		segs[m[1]] = true
	}
	w := &tokens.Principal{Scopes: []string{"write"}}
	var reach []string
	for s := range segs {
		if w.Allows("POST", "/api/v1/"+s) == nil {
			reach = append(reach, s)
		}
	}
	sort.Strings(reach)
	want := "accounts assets assistant cancel-guide cancellations cash categories categorization category-groups counterparties dashboard debts events forecast glance goals health home inbox insights links mcp months negotiations net-worth orders overspends owed payments pending play preview receivables recurring reports review rollover rules saved-searches scenarios search soft-targets subscriptions tags tax timeline transactions transfers trials trips uncovered years"
	// forecast and timeline are routes under months in some builds; only the ones registered here are compared
	var wantList []string
	for _, s := range strings.Fields(want) {
		if segs[s] {
			wantList = append(wantList, s)
		}
	}
	if strings.Join(reach, " ") != strings.Join(wantList, " ") {
		t.Fatalf("the surface a write token reaches changed:\n got %s\nwant %s", strings.Join(reach, " "), strings.Join(wantList, " "))
	}
	for _, closed := range []string{"alert-channels", "alerts", "connections", "push", "receipts", "settings", "sync", "imports", "debug", "stream", "backup", "wipe", "export", "webhooks", "tokens", "auth"} {
		if w.Allows("PUT", "/api/v1/"+closed+"/x") == nil {
			t.Errorf("%s must be closed to tokens", closed)
		}
	}
}
