package httpapi

import (
	"context"
	"github.com/fasthttp/router"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/valyala/fasthttp"
	"net"
	"os"
	"os/exec"
	"pingmessenger/internal/auth"
	"testing"
	"time"
)

func TestQRIsolatedGateway(t *testing.T) {
	if os.Getenv("QR_LOCAL_TEST") != "1" {
		t.Skip("requires isolated PGlite fixture")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, "postgres://postgres@127.0.0.1:55487/postgres?sslmode=disable&pool_max_conns=1&default_query_exec_mode=simple_protocol")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var uid, sid string
	err = pool.QueryRow(ctx, "SELECT user_id::text,id::text FROM device_sessions WHERE platform_id='android'").Scan(&uid, &sid)
	if err != nil {
		t.Fatal(err)
	}
	secret, _, _ := auth.NewTokenManager("fixture", "test", time.Minute, time.Hour).NewRefresh()
	tokens := auth.NewTokenManager(secret, "fixture", 10*time.Minute, time.Hour)
	access, _, err := tokens.IssueAccess(uid, sid)
	if err != nil {
		t.Fatal(err)
	}
	api := New(pool, nil, nil, nil, "", tokens, nil, nil, "", "")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	handler := api.Router()
	if os.Getenv("QR_SHARED_SESSION_TEST") == "1" {
		r := router.New()
		api.registerAuthRoutes(r)
		api.registerWebMyPing(r, os.Getenv("PINGCHAT_WEB_ALLOWED_ORIGIN"), "", false)
		handler = r.Handler
	}
	server := &fasthttp.Server{Handler: handler}
	go server.Serve(ln)
	defer server.Shutdown()
	script := "browser.mjs"
	if os.Getenv("QR_USB") == "1" {
		script = "usb.mjs"
	}
	cmd := exec.Command("node", "../../tests/qr/"+script)
	cmd.Env = append(os.Environ(), "LOCAL_ENDPOINT=http://"+ln.Addr().String(), "FIXTURE_ACCESS="+access)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v %s", err, out)
	}
	t.Log(string(out))
	if script == "usb.mjs" {
		return
	}
	var expired bool
	err = pool.QueryRow(ctx, "INSERT INTO web_login_requests(browser_hash,scan_hash) VALUES ($1,$2) RETURNING expires_at BETWEEN now()+interval '89 seconds' AND now()+interval '91 seconds'", make([]byte, 32), make([]byte, 32)).Scan(&expired)
	if err != nil || !expired {
		t.Fatal("unexpected TTL", err)
	}
	var id string
	err = pool.QueryRow(ctx, "UPDATE web_login_requests SET expires_at=now()-interval '1 second' WHERE state='pending' RETURNING id::text").Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	var accepted bool
	err = pool.QueryRow(ctx, "SELECT decide_web_login($1,$2,$3,true)", id, make([]byte, 32), sid).Scan(&accepted)
	if err != nil || accepted {
		t.Fatal("expired approval", err)
	}
	t.Log("PASS 90 second TTL and expired approval rejection")
}
