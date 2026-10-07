package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/alec-jensen/sofar/internal/recompute"
)

// apiCmd is `sofar api METHOD /path [--data JSON|-]`: a call to a running sofar with an API token (S19.18).
// The token comes from SOFAR_TOKEN or the file named by SOFAR_TOKEN_FILE, never from an argument, so it does not land
// in shell history or the process list. The address comes from SOFAR_URL (default http://127.0.0.1:8080).
func apiCmd(args []string) error {
	return runAPI(args, os.Getenv, os.ReadFile, os.Stdin, os.Stdout, &http.Client{Timeout: 60 * time.Second})
}

func runAPI(args []string, env func(string) string, readFile func(string) ([]byte, error), stdin io.Reader, stdout io.Writer, client *http.Client) error {
	var data string
	var pos []string
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--data" && i+1 < len(args):
			data = args[i+1]
			i++
		case strings.HasPrefix(args[i], "--data="):
			data = strings.TrimPrefix(args[i], "--data=")
		default:
			pos = append(pos, args[i])
		}
	}
	if len(pos) != 2 {
		return errors.New("usage: sofar api METHOD /api/v1/path [--data JSON|-]")
	}
	method, path := strings.ToUpper(pos[0]), pos[1]
	if !strings.HasPrefix(path, "/api/") {
		return errors.New("the path starts with /api/")
	}
	token := strings.TrimSpace(env("SOFAR_TOKEN"))
	if f := strings.TrimSpace(env("SOFAR_TOKEN_FILE")); f != "" {
		b, err := readFile(f)
		if err != nil {
			return errors.New("the token file could not be read")
		}
		token = strings.TrimSpace(string(b))
	}
	if token == "" {
		return errors.New("set SOFAR_TOKEN (or SOFAR_TOKEN_FILE) to an API token made in settings")
	}
	base := strings.TrimRight(env("SOFAR_URL"), "/")
	if base == "" {
		base = "http://127.0.0.1:8080"
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("SOFAR_URL must be a web address")
	}
	if h := u.Hostname(); u.Scheme == "http" && h != "localhost" && h != "127.0.0.1" && h != "::1" {
		return errors.New("SOFAR_URL must use https unless it is this machine, so the token is never sent in the clear")
	}
	var body io.Reader
	if data == "-" {
		b, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	} else if data != "" {
		body = strings.NewReader(data)
	}
	req, err := http.NewRequest(method, base+path, body)
	if err != nil {
		return errors.New("that request could not be built")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := client.Do(req)
	if err != nil {
		return errors.New("could not reach sofar at " + base)
	}
	defer res.Body.Close()
	if _, err = io.Copy(stdout, res.Body); err != nil {
		return err
	}
	if res.StatusCode >= 400 {
		return fmt.Errorf("the server answered %d", res.StatusCode)
	}
	return nil
}

// printReport says which months a full recompute changed and why: the engine version before and after, then each
// headline number that moved. This is a terminal report for the owner, not a log line.
func printReport(w io.Writer, report []recompute.MonthReport) {
	if len(report) == 0 {
		fmt.Fprintln(w, "no month changed")
		return
	}
	fmt.Fprintf(w, "%d month(s) changed\n", len(report))
	for _, m := range report {
		note := ""
		if m.FromEngine != m.ToEngine {
			note = fmt.Sprintf(" (engine %d to %d)", m.FromEngine, m.ToEngine)
		}
		fmt.Fprintf(w, "  %s%s\n", m.Month, note)
		for _, c := range m.Changes {
			fmt.Fprintf(w, "    %s: %s to %s\n", c.Label, c.Then.String(), c.Now.String())
		}
	}
}
