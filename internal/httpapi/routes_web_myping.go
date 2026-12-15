package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/fasthttp/router"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/valyala/fasthttp"
	"pingmessenger/internal/ratelimit"
)

const (
	webQRBase            = "/api/pingchat/web/v1"
	webQRSessionCookie   = "__Host-pingchat-web-session"
	webQRSessionLifetime = 12 * time.Hour
)

var webQRKeySyntax = regexp.MustCompile("^[A-Za-z0-9_-]{43}$")
var webSignupName = regexp.MustCompile("^[A-Za-z가-힣ㄱ-ㅎㅏ-ㅣ][A-Za-z0-9_.가-힣ㄱ-ㅎㅏ-ㅣ]{2,29}$")
var webWebID = regexp.MustCompile("^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$")
var webMyPing = regexp.MustCompile("^[0-9]{12}$")
var webRetrySeconds = regexp.MustCompile("^[1-9][0-9]{0,4}$")

type webQRRoutes struct {
	api        *API
	db         *pgxpool.Pool
	origin     string
	gatewayKey string
}

// Signup only: no QR pairing, web password login, or mobile endpoint changes.
// Production always requires the shared limiter, exact origin and gateway secret.
func (a *API) registerWebMyPing(r *router.Router, origin, gatewayKey string, requireRedis bool) {
	u, err := url.Parse(origin)
	db, ok := a.db.(*pgxpool.Pool)
	_, shared := a.limiter.(*ratelimit.RedisLimiter)
	if err != nil || !ok || db == nil || a.limiter == nil || (requireRedis && !shared) ||
		u.Scheme != "https" || u.Hostname() == "" || u.User != nil || origin != ("https://"+u.Host) ||
		(!webQRKeySyntax.MatchString(gatewayKey) && len(webProxyKey()) != 32) || a.termsRequiredVersion == "" {
		return
	}
	w := &webQRRoutes{api: a, db: db, origin: origin, gatewayKey: gatewayKey}
	r.GET(webQRBase+"/capabilities", w.capabilities)
	r.GET(webQRBase+"/session", w.session)
	r.DELETE(webQRBase+"/session", w.logout)
	r.POST(webQRBase+"/auth/signup", w.credentialSignup)
}

func webQRSecret() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}
func webQRDigest(s string) string { b := sha256.Sum256([]byte(s)); return hex.EncodeToString(b[:]) }
func webQRDBContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 3*time.Second)
}
func webQRHeaders(c *fasthttp.RequestCtx) {
	c.Response.Header.Set("Cache-Control", "no-store, private")
	c.Response.Header.Set("Referrer-Policy", "no-referrer")
	c.Response.Header.Set("X-Content-Type-Options", "nosniff")
}
func webQRWriteCookie(c *fasthttp.RequestCtx, name, value string, maxAge int) {
	var k fasthttp.Cookie
	k.SetKey(name)
	k.SetValue(value)
	k.SetPath("/")
	k.SetSecure(true)
	k.SetHTTPOnly(true)
	k.SetSameSite(fasthttp.CookieSameSiteStrictMode)
	if maxAge < 0 {
		k.SetExpire(time.Unix(1, 0).UTC())
		k.SetMaxAge(-1)
	} else {
		k.SetMaxAge(maxAge)
	}
	c.Response.Header.SetCookie(&k)
}
func webQRError(c *fasthttp.RequestCtx, status int, code string) {
	webQRHeaders(c)
	writeJSON(c, status, map[string]string{"code": code})
}

