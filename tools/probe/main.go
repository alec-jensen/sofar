// Command probe measures what SimpleFIN really does (docs/discovery/PROBE.md).
// It is read-only, spends at most 12 requests per run, and takes its credential
// only from the environment variable SIMPLEFIN_ACCESS_URL: it never writes,
// prints or logs it. Raw output stays in ~/.sofar-probe (outside the repo).
//
//	probe snapshot                 one-time measurement
//	probe observe                  one observation (run twice a day for a week or two)
//	probe report                   summarize snapshot and observations as markdown
//	probe fixtures <dir> [seed]    write redacted fixtures from the raw responses
package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/alec-jensen/sofar/internal/netguard"
	"github.com/alec-jensen/sofar/internal/provider/simplefin"
)

func regexpDays() *regexp.Regexp { return regexp.MustCompile(`(\d+)\s*days?`) }

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: probe snapshot | observe | report | fixtures <dir> [seed]")
		os.Exit(2)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "no home directory")
		os.Exit(1)
	}
	dir := filepath.Join(home, ".sofar-probe")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		fmt.Fprintln(os.Stderr, "cannot create", dir)
		os.Exit(1)
	}
	p := &Probe{Home: dir, HTTP: netguard.NewOutboundClient(), Allowed: simplefin.DefaultAllowedHosts, Access: os.Getenv("SIMPLEFIN_ACCESS_URL"), Now: time.Now, Out: os.Stdout, RunCap: 12, Rolling: 20}
	ctx := context.Background()
	switch os.Args[1] {
	case "snapshot":
		f, err := p.Snapshot(ctx)
		if err != nil {
			fmt.Fprintln(os.Stderr, "snapshot stopped:", err)
			os.Exit(1)
		}
		fmt.Printf("snapshot done: %d accounts, %d requests; findings are in %s\n", len(f.Accounts), f.Requests, dir)
	case "observe":
		d, err := p.Observe(ctx)
		if err != nil {
			fmt.Fprintln(os.Stderr, "observe stopped:", err)
			os.Exit(1)
		}
		fmt.Printf("observed: %d new, %d pending posted, %d edits, %d vanished, %d id changes\n", d.New, d.PendingToPost, d.AmountChanged+d.DescChanged, d.Vanished, d.IDChanged)
	case "report":
		s, err := p.Report()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Print(s)
	case "fixtures":
		if len(os.Args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: probe fixtures <dir> [seed]")
			os.Exit(2)
		}
		seed := "sofar-fixtures"
		if len(os.Args) > 3 {
			seed = os.Args[3]
		}
		names, err := p.Fixtures(os.Args[2], seed)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println("wrote", len(names), "redacted fixtures to", os.Args[2], ": review them before committing")
	default:
		fmt.Fprintln(os.Stderr, "unknown command", os.Args[1])
		os.Exit(2)
	}
}
