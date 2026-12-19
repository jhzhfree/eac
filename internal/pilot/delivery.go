package pilot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/jhzhfree/eac/internal/contract"
	"github.com/jhzhfree/eac/internal/iam"
)

const deliverySchema = `CREATE TABLE IF NOT EXISTS eac_delivery(
 notice uuid REFERENCES eac_notice(id),channel text NOT NULL,pin text NOT NULL,
 due timestamptz NOT NULL DEFAULT clock_timestamp(), attempts integer NOT NULL DEFAULT 0,
 owner text NOT NULL DEFAULT '', sent timestamptz, PRIMARY KEY(notice,channel));
 -- Pre-upgrade rows may have been quarantined by disaster recovery.
 ALTER TABLE eac_delivery ADD COLUMN IF NOT EXISTS generation bigint NOT NULL DEFAULT 1;
 ALTER TABLE eac_delivery ALTER COLUMN generation SET DEFAULT 0;
 ALTER TABLE eac_delivery ADD COLUMN IF NOT EXISTS confirmation text;
 ALTER TABLE eac_delivery ADD COLUMN IF NOT EXISTS receipt_hash text;
 ALTER TABLE eac_delivery ADD COLUMN IF NOT EXISTS receipt_state text NOT NULL DEFAULT '';
 ALTER TABLE eac_delivery ADD COLUMN IF NOT EXISTS receipt_version bigint NOT NULL DEFAULT 0;
 ALTER TABLE eac_delivery ADD COLUMN IF NOT EXISTS receipt_due timestamptz;
 ALTER TABLE eac_delivery ADD COLUMN IF NOT EXISTS receipt_checked timestamptz;
 CREATE INDEX IF NOT EXISTS eac_receipt_errors ON eac_delivery(receipt_state) WHERE receipt_state IN ('mismatch','unavailable');
 CREATE INDEX IF NOT EXISTS eac_receipt_due ON eac_delivery(receipt_due) WHERE receipt_due IS NOT NULL;
 CREATE UNIQUE INDEX IF NOT EXISTS eac_delivery_receipt ON eac_delivery(channel,receipt_hash) WHERE receipt_hash IS NOT NULL;
 CREATE INDEX IF NOT EXISTS eac_delivery_sent ON eac_delivery(sent DESC) WHERE sent IS NOT NULL;
 CREATE INDEX IF NOT EXISTS eac_delivery_due ON eac_delivery(due) WHERE sent IS NULL;`

type deliveryChannel struct {
	Kind, System, Endpoint, Network, Path, TokenFile string
	ReceiptPath                                      string `json:"receiptPath,omitempty"`
	RequireReceipt                                   bool   `json:"requireReceipt,omitempty"`
	backend                                          *Backend
}

// RegisterChannels restricts delivery to deployment-approved systems and HTTPS
// destinations. Secrets are reread at send time and never enter the outbox.
func (a *App) RegisterChannels(raw string) error {
	var channels map[string]*deliveryChannel
	if !contract.Unique([]byte(raw), false) || decode(strings.NewReader(raw), &channels) != nil || len(channels) > 16 || channels == nil {
		return invalid
	}
	for name, c := range channels {
		if c == nil || !valid(name, c.System) || !filepath.IsAbs(c.TokenFile) {
			return invalid
		}
		switch c.Kind {
		case "webhook":
			if !safeDocumentPath(c.Path) || c.ReceiptPath != "" && (!c.RequireReceipt || !safeDocumentPath(c.ReceiptPath) || c.ReceiptPath == c.Path) {
				return invalid
			}
		case "feishu":
			if c.ReceiptPath != "" || c.RequireReceipt || c.Endpoint != "https://open.feishu.cn" || c.Path != "" {
				return invalid
			}
		default:
			return invalid
		}
		b, e := pinnedHTTPS(c.Endpoint, c.Network, false)
		if e != nil {
			return e
		}
		c.backend = b
	}
	a.channels = channels
	return nil
}

type noticeMessage struct {
	ID       string `json:"id"`
	System   string `json:"system"`
	Tool     string `json:"tool"`
	Kind     string `json:"kind"`
	Previous string `json:"previous"`
	Revision string `json:"revision"`
	Risk     string `json:"risk"`
}

