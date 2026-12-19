package pilot

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/jhzhfree/eac/internal/contract"
)

type alertClient struct {
	backend *Backend
	token   string
}

func (a *App) RegisterAlertmanager(endpoint, network, file string) error {
	if a.Backend.Environment == "test" && endpoint == "http://alertmanager:9093" && file == "" {
		a.manager = &alertClient{backend: &Backend{Endpoint: endpoint, client: &http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}}
		return nil
	}
	b, e := pinnedHTTPS(endpoint, network, false)
	if e != nil || !filepath.IsAbs(file) {
		return invalid
	}
	a.manager = &alertClient{b, file}
	return nil
}

func (c *alertClient) call(ctx context.Context, method, path string, in, out any) error {
	var raw []byte
	if in != nil {
		raw, _ = json.Marshal(in)
	}
	req, e := http.NewRequestWithContext(ctx, method, c.backend.Endpoint+"/api/v2/"+path, bytes.NewReader(raw))
	if e != nil {
		return unavailable
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		token, e := tokenFile(c.token)
		if e != nil {
			return unavailable
		}
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, e := c.backend.Execute(req)
	if e != nil {
		return unavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return unavailable
	}
	if out != nil {
		data, e := io.ReadAll(io.LimitReader(resp.Body, 1<<20+1))
		if e != nil || len(data) > 1<<20 || json.Unmarshal(data, out) != nil {
			return unavailable
		}
	}
	return nil
}

type silenceMatcher struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	Regex bool   `json:"isRegex"`
	Equal bool   `json:"isEqual"`
}
type silence struct {
	ID       string           `json:"id,omitempty"`
	Matchers []silenceMatcher `json:"matchers"`
	Starts   time.Time        `json:"startsAt"`
	Ends     time.Time        `json:"endsAt"`
	Creator  string           `json:"createdBy"`
	Comment  string           `json:"comment"`
}

func supportedAlert(name string) bool {
	switch name {
	case "EACLeaseUnhealthy", "EACDeliveryBlocked", "EACScrapeDown", "EACReceiptMismatch":
		return true
	}
	return false
}
func (s silence) managed() string {
	if !strings.HasPrefix(s.Creator, "eac/") || len(s.Matchers) != 2 || !valid(s.ID) || len(s.ID) != 36 || !s.Ends.After(time.Now()) {
		return ""
	}
	var alert string
	var job bool
	for _, m := range s.Matchers {
		if m.Regex || !m.Equal {
			return ""
		}
		if m.Name == "alertname" && supportedAlert(m.Value) {
			alert = m.Value
		}
		if m.Name == "job" && m.Value == "eac" {
			job = true
		}
	}
	if !job {
		return ""
	}
	return alert
}

// The management API accepts exact EAC alert names only. Keep the audit
// intent durable before the external mutation, including ambiguous timeouts.
func (a *App) silences(r *http.Request, u Actor) (M, error) {
	if a.manager == nil || a.scope(u) != "" || u.Role != "operator" && (u.Role != "auditor" || r.Method != "GET") {
		return nil, denied
	}
	ctx := r.Context()
	var b struct {
		ID, Alert, Reason string
		Minutes           int
	}
	if r.Method == "POST" {
		raw, e := io.ReadAll(r.Body)
		if e != nil || !contract.Unique(raw, false) || decode(bytes.NewReader(raw), &b) != nil || strings.TrimSpace(b.Reason) == "" || len(b.Reason) > 160 {
			return nil, invalid
		}
		if b.ID == "" {
			if !supportedAlert(b.Alert) || b.Minutes < 1 || b.Minutes > 120 {
				return nil, invalid
			}
			start := time.Now().UTC()
			row := silence{Creator: "eac/" + digest(u.ID)[:16], Comment: b.Reason, Starts: start, Ends: start.Add(time.Duration(b.Minutes) * time.Minute), Matchers: []silenceMatcher{{"job", "eac", false, true}, {"alertname", b.Alert, false, true}}}
			if a.event(ctx, u.ID, "silence.request", b.Alert, M{"minutes": b.Minutes, "reason": b.Reason}) != nil {
				return nil, unavailable
			}
			var out struct {
				ID string `json:"silenceID"`
			}
			if a.manager.call(ctx, "POST", "silences", row, &out) != nil || len(out.ID) != 36 || !valid(out.ID) {
				return nil, unavailable
			}
			if a.event(ctx, u.ID, "silence.created", out.ID, M{"alert": b.Alert}) != nil {
				return nil, unavailable
			}
			return M{"id": out.ID}, nil
		}
		if b.Alert != "" || b.Minutes != 0 || !valid(b.ID) || len(b.ID) != 36 {
			return nil, invalid
		}
	}
	var rows []silence
	if a.manager.call(ctx, "GET", "silences?filter=job%3Deac", nil, &rows) != nil {
		return nil, unavailable
	}
	items := []M{}
	for _, row := range rows {
		name := row.managed()
		if name == "" {
			continue
		}
		if b.ID == row.ID {
			if a.event(ctx, u.ID, "silence.expire.request", row.ID, M{"reason": b.Reason, "alert": name}) != nil {
				return nil, unavailable
			}
			if a.manager.call(ctx, "DELETE", "silence/"+row.ID, nil, nil) != nil {
				return nil, unavailable
			}
			if a.event(ctx, u.ID, "silence.expired", row.ID, M{"alert": name}) != nil {
				return nil, unavailable
			}
			return M{"expired": true}, nil
		}
		items = append(items, M{"id": row.ID, "alert": name, "endsAt": row.Ends, "reason": row.Comment})
	}
	if b.ID != "" {
		return nil, conflict
	}
	return M{"items": items}, nil
}
