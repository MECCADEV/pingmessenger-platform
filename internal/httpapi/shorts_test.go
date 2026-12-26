package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/textproto"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-playground/validator/v10"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/valyala/fasthttp"
	"pingmessenger/internal/auth"
	"pingmessenger/internal/openim"
	"pingmessenger/internal/ratelimit"
)

type shortFriends struct {
	openim.Client
	friends map[string][]string
	blocked bool
}

func (s *shortFriends) ListFriendIDs(_ context.Context, req *openim.ListFriendIDsRequest) ([]string, error) {
	return s.friends[req.UserID], nil
}
func (s *shortFriends) IsBlocked(context.Context, string, string) (bool, error) {
	return s.blocked, nil
}

func TestShortLifecycle(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("local database not configured")
	}
	dbctx := context.Background()
	pool, err := pgxpool.New(dbctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	friends := &shortFriends{friends: map[string][]string{}}
	tokens := auth.NewTokenManager(strings.Repeat("q", 40), "short-test", time.Hour, time.Hour)
	api := &API{shortsDB: pool, users: auth.NewUserRepository(pool), tokens: tokens, openIM: friends, limiter: ratelimit.NewLocal(), validate: validator.New()}
	users := map[string]string{}
	for _, role := range []string{"owner", "friend", "other"} {
		id, sid := uuid.NewString(), uuid.NewString()
		_, err = pool.Exec(dbctx, "INSERT INTO users(id,username,password_hash,openim_user_id,status) VALUES($1,$2,'fixture',$3,'active')", id, id, role)
		if err != nil {
			t.Fatal(err)
		}
		_, err = pool.Exec(dbctx, "INSERT INTO device_sessions(id,user_id,refresh_token_hash,platform_id,expires_at) VALUES($1,$2,$3,'test',now()+interval '1 hour')", sid, id, uuid.NewString())
		if err != nil {
			t.Fatal(err)
		}
		token, _, err := tokens.IssueAccess(id, sid)
		if err != nil {
			t.Fatal(err)
		}
		users[role] = token
	}
	friends.friends["friend"] = []string{"owner"}
	request := func(role string) *fasthttp.RequestCtx {
		ctx := &fasthttp.RequestCtx{}
		ctx.Request.Header.Set("Authorization", "Bearer "+users[role])
		return ctx
	}
	video := []byte("0000ftypisom")
	publish := func(audience, key string, body []byte, expected int) string {
		ctx := request("owner")
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		_ = w.WriteField("audience", audience)
		_ = w.WriteField("caption", "short")
		media, err := w.CreatePart(textproto.MIMEHeader{"Content-Disposition": {`form-data; name="media"; filename="short.mp4"`}, "Content-Type": {"video/mp4"}})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = media.Write(body)
		_ = w.Close()
		ctx.Request.Header.SetMethod("POST")
		ctx.Request.Header.SetContentType(w.FormDataContentType())
		ctx.Request.Header.Set("Idempotency-Key", key)
		ctx.Request.SetBody(buf.Bytes())
		api.publishShort(ctx)
		if ctx.Response.StatusCode() != expected {
			t.Fatalf("publish status %d", ctx.Response.StatusCode())
		}
		var item shortItem
		_ = json.Unmarshal(ctx.Response.Body(), &item)
		return item.ID
	}
	key := uuid.NewString()
	id := publish("friends", key, video, 201)
	if id == "" || publish("friends", key, video, 201) != id {
		t.Fatal("duplicate creation")
	}
	publish("private", key, video, 409)
	publish("friends", uuid.NewString(), []byte("bad"), 422)
	private := publish("private", uuid.NewString(), video, 201)
	read := func(role, id string, expected int) {
		ctx := request(role)
		ctx.SetUserValue("shortID", id)
		ctx.Request.SetRequestURI("/v1/social/shorts/" + id + "/media")
		api.readShorts(ctx)
		if ctx.Response.StatusCode() != expected {
			t.Fatalf("media status %d", ctx.Response.StatusCode())
		}
		if expected == 200 && !bytes.Equal(ctx.Response.Body(), video) {
			t.Fatal("wrong media")
		}
	}
	read("owner", private, 200)
	read("friend", private, 404)
	read("friend", id, 200)
	read("other", id, 404)
	read("invalid", id, 401)
	ctx := request("friend")
	api.readShorts(ctx)
	var feed struct {
		Items []shortItem `json:"items"`
	}
	if json.Unmarshal(ctx.Response.Body(), &feed) != nil || len(feed.Items) != 1 || feed.Items[0].ID != id || feed.Items[0].Mine {
		t.Fatal("incorrect feed")
	}
	public := publish("public", uuid.NewString(), video, 201)
	read("other", public, 200)
	read("invalid", public, 401)
	ctx = request("other")
	api.readShorts(ctx)
	if json.Unmarshal(ctx.Response.Body(), &feed) != nil || len(feed.Items) != 1 || feed.Items[0].ID != public || feed.Items[0].Audience != "public" {
		t.Fatal("non-friend feed must contain only public clips")
	}
	interact := func(role, method, action, body string, status int) *fasthttp.RequestCtx {
		req := request(role)
		req.SetUserValue("shortID", public)
		req.Request.SetRequestURI("/v1/social/shorts/" + public + "/" + action)
		req.Request.Header.SetMethod(method)
		req.Request.Header.SetContentType("application/json")
		req.Request.Header.Set("Idempotency-Key", uuid.NewString())
		req.Request.SetBodyString(body)
		api.shortInteraction(req)
		if req.Response.StatusCode() != status {
			t.Fatalf("%s %s: got %d", method, action, req.Response.StatusCode())
		}
		return req
	}
	interact("other", "PUT", "like", "", 204)
	interact("other", "POST", "comments", `{"body":"hello"}`, 201)
	reactions := interact("other", "GET", "comments", "", 200)
	var summary struct {
		Likes    int
		Liked    bool
		Comments []momentComment
	}
	if json.Unmarshal(reactions.Response.Body(), &summary) != nil || summary.Likes != 1 || !summary.Liked || len(summary.Comments) != 1 {
		t.Fatal("missing reactions")
	}
	interact("other", "PUT", "audience", `{"audience":"private"}`, 404)
	interact("owner", "PUT", "audience", `{"audience":"private"}`, 204)
	read("other", public, 404)
	interact("other", "GET", "comments", "", 404)
	interact("owner", "PUT", "audience", `{"audience":"public"}`, 204)
	if samples := os.Getenv("SHORT_SAMPLE_DIR"); samples != "" {
		for _, name := range []string{"pingchat-short-1.mp4", "pingchat-short-2.mp4", "pingchat-short-3.mp4"} {
			video, err = os.ReadFile(samples + "/" + name)
			if err != nil {
				t.Fatal(err)
			}
			clip := publish("public", uuid.NewString(), video, 201)
			read("other", clip, 200)
			t.Logf("Sample %s verified: %d bytes", name, len(video))
		}
	}
	friends.blocked = true
	read("other", public, 404)
	interact("other", "GET", "comments", "", 404)
	read("friend", id, 404)
}
