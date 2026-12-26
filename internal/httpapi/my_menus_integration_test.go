package httpapi

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/valyala/fasthttp"
	"pingmessenger/internal/auth"
	"pingmessenger/internal/calls"
)

func TestMyMenusAccountIsolation(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not configured")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	ids := []string{uuid.NewString(), uuid.NewString()}
	tokens := auth.NewTokenManager(strings.Repeat("t", 40), "menu-test", time.Hour, time.Hour)
	api := New(pool, nil, nil, nil, "", tokens, nil, nil, "", "")
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, "DELETE FROM communities WHERE created_by=ANY($1::uuid[])", ids)
		_, _ = pool.Exec(ctx, "DELETE FROM users WHERE id=ANY($1::uuid[])", ids)
	})
	var headers []string
	for _, id := range ids {
		_, err = pool.Exec(ctx, `INSERT INTO users(id,username,password_hash,status,openim_user_id)
    VALUES($1,$2,'test','active',$3)`, id, "menu-"+id, "im-"+id)
		if err != nil {
			t.Fatal(err)
		}
		var session string
		err = pool.QueryRow(ctx, `INSERT INTO device_sessions(user_id,refresh_token_hash,platform_id,expires_at)
   VALUES($1,$2,'android',now()+interval '1 hour') RETURNING id::text`, id, uuid.NewString()).Scan(&session)
		if err != nil {
			t.Fatal(err)
		}
		token, _, err := tokens.IssueAccess(id, session)
		if err != nil {
			t.Fatal(err)
		}
		headers = append(headers, "Bearer "+token)
	}
	call := func(handler fasthttp.RequestHandler, user int, payload, community string, want int) string {
		t.Helper()
		req := &fasthttp.RequestCtx{}
		req.Request.Header.Set("Authorization", headers[user])
		req.Request.Header.SetContentType("application/json")
		req.Request.SetBodyString(payload)
		if community != "" {
			req.SetUserValue("communityID", community)
		}
		handler(req)
		if req.Response.StatusCode() != want {
			t.Fatalf("status %d, expected %d", req.Response.StatusCode(), want)
		}
		return string(req.Response.Body())
	}
	id, err := calls.NewRepository(pool).CreateCommunity(ctx, ids[0], "My room")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(call(api.myCommunities, 0, "", "", 200), id) || strings.Contains(call(api.myCommunities, 1, "", "", 200), id) {
		t.Fatal("membership filter failed")
	}
	call(api.myCommunities, 1, "", id, 404)
	call(api.myCommunities, 0, "", id, 200)
	call(api.createMyPing, 0, `{"title":"Ping","description":"owner only","expiry_hours":0}`, "", 422)
	call(api.createMyPing, 0, `{"title":"Ping","description":"owner only","expiry_hours":1}`, "", 201)
	if !strings.Contains(call(api.myPings, 0, "", "", 200), "owner only") || strings.Contains(call(api.myPings, 1, "", "", 200), "owner only") {
		t.Fatal("owner filter failed")
	}
	_, err = pool.Exec(ctx, "UPDATE my_pings SET expires_at=now() WHERE user_id=$1", ids[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(call(api.myPings, 0, "", "", 200), "owner only") {
		t.Fatal("expired ping returned")
	}
}
