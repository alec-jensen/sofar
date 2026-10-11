//go:build integration

package api

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestS19_25_PlayAPI(t *testing.T) {
	c := signedIn(t)
	now := time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)
	c.srv.Recompute.Now = func() time.Time { return now }
	c.srv.Play.Now = c.srv.Recompute.Now

	g := c.must("GET", "/api/v1/play", "", 200)
	if g["level"] != "full" {
		t.Fatalf("full by default: %v", g)
	}
	c.must("PUT", "/api/v1/play/settings", `{"level":"off","intensity":2,"tended_week_days":4}`, 200)
	off := c.must("GET", "/api/v1/play", "", 200)
	if off["level"] != "off" || off["grove"] != nil || off["awards"] != nil || off["text"] == "" {
		t.Fatalf("with the grove off, no UI data is returned: %v", off)
	}
	c.must("GET", "/api/v1/play/season/2026-09", "", 404)
	c.must("PUT", "/api/v1/play/settings", `{"level":"loud"}`, 400)
	c.must("PUT", "/api/v1/play/settings", `{"level":"full","intensity":7,"tended_week_days":4}`, 400)
	c.must("PUT", "/api/v1/play/settings", `{"level":"full","intensity":1,"taper":true,"tended_week_days":4,"components":{"quests":false}}`, 200)

	acct := str(c.must("POST", "/api/v1/accounts", `{"name":"checking","kind":"budget"}`, 201)["id"])
	c.seedMonths(acct)
	c.must("POST", "/api/v1/play/settle", `{}`, 200)
	on := c.must("GET", "/api/v1/play", "", 200)
	if on["grove"] == nil || on["quests"] != nil || on["fluency"] == nil {
		t.Fatalf("a part turned off alone stays off: %v", on)
	}
	c.must("GET", "/api/v1/play/season/2026-10", "", 200)
	c.must("GET", "/api/v1/play/season/nope", "", 400)
	code, svg, hdr := c.raw("GET", "/api/v1/play/season/2026-10/image.svg", "")
	if code != 200 || hdr.Get("Content-Type") != "image/svg+xml" || !strings.HasPrefix(string(svg), "<svg") || strings.Contains(string(svg), "$") {
		t.Fatalf("the season image is a picture with no amounts in it: %d %s", code, svg)
	}
	ch := c.must("POST", "/api/v1/play/challenges", `{"title":"a week without takeout"}`, 201)
	c.must("POST", "/api/v1/play/challenges/"+str(ch["kind"])+"/done", `{}`, 200)
	c.must("POST", "/api/v1/play/challenges/own:0/done", `{}`, 404)
	c.must("POST", "/api/v1/play/backfill", `{}`, 400)
	c.must("POST", "/api/v1/play/reset", `{}`, 400)
	c.must("POST", "/api/v1/play/reset", `{"confirm":true}`, 200)
	ex, err := c.srv.Play.Export(context.Background())
	if err != nil || ex["settings"] == nil || ex["awards"] == nil {
		t.Fatalf("export includes play data: %v %v", ex, err)
	}
}
