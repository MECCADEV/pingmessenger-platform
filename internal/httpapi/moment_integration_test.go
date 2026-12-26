package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"mime/multipart"
	"net/textproto"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/valyala/fasthttp"
	"pingmessenger/internal/auth"
)

func TestMomentAlbumSearchAndInteractions(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL missing")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	tokens := auth.NewTokenManager(strings.Repeat("t", 40), "moments", time.Hour, time.Hour)
	friends := &shortFriends{friends: map[string][]string{}}
	api := New(pool, friends, nil, nil, "", tokens, nil, nil, "", "")
	api.objects = &idempotencyTestObjectStore{}
	names := []string{"writer", "reader", "outsider"}
	headers := make([]string, 3)
	for i, name := range names {
		id, sid := uuid.NewString(), uuid.NewString()
		_, err = pool.Exec(ctx, `INSERT INTO users(id,username,password_hash,status,openim_user_id,ping_id,terms_accepted_version,terms_accepted_at)
 VALUES($1,$2,'test','active',$4,$3,'2026-11-10',now())`, id, name, []string{"907123456789", "901234567890", "909876543210"}[i], name)
		if err != nil {
			t.Fatal(err)
		}
		_, err = pool.Exec(ctx, "INSERT INTO device_sessions(id,user_id,refresh_token_hash,platform_id,expires_at) VALUES($1,$2,$3,'android',now()+interval '1 hour')", sid, id, uuid.NewString())
		if err != nil {
			t.Fatal(err)
		}
		token, _, err := tokens.IssueAccess(id, sid)
		if err != nil {
			t.Fatal(err)
		}
		headers[i] = "Bearer " + token
	}
	friends.friends["reader"] = []string{"writer"}
	friends.friends["writer"] = []string{"reader"}
	var story string
	request := func(user int, method string) *fasthttp.RequestCtx {
		req := &fasthttp.RequestCtx{}
		req.Request.Header.Set("Authorization", headers[user])
		req.Request.Header.SetMethod(method)
		req.Request.Header.SetContentType("application/json")
		req.SetUserValue("storyID", story)
		return req
	}
	verify := func(req *fasthttp.RequestCtx, status int) {
		t.Helper()
		if req.Response.StatusCode() != status {
			t.Fatalf("got %d want %d: %s", req.Response.StatusCode(), status, req.Response.Body())
		}
	}
	search := func(query string, status int) string {
		req := request(1, "POST")
		req.Request.SetBodyString(`{"query":"` + query + `"}`)
		api.partialMyPing(req)
		verify(req, status)
		return string(req.Response.Body())
	}
	if !strings.Contains(search("123456", 200), "writer") || strings.Contains(search("123456", 200), "reader") {
		t.Fatal("substring or self")
	}
	search("12345", 422)
	search("123456789012", 422)
	friends.blocked = true
	if strings.Contains(search("123456", 200), "writer") {
		t.Fatal("blocked directory")
	}
	friends.blocked = false
	photos := make([][]byte, 10)
	for i := range photos {
		var buf bytes.Buffer
		img := image.NewRGBA(image.Rect(0, 0, 8, 8))
		img.Set(0, 0, color.RGBA{R: uint8(i * 20), A: 255})
		if err := jpeg.Encode(&buf, img, nil); err != nil {
			t.Fatal(err)
		}
		photos[i] = buf.Bytes()
	}
	publish := func(key string, images [][]byte, status int) string {
		req := request(0, "POST")
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		_ = w.WriteField("type", "album")
		_ = w.WriteField("visibility", "contacts")
		for i, photo := range images {
			field := "photos"
			if i == 0 {
				field = "media"
			}
			part, err := w.CreatePart(textproto.MIMEHeader{"Content-Disposition": {`form-data; name="` + field + `"; filename="image.jpg"`}, "Content-Type": {"image/jpeg"}})
			if err != nil {
				t.Fatal(err)
			}
			_, _ = part.Write(photo)
		}
		_ = w.Close()
		req.Request.Header.SetContentType(w.FormDataContentType())
		req.Request.Header.Set("Idempotency-Key", key)
		req.Request.SetBody(buf.Bytes())
		api.createStory(req)
		verify(req, status)
		var out struct {
			Story struct {
				ID string `json:"id"`
			} `json:"story"`
		}
		if status == 201 && json.Unmarshal(req.Response.Body(), &out) != nil {
			t.Fatal("invalid story")
		}
		return out.Story.ID
	}
	publish("too-many", photos, 422)
	publish("bad-jpeg", [][]byte{photos[0], []byte("invalid")}, 422)
	story = publish("album", photos[:9], 201)
	if story == "" || publish("album", photos[:9], 201) != story {
		t.Fatal("replay")
	}
	publish("album", photos[1:], 409)
	getPhotos := func(user, status int) {
		req := request(user, "GET")
		api.readMomentPhotos(req)
		verify(req, status)
		if status != 200 {
			return
		}
		var data struct {
			Photos [][]byte `json:"photos"`
		}
		if json.Unmarshal(req.Response.Body(), &data) != nil || len(data.Photos) != 8 {
			t.Fatal("photo count")
		}
		for i, p := range data.Photos {
			if !bytes.Equal(p, photos[i+1]) {
				t.Fatal("photo order")
			}
		}
	}
	getPhotos(0, 200)
	getPhotos(1, 200)
	getPhotos(2, 404)
	key := uuid.NewString()
	interact := func(user int, method, body string, status int) string {
		req := request(user, method)
		req.Request.Header.Set("Idempotency-Key", key)
		req.Request.SetBodyString(body)
		api.momentInteraction(req)
		verify(req, status)
		return string(req.Response.Body())
	}
	interact(2, "PUT", "", 404)
	interact(1, "PUT", "", 204)
	interact(1, "PUT", "", 204)
	interact(1, "POST", `{"body":"hello"}`, 201)
	interact(1, "POST", `{"body":"hello"}`, 201)
	interact(1, "POST", `{"body":"other"}`, 409)
	data := interact(1, "GET", "", 200)
	if !strings.Contains(data, `"liked":true`) || strings.Count(data, "hello") != 1 {
		t.Fatal("duplicate reaction")
	}
	interact(1, "DELETE", "", 204)
	if strings.Contains(interact(0, "GET", "", 200), `"likes":["reader"]`) {
		t.Fatal("unlike")
	}
	friends.blocked = true
	getPhotos(1, 404)
	interact(1, "GET", "", 404)
	if strings.Contains(interact(0, "GET", "", 200), "hello") {
		t.Fatal("blocked commenter")
	}
	friends.blocked = false
	_, err = pool.Exec(ctx, "UPDATE stories SET expires_at=now() WHERE id=$1", story)
	if err != nil {
		t.Fatal(err)
	}
	getPhotos(1, 404)
	interact(0, "GET", "", 404)
	if _, err = api.stories.Expire(ctx); err != nil {
		t.Fatal(err)
	}
	var remaining int
	if err = pool.QueryRow(ctx, "SELECT count(*) FROM moment_photos WHERE story_id=$1", story).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatal("expired album retained", err)
	}
}