func (w *webQRRoutes) browser(c *fasthttp.RequestCtx, operation string, write bool) bool {
	webQRHeaders(c)
	origin := string(c.Request.Header.Peek("Origin"))
	secret := c.Request.Header.Peek("X-PingChat-Gateway")
	signedPeer, signed := signedQRProxy(c, webProxyKey(), w.origin)
	legacy := len(w.gatewayKey) == 43 && subtle.ConstantTimeCompare(secret, []byte(w.gatewayKey)) == 1
	if (!signed && !legacy) ||
		string(c.Request.Header.Peek("X-PingChat-Web")) != "v1" ||
		(origin != "" && origin != w.origin) || (write && origin != w.origin) ||
		string(c.Request.Header.Peek("Sec-Fetch-Site")) == "cross-site" {
		webQRError(c, 403, "WEB_ORIGIN_REQUIRED")
		return false
	}
	peer := signedPeer
	if !signed {
		peer = net.ParseIP(string(c.Request.Header.Peek("X-PingChat-Client-IP")))
	}
	if peer == nil {
		webQRError(c, 403, "WEB_PEER_REQUIRED")
		return false
	}
	lim := 120
	if operation == "credential-signup" {
		lim = 4
	}
	allowed, err := w.api.allowRateBounded("web-signup-"+operation, "peer:"+peer.String(), peer.String(), lim, lim*3)
	if err != nil {
		webQRError(c, 503, "WEB_AUTH_UNAVAILABLE")
		return false
	}
	if !allowed {
		c.Response.Header.Set("Retry-After", "60")
		webQRError(c, 429, "WEB_AUTH_THROTTLED")
		return false
	}
	return true
}
func (w *webQRRoutes) capabilities(c *fasthttp.RequestCtx) {
	if !w.browser(c, "capabilities", false) {
		return
	}
	writeJSON(c, http.StatusOK, map[string]any{"version": 1, "ready": true, "features": map[string]bool{"webAuth": true, "chats": false, "directTextOnly": false, "qr": os.Getenv("PINGCHAT_QR_ENABLED") == "true"}})
}
func webMyPingNativeCall(parent *fasthttp.RequestCtx, route string, dto any, handle fasthttp.RequestHandler) (int, []byte, string) {
	requestBody, err := json.Marshal(dto)
	if err != nil {
		return 500, nil, ""
	}
	var req fasthttp.Request
	req.SetRequestURI(route)
	req.Header.SetMethod("POST")
	req.Header.SetContentType("application/json")
	req.SetBody(requestBody)
	var child fasthttp.RequestCtx
	child.Init(&req, parent.RemoteAddr(), nil)
	handle(&child)
	result := append([]byte(nil), child.Response.Body()...)
	retry := string(child.Response.Header.Peek("Retry-After"))
	return child.Response.StatusCode(), result, retry
}

func webCredentialFailure(c *fasthttp.RequestCtx, status int, retry string) {
	if status == 429 {
		if webRetrySeconds.MatchString(retry) {
			c.Response.Header.Set("Retry-After", retry)
		}
		webQRError(c, 429, "WEB_AUTH_THROTTLED")
		return
	}
	switch status {
	case 401, 403:
		webQRError(c, 401, "WEB_AUTH_REJECTED")
	case 409:
		webQRError(c, 409, "WEB_SIGNUP_UNAVAILABLE")
	case 400, 422:
		webQRError(c, 422, "WEB_AUTH_INVALID")
	default:
		webQRError(c, 503, "WEB_AUTH_UNAVAILABLE")
	}
}

func (w *webQRRoutes) credentialSignup(c *fasthttp.RequestCtx) {
	if !w.browser(c, "credential-signup", true) {
		return
	}
	var q struct {
		Username string `json:"username" validate:"required,min=3,max=30"`
		Password string `json:"password" validate:"required,min=8,max=256"`
		Terms    bool   `json:"acceptTerms"`
	}
	if len(c.PostBody()) > 2048 || w.api.DecodeAndValidate(c, &q) != nil || !q.Terms ||
		!webSignupName.MatchString(q.Username) || w.api.termsRequiredVersion == "" {
		webQRError(c, 422, "WEB_AUTH_INVALID")
		return
	}
	d, e := webQRSecret()
	if e != nil {
		webQRError(c, 503, "WEB_AUTH_UNAVAILABLE")
		return
	}
	status, body, retry := webMyPingNativeCall(c, "/v1/auth/signup", signupRequest{
		Username: q.Username, Nickname: q.Username, Password: q.Password,
		PlatformID: "web", DeviceName: "PingChat Web", DeviceID: d, TermsVersion: w.api.termsRequiredVersion,
	}, w.api.signup)
	if status != 201 {
		webCredentialFailure(c, status, retry)
		return
	}
	w.finishCredential(c, body, d)
}

