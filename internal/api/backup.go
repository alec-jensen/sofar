package api

import (
	"bytes"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"

	"github.com/alec-jensen/sofar/internal/backup"
	"github.com/alec-jensen/sofar/internal/httpx"
)

// maxRestoreBody is the request size for restoring a backup (base64 of the archive).
const maxRestoreBody = 400 << 20

// wipePhrase is typed by the owner to confirm wiping everything: the one place the app asks before deleting.
const wipePhrase = "wipe everything"

func (s *server) exportTransactions(w http.ResponseWriter, r *http.Request) {
	if !s.stepUp(w, r) {
		return
	}
	q := r.URL.Query()
	rows, err := backup.Transactions(r.Context(), s.DB, backup.Filter{From: q.Get("from"), To: q.Get("to"), AccountID: q.Get("account_id")})
	if err != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Those export filters are not valid.")
		return
	}
	var buf bytes.Buffer
	var ctype, ext string
	switch q.Get("format") {
	case "", "csv":
		ctype, ext = "text/csv; charset=utf-8", "csv"
		err = backup.CSV(&buf, rows)
	case "json":
		ctype, ext = "application/json", "json"
		err = backup.JSON(r.Context(), s.DB, &buf, rows)
	case "ofx":
		ctype, ext = "application/x-ofx", "ofx"
		err = backup.OFX(&buf, rows)
	default:
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Choose csv, json or ofx.")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Disposition", `attachment; filename="sofar-transactions.`+ext+`"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	w.Write(buf.Bytes())
}

func (s *server) backupDownload(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Passphrase string `json:"passphrase"`
	}
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Send a passphrase.")
		return
	}
	if !s.stepUp(w, r) {
		return
	}
	data, err := s.Backup.Create(r.Context(), in.Passphrase)
	if err != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", cleanMessage(err))
		return
	}
	s.Auth.Audit(r.Context(), "owner", "backup_downloaded", nil)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+backup.FileName(s.Backup.Now())+`"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	w.Write(data)
}

func (s *server) backupRestore(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Passphrase string `json:"passphrase"`
		Data       string `json:"data"` // base64 of the archive
	}
	if httpx.Decode(r, &in) != nil || in.Data == "" {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Send the backup and its passphrase.")
		return
	}
	if !s.stepUp(w, r) {
		return
	}
	raw, err := base64.StdEncoding.DecodeString(in.Data)
	if err != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "That backup could not be read.")
		return
	}
	rd, err := backup.NewReader(bytes.NewReader(raw), in.Passphrase)
	if err != nil {
		httpx.Fail(w, http.StatusBadRequest, "backup_unreadable", cleanMessage(err))
		return
	}
	hash, err := backup.Restore(r.Context(), s.DB, rd)
	switch {
	case errors.Is(err, backup.ErrNotEmpty):
		httpx.Fail(w, http.StatusConflict, "not_empty", "This instance already has data. Wipe it first if you want to restore.")
		return
	case err != nil:
		httpx.Fail(w, http.StatusBadRequest, "backup_unreadable", cleanMessage(err))
		return
	}
	if _, err = s.Recompute.RecomputeAll(r.Context()); err != nil {
		s.fail(w, err)
		return
	}
	s.Auth.Audit(r.Context(), "owner", "backup_restored", nil)
	httpx.Respond(w, map[string]any{"ok": true, "state_hash": hash, "turned_off": backup.QuietedAfterRestore})
}

func (s *server) getBackupSchedule(w http.ResponseWriter, r *http.Request) {
	v, err := s.Backup.Get(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	httpx.Respond(w, v)
}

func (s *server) putBackupSchedule(w http.ResponseWriter, r *http.Request) {
	var in backup.Schedule
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid schedule.")
		return
	}
	if !s.stepUp(w, r) {
		return
	}
	v, err := s.Backup.Set(r.Context(), in)
	if err != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", cleanMessage(err))
		return
	}
	s.Auth.Audit(r.Context(), "owner", "backup_schedule_changed", map[string]any{"enabled": in.Enabled, "kind": in.Target.Kind})
	httpx.Respond(w, v)
}

func (s *server) runBackup(w http.ResponseWriter, r *http.Request) {
	v, err := s.Backup.Run(r.Context())
	if err != nil {
		if v.LastNote != "" {
			httpx.Fail(w, http.StatusBadGateway, "backup_failed", strings.TrimPrefix(err.Error(), "backup: "))
			return
		}
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", cleanMessage(err))
		return
	}
	httpx.Respond(w, v)
}

func (s *server) wipeAll(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Confirm string `json:"confirm"`
	}
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Type the confirmation phrase.")
		return
	}
	if !s.stepUp(w, r) {
		return
	}
	if strings.TrimSpace(in.Confirm) != wipePhrase {
		httpx.Fail(w, http.StatusBadRequest, "confirmation_required", `Type "`+wipePhrase+`" to confirm.`)
		return
	}
	s.Auth.Audit(r.Context(), "owner", "wipe_all", nil)
	if err := backup.Wipe(r.Context(), s.DB); err != nil {
		s.fail(w, err)
		return
	}
	httpx.Respond(w, map[string]any{"ok": true})
}
