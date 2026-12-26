package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/valyala/fasthttp"
	"pingmessenger/internal/auth"
)

func TestAccountRecoveryKeyEndToEnd(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("isolated database required")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	user, session := uuid.NewString(), uuid.NewString()
	original := "fixture-password"
	hash, err := auth.HashPassword(original)
	if err != nil {
		t.Fatal(err)
	}
	var ping string
	if err = pool.QueryRow(ctx, `INSERT INTO users(id,username,password_hash,status) VALUES($1,$2,$3,'active') RETURNING ping_id`, user, "recovery-"+user, hash).Scan(&ping); err != nil {
		t.Fatal(err)
	}
	defer pool.Exec(ctx, "DELETE FROM users WHERE id=$1", user)
	if _, err = pool.Exec(ctx, `INSERT INTO device_sessions(id,user_id,refresh_token_hash,platform_id,expires_at) VALUES($1,$2,$3,'android',now()+interval '1 hour')`, session, user, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	tokens := auth.NewTokenManager(strings.Repeat("t", 40), "key-test", time.Hour, time.Hour)
	access, _, err := tokens.IssueAccess(user, session)
	if err != nil {
		t.Fatal(err)
	}
	api := New(pool, nil, nil, nil, strings.Repeat("s", 40), tokens, nil, nil, "", "")
	router := api.Router()
	post := func(path, token string, data map[string]string, want int) map[string]any {
		t.Helper()
		req := &fasthttp.RequestCtx{}
		req.Request.Header.SetMethod(http.MethodPost)
		req.Request.Header.SetContentType("application/json")
		req.Request.SetRequestURI("/v1/auth/account-recovery-key/" + path)
		if token != "" {
			req.Request.Header.Set("Authorization", "Bearer "+token)
		}
		body, _ := json.Marshal(data)
		req.Request.SetBody(body)
		router(req)
		if req.Response.StatusCode() != want {
			t.Fatalf("%s: got %d, want %d", path, req.Response.StatusCode(), want)
		}
		out := map[string]any{}
		if err := json.Unmarshal(req.Response.Body(), &out); err != nil {
			t.Fatal(err)
		}
		if want != 200 && (out["ping_id"] != nil || out["recovery_key"] != nil) {
			t.Fatal("account information leaked")
		}
		return out
	}
	issue := map[string]string{"current_password": original}
	post("issue", "", issue, 401)
	post("issue", access, map[string]string{"current_password": "wrong-password"}, 401)
	first := post("issue", access, issue, 200)["recovery_key"].(string)
	second := post("issue", access, issue, 200)["recovery_key"].(string)
	if len(second) != 39 || first == second {
		t.Fatal("key rotation failed")
	}
	reset := map[string]string{"recovery_key": first, "new_password": "replacement-password"}
	post("reset", "", reset, 401)
	reset["recovery_key"] = second
	result := post("reset", "", reset, 200)
	if result["ping_id"] != ping || result["status"] != "password changed" || result["access_token"] != nil {
		t.Fatal("invalid recovery response")
	}
	post("reset", "", reset, 401)
	post("issue", access, issue, 401)
	account, err := api.users.PasswordLoginByID(ctx, user)
	if err != nil || !auth.VerifyPassword(reset["new_password"], account.PasswordHash) || auth.VerifyPassword(original, account.PasswordHash) || api.users.SessionActive(ctx, user, session) {
		t.Fatal("password or session rotation failed")
	}
}