func (w *webQRRoutes) finishCredential(c *fasthttp.RequestCtx, native []byte, device string) {
	var s struct {
		Access  string `json:"access_token"`
		Session string `json:"session_id"`
	}
	if json.Unmarshal(native, &s) != nil || s.Access == "" {
		webQRError(c, 503, "WEB_AUTH_UNAVAILABLE")
		return
	}
	claims, e := w.api.tokens.VerifyAccess(s.Access)
	id, _ := claims["sid"].(string)
	user, _ := claims["sub"].(string)
	if e != nil || !webWebID.MatchString(id) || !webWebID.MatchString(user) || s.Session != id {
		webQRError(c, 503, "WEB_AUTH_UNAVAILABLE")
		return
	}
	dead, e1 := webQRSecret()
	raw, e2 := webQRSecret()
	if e1 != nil || e2 != nil {
		webQRError(c, 503, "WEB_AUTH_UNAVAILABLE")
		return
	}
	dbctx, stop := webQRDBContext()
	defer stop()
	var myPing string
	e = w.db.QueryRow(dbctx, `WITH web_device AS (
        UPDATE device_sessions s SET platform_id='web-signup',refresh_token_hash=$1,
            expires_at=now()+($2 * interval '1 second')
        FROM users u WHERE s.id=$3::uuid AND s.user_id=$4::uuid AND s.device_id=$5
            AND s.platform_id='web' AND s.revoked_at IS NULL AND s.expires_at>now()
            AND u.id=s.user_id AND u.status='active' AND u.deleted_at IS NULL
        RETURNING s.id,s.expires_at,u.ping_id
      ), inserted AS (
        INSERT INTO pingchat_web_signup_cookie(digest,device_session,expires_at)
        SELECT $6,id,expires_at FROM web_device RETURNING device_session
      )
      SELECT w.ping_id FROM web_device w JOIN inserted i ON i.device_session=w.id`, webQRDigest(dead), int64(webQRSessionLifetime/time.Second), id, user, device, webQRDigest(raw)).Scan(&myPing)
	if e != nil || !webMyPing.MatchString(myPing) {
		webQRError(c, 503, "WEB_AUTH_UNAVAILABLE")
		return
	}
	webQRWriteCookie(c, webQRSessionCookie, raw, int(webQRSessionLifetime/time.Second))
	writeJSON(c, http.StatusOK, map[string]string{"state": "signed-in", "myPing": myPing})
}
func (w *webQRRoutes) session(c *fasthttp.RequestCtx) {
	if !w.browser(c, "session", false) {
		return
	}
	v := string(c.Request.Header.Cookie(webQRSessionCookie))
	if !webQRKeySyntax.MatchString(v) {
		webQRError(c, 401, "WEB_SESSION_REQUIRED")
		return
	}
	dbctx, stop := webQRDBContext()
	defer stop()
	var id, name string
	err := w.db.QueryRow(dbctx, `SELECT u.id::text,COALESCE(NULLIF(u.nickname,''),u.username::text)
      FROM pingchat_web_signup_cookie k JOIN device_sessions s ON s.id=k.device_session JOIN users u ON u.id=s.user_id
      WHERE k.digest=$1 AND k.expires_at>now() AND s.platform_id IN ('web-signup','web') AND
      s.revoked_at IS NULL AND s.expires_at>now() AND u.status='active' AND u.deleted_at IS NULL`,
		webQRDigest(v)).Scan(&id, &name)
	if errors.Is(err, pgx.ErrNoRows) {
		webQRError(c, 401, "WEB_SESSION_REQUIRED")
		return
	}
	if err != nil {
		webQRError(c, 503, "WEB_AUTH_UNAVAILABLE")
		return
	}
	writeJSON(c, http.StatusOK, map[string]any{"authenticated": true, "user": map[string]string{"id": id, "displayName": strings.TrimSpace(name)}})
}
func (w *webQRRoutes) logout(c *fasthttp.RequestCtx) {
	if !w.browser(c, "logout", true) {
		return
	}
	v := string(c.Request.Header.Cookie(webQRSessionCookie))
	if webQRKeySyntax.MatchString(v) {
		dbctx, stop := webQRDBContext()
		defer stop()
		_, err := w.db.Exec(dbctx, `WITH removed AS (
            DELETE FROM pingchat_web_signup_cookie WHERE digest=$1 RETURNING device_session)
            UPDATE device_sessions SET revoked_at=now()
            WHERE id IN (SELECT device_session FROM removed) AND revoked_at IS NULL AND platform_id IN ('web-signup','web')`, webQRDigest(v))
		if err != nil {
			webQRError(c, 503, "WEB_AUTH_UNAVAILABLE")
			return
		}
	}
	webQRWriteCookie(c, webQRSessionCookie, "", -1)
	c.SetStatusCode(http.StatusNoContent)
}

func webProxyKey() []byte {
	key, _ := hex.DecodeString(os.Getenv("PINGCHAT_WEB_PROXY_KEY"))
	return key
}
