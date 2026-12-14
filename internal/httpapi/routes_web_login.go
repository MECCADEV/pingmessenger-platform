package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skip2/go-qrcode"
	"github.com/valyala/fasthttp"
	"os"
	"time"
)

type qrInput struct {
	ID      string `json:"id"`
	Proof   string `json:"proof"`
	Approve *bool  `json:"approve"`
}

func qrSecret() (string, []byte) {
	raw := make([]byte, 32)
	rand.Read(raw)
	hash := sha256.Sum256(raw)
	return base64.RawURLEncoding.EncodeToString(raw), hash[:]
}

func (a *API) webLogin(c *fasthttp.RequestCtx) {
	c.Response.Header.Set("Cache-Control", "no-store")
	fail := func(status int) { writeJSON(c, status, map[string]string{"error": "web_login_unavailable"}) }
	pool, ok := a.db.(*pgxpool.Pool)
	if !ok || pool == nil {
		fail(503)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	action := string(c.Path())
	if action == "/v1/auth/qr/create" {
		allowed, err := a.limiter.Allow(ctx, "qr:"+c.RemoteIP().String(), 60, time.Minute)
		if err != nil || !allowed {
			fail(429)
			return
		}
		browser, bhash := qrSecret()
		scan, shash := qrSecret()
		id := uuid.NewString()
		png, err := renderLoginQR("pingchat://web-login/" + id + "/" + scan)
		if err != nil {
			fail(500)
			return
		}
		var expiry time.Time
		_, err = pool.Exec(ctx, "DELETE FROM web_login_requests WHERE id IN (SELECT id FROM web_login_requests WHERE expires_at < now() LIMIT 100)")
		if err != nil {
			fail(503)
			return
		}
		err = pool.QueryRow(ctx, "INSERT INTO web_login_requests(id,browser_hash,scan_hash) VALUES($1,$2,$3) RETURNING expires_at", id, bhash, shash).Scan(&expiry)
		if err != nil {
			fail(503)
			return
		}
		writeJSON(c, 200, map[string]any{"id": id, "proof": browser, "png": "data:image/png;base64," + base64.StdEncoding.EncodeToString(png), "expiresAt": expiry})
		return
	}
	var input qrInput
	if json.Unmarshal(c.PostBody(), &input) != nil || uuid.Validate(input.ID) != nil {
		fail(400)
		return
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(input.Proof)
	if err != nil || len(raw) != 32 {
		fail(400)
		return
	}
	h := sha256.Sum256(raw)
	var changed bool
	switch action {
	case "/v1/auth/qr/decision":
		_, sid, authenticated := a.authenticated(c)
		if !authenticated {
			fail(401)
			return
		}
		if input.Approve == nil {
			fail(400)
			return
		}
		err = pool.QueryRow(ctx, "SELECT decide_web_login($1,$2,$3,$4)", input.ID, h[:], sid, *input.Approve).Scan(&changed)
	case "/v1/auth/qr/cancel":
		err = pool.QueryRow(ctx, "SELECT cancel_web_login($1,$2)", input.ID, h[:]).Scan(&changed)
	case "/v1/auth/qr/status":
		var state string
		err = pool.QueryRow(ctx, "SELECT CASE WHEN expires_at<=clock_timestamp() THEN 'expired' ELSE state END FROM web_login_requests WHERE id=$1 AND browser_hash=$2", input.ID, h[:]).Scan(&state)
		if err != nil {
			fail(404)
			return
		}
		writeJSON(c, 200, map[string]string{"state": state})
		return
	case "/v1/auth/qr/exchange":
		refresh, hash, err := a.tokens.NewRefresh()
		if err != nil {
			fail(500)
			return
		}
		tx, err := pool.Begin(ctx)
		if err != nil {
			fail(503)
			return
		}
		defer tx.Rollback(ctx)
		var sid, uid string
		err = tx.QueryRow(ctx, "SELECT session_id::text,account_id::text FROM exchange_web_login($1,$2,$3,$4)", input.ID, h[:], hash, time.Now().Add(a.tokens.RefreshTTL())).Scan(&sid, &uid)
		if err != nil {
			fail(409)
			return
		}
		if c.UserValue("shared-web-session") == true {
			_, err = tx.Exec(ctx, "INSERT INTO pingchat_web_signup_cookie(digest,device_session,expires_at) SELECT $1,id,expires_at FROM device_sessions WHERE id=$2", webQRDigest(refresh), sid)
			if err != nil || tx.Commit(ctx) != nil {
				fail(503)
				return
			}
			writeJSON(c, 200, map[string]string{"refresh_token": refresh})
			return
		}
		access, _, err := a.tokens.IssueAccess(uid, sid)
		if err != nil || tx.Commit(ctx) != nil {
			fail(503)
			return
		}
		writeJSON(c, 200, map[string]string{"access_token": access, "refresh_token": refresh, "session_id": sid})
		return
	default:
		fail(404)
		return
	}
	if err != nil || !changed {
		fail(409)
		return
	}
	writeJSON(c, 200, map[string]bool{"ok": true})
}

func renderLoginQR(payload string) ([]byte, error) {
	if os.Getenv("PINGCHAT_QR_BRAND_QA") == "1" {
		if image, err := brandedQR(payload); err == nil && len(image) < 73000 {
			return image, nil
		}
	}
	return qrcode.Encode(payload, qrcode.Medium, 384)
}
