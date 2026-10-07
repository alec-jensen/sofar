package api

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/alec-jensen/sofar/internal/alerts"
	"github.com/alec-jensen/sofar/internal/httpx"
)

func (s *server) listAlerts(w http.ResponseWriter, r *http.Request) {
	set := s.Alerts.Settings(r.Context())
	out := make([]map[string]any, 0, len(alerts.Catalog))
	for _, d := range alerts.Catalog {
		st := set[d.ID]
		ch := st.Channels
		if ch == nil {
			ch = []string{}
		}
		out = append(out, map[string]any{"id": d.ID, "name": d.Name, "group": d.Group, "severity": int(d.Severity), "unit": d.Unit, "managed": d.Managed,
			"enabled": st.Enabled, "threshold": st.Threshold, "channels": ch, "digest": st.Digest})
	}
	httpx.Respond(w, map[string]any{"alerts": out, "quiet_hours": s.Alerts.QuietHours(r.Context())})
}

func (s *server) putAlert(w http.ResponseWriter, r *http.Request) {
	var in alerts.Settings
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid alert settings.")
		return
	}
	if err := s.Alerts.SetAlert(r.Context(), r.PathValue("id"), in); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "No such alert, or the threshold is negative.")
		return
	}
	s.listAlerts(w, r)
}

func (s *server) putQuietHours(w http.ResponseWriter, r *http.Request) {
	var in alerts.Quiet
	if httpx.Decode(r, &in) != nil || s.Alerts.SetQuietHours(r.Context(), in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Hours are 0 to 23.")
		return
	}
	s.listAlerts(w, r)
}

func (s *server) listChannels(w http.ResponseWriter, r *http.Request) {
	vs, err := s.Alerts.Channels(r.Context())
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "Could not read channels.")
		return
	}
	out := make([]map[string]any, 0, len(vs))
	for _, v := range vs {
		sec := v.SecretsSet
		if sec == nil {
			sec = []string{}
		}
		out = append(out, map[string]any{"name": v.Name, "kind": v.Kind, "options": v.Opts, "secrets_set": sec})
	}
	httpx.Respond(w, map[string]any{"channels": out, "kinds": alerts.Kinds})
}

func (s *server) putChannel(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Kind    string            `json:"kind"`
		Options map[string]string `json:"options"`
	}
	if httpx.Decode(r, &in) != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid channel.")
		return
	}
	if err := s.Alerts.SetChannel(r.Context(), alerts.Config{Kind: in.Kind, Name: r.PathValue("name"), Opts: in.Options}); err != nil {
		if errors.Is(err, alerts.ErrConfig) {
			httpx.Fail(w, http.StatusBadRequest, "invalid_input", "That channel is not set up completely.")
			return
		}
		httpx.Fail(w, http.StatusInternalServerError, "internal", "Could not save the channel.")
		return
	}
	s.listChannels(w, r)
}

func (s *server) deleteChannel(w http.ResponseWriter, r *http.Request) {
	if err := s.Alerts.DeleteChannel(r.Context(), r.PathValue("name")); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "Could not remove the channel.")
		return
	}
	s.listChannels(w, r)
}

func (s *server) testChannel(w http.ResponseWriter, r *http.Request) {
	if err := s.Alerts.Test(r.Context(), r.PathValue("name")); err != nil {
		httpx.Fail(w, http.StatusBadGateway, "channel_failed", "The test message did not go through.")
		return
	}
	httpx.Respond(w, map[string]any{"ok": true})
}

func (s *server) getInbox(w http.ResponseWriter, r *http.Request) {
	rows, err := s.Alerts.Inbox(r.Context(), 100)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "Could not read the inbox.")
		return
	}
	out := make([]map[string]any, 0, len(rows))
	unread := 0
	for _, x := range rows {
		if !x.Read {
			unread++
		}
		del := x.Delivered
		if del == nil {
			del = []string{}
		}
		out = append(out, map[string]any{"id": x.ID, "alert_id": x.AlertID, "title": x.Title, "body": x.Body, "severity": int(x.Severity), "ref": x.Ref,
			"created_at": x.CreatedAt, "read": x.Read, "delivered": del, "held": x.Held})
	}
	httpx.Respond(w, map[string]any{"items": out, "unread": unread})
}

func (s *server) inboxAction(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Invalid id.")
		return
	}
	switch r.PathValue("action") {
	case "read":
		err = s.Alerts.MarkRead(r.Context(), id)
	case "dismiss":
		err = s.Alerts.Dismiss(r.Context(), id)
	case "snooze":
		var in struct {
			Days int `json:"days"`
		}
		if httpx.Decode(r, &in) != nil || in.Days < 1 || in.Days > 90 {
			httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Snooze for 1 to 90 days.")
			return
		}
		err = s.Alerts.Snooze(r.Context(), id, s.Alerts.Now().Add(time.Duration(in.Days)*24*time.Hour))
	default:
		httpx.Fail(w, http.StatusNotFound, "not_found", "No such action.")
		return
	}
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "Could not update the inbox.")
		return
	}
	s.getInbox(w, r)
}

func (s *server) getInsights(w http.ResponseWriter, r *http.Request) {
	feed, err := s.Alerts.Feed(r.Context())
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "Could not read insights.")
		return
	}
	if feed == nil {
		feed = []alerts.Insight{}
	}
	httpx.Respond(w, map[string]any{"insights": feed})
}

func (s *server) insightAction(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Key  string `json:"key"`
		Days int    `json:"days"`
	}
	if httpx.Decode(r, &in) != nil || in.Key == "" {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Which insight?")
		return
	}
	var err error
	switch r.PathValue("action") {
	case "dismiss":
		err = s.Alerts.DismissInsight(r.Context(), in.Key)
	case "snooze":
		if in.Days < 1 || in.Days > 90 {
			httpx.Fail(w, http.StatusBadRequest, "invalid_input", "Snooze for 1 to 90 days.")
			return
		}
		err = s.Alerts.SnoozeInsight(r.Context(), in.Key, s.Alerts.Now().Add(time.Duration(in.Days)*24*time.Hour))
	default:
		httpx.Fail(w, http.StatusNotFound, "not_found", "No such action.")
		return
	}
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "Could not update the insight.")
		return
	}
	s.getInsights(w, r)
}
