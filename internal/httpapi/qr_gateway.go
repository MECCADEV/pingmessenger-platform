package httpapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/fasthttp/router"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/valyala/fasthttp"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

const pairCookie = "__Host-pingchat-web-pair"
const loginCookie = "__Host-pingchat-web-session"
const webRoot = "/api/pingchat/web/v1"

func registerQR(a *API, r *router.Router) {
	key, err := hex.DecodeString(os.Getenv("PINGCHAT_WEB_PROXY_KEY"))
	origin := os.Getenv("PINGCHAT_WEB_ALLOWED_ORIGIN")
	qa := os.Getenv("PINGCHAT_QR_ISOLATED_QA") == "true"
	if (!qa && os.Getenv("PINGCHAT_QR_ENABLED") != "true") || err != nil || len(key) != 32 || origin == "" {
		return
	}
	r.POST("/v1/auth/qr/decision", a.webLogin)
	handle := func(c *fasthttp.RequestCtx) {
		c.Response.Header.Set("Cache-Control", "no-store")

		reject := func(status int) { writeJSON(c, status, map[string]string{"code": "QR_UNAVAILABLE"}) }
		if _, ok := signedQRProxy(c, key, origin); !ok {
			reject(403)
			return
		}
		path := strings.TrimPrefix(string(c.Path()), webRoot)
		if path == "/capabilities" {
			writeJSON(c, 200, map[string]any{"version": 1, "ready": true, "features": map[string]bool{"qr": true}})
			return
		}
		cookie := func(name, value string, age int) {
			var k fasthttp.Cookie
			k.SetKey(name)
			k.SetValue(value)
			k.SetPath("/")
			k.SetSecure(true)
			k.SetHTTPOnly(true)
			k.SetSameSite(fasthttp.CookieSameSiteStrictMode)
			k.SetMaxAge(age)
			c.Response.Header.SetCookie(&k)
		}
		if path == "/session" {
			raw := string(c.Request.Header.Cookie(loginCookie))
			if len(raw) != 43 {
				reject(401)
				return
			}
			pool := a.db.(*pgxpool.Pool)
			ctx, stop := context.WithTimeout(context.Background(), 3*time.Second)
			defer stop()
			hash := a.tokens.Hash(raw)
			if c.IsDelete() {
				_, err := pool.Exec(ctx, "UPDATE device_sessions SET revoked_at=now() WHERE platform_id='web' AND refresh_token_hash=$1", hash)
				if err != nil {
					reject(503)
					return
				}
				cookie(loginCookie, "", -1)
				c.SetStatusCode(204)
				return
			}
			var id, name string
			err := pool.QueryRow(ctx, "SELECT u.id::text,u.username::text FROM users u JOIN device_sessions s ON s.user_id=u.id WHERE s.refresh_token_hash=$1 AND s.platform_id='web' AND s.revoked_at IS NULL AND s.expires_at>now() AND u.status='active' AND u.deleted_at IS NULL", hash).Scan(&id, &name)
			if err != nil {
				reject(401)
				return
			}
			writeJSON(c, 200, map[string]any{"authenticated": true, "user": map[string]string{"id": id, "displayName": name}})
			return
		}
		action := "create"
		input := qrInput{}
		if path != "/qr" {
			action = "status"
			if c.IsDelete() {
				action = "cancel"
			} else if c.IsPost() {
				action = "exchange"
			}
			id := strings.TrimSuffix(strings.TrimPrefix(path, "/qr/"), "/exchange")
			if len(id) != 43 {
				reject(400)
				return
			}
			input.ID = id[:36]
			input.Proof = string(c.Request.Header.Cookie(pairCookie))
			if len(input.Proof) != 43 || id[36:] != qrSuffix(input.ID) {
				reject(403)
				return
			}
		}
		var inner fasthttp.RequestCtx
		inner.Init(&fasthttp.Request{}, c.RemoteAddr(), nil)
		if !qa {
			inner.SetUserValue("shared-web-session", true)
		}
		inner.Request.SetRequestURI("/v1/auth/qr/" + action)
		inner.Request.Header.SetMethod("POST")
		data, _ := json.Marshal(input)
		inner.Request.SetBody(data)
		a.webLogin(&inner)
		if inner.Response.StatusCode() != 200 {
			reject(inner.Response.StatusCode())
			return
		}
		var result map[string]any
		if json.Unmarshal(inner.Response.Body(), &result) != nil {
			reject(502)
			return
		}
		switch action {
		case "create":
			id := result["id"].(string)
			result["id"] = id + qrSuffix(id)
			cookie(pairCookie, result["proof"].(string), 90)
			delete(result, "proof")
		case "exchange":
			cookie(loginCookie, result["refresh_token"].(string), int(a.tokens.RefreshTTL()/time.Second))
			cookie(pairCookie, "", -1)
			result = map[string]any{"completed": true}
		case "status":
			if result["state"] == "denied" {
				result["state"] = "cancelled"
			}
		case "cancel":
			cookie(pairCookie, "", -1)
		}
		writeJSON(c, 200, result)
	}
	if qa {
		r.GET(webRoot+"/capabilities", handle)
		r.GET(webRoot+"/session", handle)
		r.DELETE(webRoot+"/session", handle)
	}
	r.POST(webRoot+"/qr", handle)
	r.GET(webRoot+"/qr/{id}", handle)
	r.DELETE(webRoot+"/qr/{id}", handle)
	r.POST(webRoot+"/qr/{id}/exchange", handle)
}
func qrSuffix(id string) string {
	digest := sha256.Sum256([]byte(id))
	return hex.EncodeToString(digest[:])[:7]
}

func signedQRProxy(c *fasthttp.RequestCtx, key []byte, origin string) (net.IP, bool) {
	header := func(name string) string { return string(c.Request.Header.Peek(name)) }
	if len(key) != 32 || header("X-PingChat-Web") != "v1" || header("Sec-Fetch-Site") == "cross-site" ||
		((header("Origin") != "" || !c.IsGet()) && header("Origin") != origin) || len(c.URI().QueryString()) != 0 {
		return nil, false
	}
	epoch := header("X-PingChat-Proxy-Time")
	at, err := strconv.ParseInt(epoch, 10, 64)
	now := time.Now().Unix()
	peer := header("X-PingChat-Proxy-Peer")
	ip := net.ParseIP(peer)
	if err != nil || at < now-30 || at > now+30 || ip == nil {
		return nil, false
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(strings.Join([]string{"pingchat-web-v1", epoch, string(c.Method()), string(c.Path()), "", peer}, "\n")))
	signature, err := hex.DecodeString(header("X-PingChat-Proxy-MAC"))
	return ip, err == nil && hmac.Equal(signature, mac.Sum(nil))
}