func (c *deliveryChannel) send(ctx context.Context, m noticeMessage) (string, string) {
	token, e := tokenFile(c.TokenFile)
	if e != nil {
		return "", ""
	}
	path := c.Path
	payload, _ := json.Marshal(m)
	if c.Kind == "feishu" {
		if !leaseSuffix.MatchString(token) {
			return "", ""
		}
		path = "/open-apis/bot/v2/hook/" + token
		payload, _ = json.Marshal(M{"msg_type": "text", "content": M{"text": strings.Join([]string{"EAC", m.System, m.Tool, m.Kind, m.Risk, m.Previous, "->", m.Revision, m.ID}, " ")}})
	}
	req, e := http.NewRequestWithContext(ctx, "POST", c.backend.Endpoint+path, bytes.NewReader(payload))
	if e != nil {
		return "", ""
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", m.ID)
	if c.Kind == "webhook" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, e := c.backend.Execute(req)
	if e != nil {
		return "", ""
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", ""
	}
	if c.Kind == "webhook" {
		if !c.RequireReceipt {
			return "http", ""
		}
		return verifyReceipt(resp.Body, m.ID)
	}
	var result struct {
		Code *int `json:"code"`
	}
	data, e := io.ReadAll(io.LimitReader(resp.Body, 4097))
	if e == nil && len(data) <= 4096 && json.Unmarshal(data, &result) == nil && result.Code != nil && *result.Code == 0 {
		return "feishu", ""
	}
	return "", ""
}

func (a *App) deliverOne(ctx context.Context) (bool, error) {
	if e := a.compensateDelivery(ctx); e != nil {
		return false, e
	}
	var msg noticeMessage
	var name, pin string
	owner := iam.ID()
	e := a.DB.QueryRow(ctx, `WITH claim AS (
 SELECT notice,channel FROM eac_delivery WHERE sent IS NULL AND receipt_state IN ('','ready','missing') AND attempts<6 AND due<=clock_timestamp()
 ORDER BY due,notice,channel LIMIT 1 FOR UPDATE SKIP LOCKED)
 UPDATE eac_delivery d SET owner=$1,
 receipt_state=CASE WHEN d.receipt_state IN ('missing','ready') THEN 'checking' ELSE d.receipt_state END,
 receipt_due=CASE WHEN d.receipt_state IN ('missing','ready') THEN clock_timestamp()+interval '30 seconds' ELSE NULL END,
 due=clock_timestamp()+interval '30 seconds',attempts=d.attempts+1
 FROM claim c,eac_notice n WHERE d.notice=c.notice AND d.channel=c.channel AND n.id=d.notice
 RETURNING n.id::text,n.system,n.tool,n.kind,n.previous,n.revision,n.risk,d.channel,d.pin`, owner).Scan(&msg.ID, &msg.System, &msg.Tool, &msg.Kind, &msg.Previous, &msg.Revision, &msg.Risk, &name, &pin)
	if errors.Is(e, pgx.ErrNoRows) {
		return false, nil
	}
	if e != nil {
		return false, unavailable
	}
	ch := a.channels[name]
	var confirmation, receipt string
	if ch != nil && ch.System == msg.System && pin == digest(ch) {
		confirmation, receipt = ch.send(ctx, msg)
	}
	ok := confirmation != ""
	tag, e := a.DB.Exec(ctx, `UPDATE eac_delivery SET sent=CASE WHEN $4 THEN clock_timestamp() ELSE NULL END,
 receipt_due=CASE WHEN receipt_state='checking' THEN clock_timestamp()+CASE WHEN $4 THEN interval '5 minutes' ELSE interval '0' END END,
 confirmation=nullif($5::text,''),receipt_hash=nullif($6::text,''),
 due=clock_timestamp()+CASE WHEN attempts>=6 THEN interval '0' ELSE interval '5 seconds'*(1 << attempts) END,owner=''
 WHERE notice=$1 AND channel=$2 AND owner=$3 AND sent IS NULL`, msg.ID, name, owner, ok, confirmation, receipt)
	if e != nil || tag.RowsAffected() != 1 {
		return false, unavailable
	}
	if !ok {
		log.Print("contract.delivery.failed")
	}
	return true, nil
}

// RunDeliveries processes bounded batches independently of control transactions.
func (a *App) RunDeliveries(ctx context.Context) {
	if len(a.channels) == 0 {
		return
	}
	for _, ch := range a.channels {
		if ch.ReceiptPath != "" {
			done := make(chan struct{})
			go func() { defer close(done); a.runReceiptChecks(ctx) }()
			defer func() { <-done }()
			break
		}
	}
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		for range 16 {
			if !a.openGate(ctx) {
				break
			}
			more, e := a.deliverOne(ctx)
			if e != nil {
				log.Print("contract.delivery.unavailable")
				break
			}
			if !more {
				break
			}
		}
	}
}

// Contract-aware receivers acknowledge an immutable notice ID. Persist only
// a digest of the opaque receipt, never the remote response body.
func verifyReceipt(body io.Reader, id string) (string, string) {
	var ack struct {
		ID        string `json:"id"`
		Receipt   string `json:"receipt"`
		Duplicate bool   `json:"duplicate"`
	}
	data, e := io.ReadAll(io.LimitReader(body, 4097))
	if e != nil || len(data) > 4096 || !contract.Unique(data, false) || decode(bytes.NewReader(data), &ack) != nil || ack.ID != id || !leaseSuffix.MatchString(ack.Receipt) {
		return "", ""
	}
	if ack.Duplicate {
		return "duplicate", iam.Hash(ack.Receipt)
	}
	return "confirmed", iam.Hash(ack.Receipt)
}
