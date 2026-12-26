package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/fasthttp/router"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/valyala/fasthttp"
)

const shortLimit = 8 << 20

type shortItem struct {
	ID       string `json:"id"`
	Author   string `json:"author"`
	Caption  string `json:"caption"`
	Audience string `json:"audience"`
	Mine     bool   `json:"mine"`
	Status   string `json:"status"`
}

func (a *API) registerShortRoutes(r *router.Router) {
	r.GET("/v1/social/shorts", a.readShorts)
	r.GET("/v1/social/shorts/{shortID}", a.readShorts)
	r.GET("/v1/social/shorts/{shortID}/media", a.readShorts)
	r.POST("/v1/social/shorts", a.publishShort)
	r.GET("/v1/social/shorts/{shortID}/comments", a.shortInteraction)
	r.POST("/v1/social/shorts/{shortID}/comments", a.shortInteraction)
	r.PUT("/v1/social/shorts/{shortID}/like", a.shortInteraction)
	r.DELETE("/v1/social/shorts/{shortID}/like", a.shortInteraction)
	r.PUT("/v1/social/shorts/{shortID}/audience", a.shortInteraction)
	r.DELETE("/v1/social/shorts/{shortID}/comments/{commentID}", a.shortInteraction)
	r.POST("/v1/social/shorts/{shortID}/comments/{commentID}/report", a.shortInteraction)
}

func shortFailure(ctx *fasthttp.RequestCtx, status int) {
	writeJSON(ctx, status, map[string]string{"error": http.StatusText(status)})
}

func (a *API) publishShort(ctx *fasthttp.RequestCtx) {
	user, _, ok := a.authenticated(ctx)
	if !ok {
		shortFailure(ctx, 401)
		return
	}
	if !a.enforceRate(ctx, "short-publish", user, storyUploadUserLimit, storyUploadIPLimit) {
		return
	}
	request := string(ctx.Request.Header.Peek("Idempotency-Key"))
	key, err := uuid.Parse(request)
	if err != nil || key.Version() != 4 || key.String() != request {
		shortFailure(ctx, 422)
		return
	}
	if len(ctx.PostBody()) > shortLimit+(1<<20) {
		shortFailure(ctx, 413)
		return
	}
	form, err := ctx.Request.MultipartForm()
	if err != nil {
		shortFailure(ctx, 422)
		return
	}
	defer ctx.Request.RemoveMultipartFormFiles()
	audience, caption := firstForm(form.Value, "audience"), firstForm(form.Value, "caption")
	if !validShortAudience(audience) || !utf8.ValidString(caption) || utf8.RuneCountInString(caption) > 240 || strings.ContainsRune(caption, 0) || len(form.File["media"]) != 1 {
		shortFailure(ctx, 422)
		return
	}
	file := form.File["media"][0]
	if file.Header.Get("Content-Type") != "video/mp4" {
		shortFailure(ctx, 422)
		return
	}
	stream, err := file.Open()
	if err != nil {
		shortFailure(ctx, 422)
		return
	}
	defer stream.Close()
	data, err := io.ReadAll(io.LimitReader(stream, shortLimit+1))
	if err != nil || len(data) < 12 || len(data) > shortLimit || string(data[4:8]) != "ftyp" {
		shortFailure(ctx, 422)
		return
	}
	digest := sha256.Sum256(append([]byte(audience+"\x00"+caption+"\x00"), data...))
	hash := hex.EncodeToString(digest[:])
	dbctx := context.Background()
	tx, err := a.shortsDB.Begin(dbctx)
	if err != nil {
		shortFailure(ctx, 503)
		return
	}
	defer tx.Rollback(dbctx)
	if _, err = tx.Exec(dbctx, "SELECT id FROM users WHERE id=$1 FOR UPDATE", user); err != nil {
		shortFailure(ctx, 503)
		return
	}
	var id, prior string
	err = tx.QueryRow(dbctx, "SELECT id::text,request_hash FROM shorts WHERE owner_id=$1 AND request_id=$2", user, key).Scan(&id, &prior)
	if errors.Is(err, pgx.ErrNoRows) {
		var count int
		if err = tx.QueryRow(dbctx, "SELECT count(*) FROM shorts WHERE owner_id=$1", user).Scan(&count); err != nil {
			shortFailure(ctx, 503)
			return
		}
		if count >= 20 {
			shortFailure(ctx, 409)
			return
		}
		err = tx.QueryRow(dbctx, "INSERT INTO shorts(owner_id,request_id,request_hash,caption,audience,media) VALUES($1,$2,$3,$4,$5,$6) RETURNING id::text", user, key, hash, caption, audience, data).Scan(&id)
	} else if err == nil && prior != hash {
		shortFailure(ctx, 409)
		return
	}
	if err != nil || tx.Commit(dbctx) != nil {
		shortFailure(ctx, 503)
		return
	}
	writeJSON(ctx, 201, map[string]string{"id": id, "status": "ready", "audience": audience})
}

func (a *API) shortOwners(ctx context.Context, viewer string) ([]string, error) {
	owners := []string{viewer}
	identity, err := a.users.OpenIMUserID(ctx, viewer)
	if err != nil || identity == "" {
		return owners, nil
	}
	friends, err := a.storyFriends(ctx, viewer, identity)
	if err != nil {
		return owners, nil
	}
	for _, owner := range friends {
		blocked, err := a.storyOwnerBlocked(ctx, viewer, owner)
		if err != nil || blocked {
			continue
		}
		blocked, err = a.storyOwnerBlocked(ctx, owner, viewer)
		if err == nil && !blocked {
			owners = append(owners, owner)
		}
	}
	return owners, nil
}

func validShortAudience(value string) bool {
	return value == "public" || value == "friends" || value == "private"
}

// Public clips are discoverable by signed-in non-friends. A missing identity
// or an unavailable block check must never grant access.
func (a *API) publicShortOwners(ctx context.Context, viewer, id string) ([]string, error) {
	rows, err := a.shortsDB.Query(ctx, `SELECT s.owner_id::text FROM shorts s
		JOIN users u ON u.id=s.owner_id WHERE u.status='active' AND s.audience='public'
		AND ($1::text='' OR s.id::text=$1) ORDER BY s.created_at DESC,s.id LIMIT 100`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := map[string]bool{viewer: true}
	var candidates []string
	for rows.Next() {
		var owner string
		if err := rows.Scan(&owner); err != nil {
			return nil, err
		}
		if !seen[owner] {
			candidates = append(candidates, owner)
			seen[owner] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	allowed := []string{}
	for _, owner := range candidates {
		blocked, err := a.storyOwnerBlocked(ctx, viewer, owner)
		if err != nil || blocked {
			continue
		}
		blocked, err = a.storyOwnerBlocked(ctx, owner, viewer)
		if err == nil && !blocked {
			allowed = append(allowed, owner)
		}
	}
	return allowed, nil
}

func (a *API) readShorts(ctx *fasthttp.RequestCtx) {
	user, _, ok := a.authenticated(ctx)
	if !ok {
		shortFailure(ctx, 401)
		return
	}
	if !a.enforceRate(ctx, "short-read", user, downloadUserLimit, downloadIPLimit) {
		return
	}
	id, _ := ctx.UserValue("shortID").(string)
	if id != "" && uuid.Validate(id) != nil {
		shortFailure(ctx, 404)
		return
	}
	dbctx := context.Background()
	owners, err := a.shortOwners(dbctx, user)
	if err != nil {
		shortFailure(ctx, 503)
		return
	}
	ctx.Response.Header.Set("Cache-Control", "private, no-store")
	public, err := a.publicShortOwners(dbctx, user, id)
	if err != nil {
		shortFailure(ctx, 503)
		return
	}
	const visible = " FROM shorts s JOIN users u ON u.id=s.owner_id WHERE u.status='active' AND (s.owner_id=$1 OR (s.audience='friends' AND s.owner_id=ANY($2::uuid[])) OR (s.audience='public' AND s.owner_id=ANY($4::uuid[]))) AND ($3::text='' OR s.id::text=$3)"
	if strings.HasSuffix(string(ctx.Path()), "/media") {
		var bytes []byte
		err = a.shortsDB.QueryRow(dbctx, "SELECT s.media"+visible, user, owners, id, public).Scan(&bytes)
		if errors.Is(err, pgx.ErrNoRows) {
			shortFailure(ctx, 404)
			return
		}
		if err != nil {
			shortFailure(ctx, 503)
			return
		}
		ctx.Response.Header.SetContentType("video/mp4")
		ctx.SetBody(bytes)
		return
	}
	rows, err := a.shortsDB.Query(dbctx, "SELECT s.id::text,COALESCE(NULLIF(u.nickname,''),u.username),s.caption,s.audience,s.owner_id=$1"+visible+" ORDER BY s.created_at DESC,s.id LIMIT 100", user, owners, id, public)
	if err != nil {
		shortFailure(ctx, 503)
		return
	}
	defer rows.Close()
	items := make([]shortItem, 0)
	for rows.Next() {
		item := shortItem{Status: "ready"}
		if err = rows.Scan(&item.ID, &item.Author, &item.Caption, &item.Audience, &item.Mine); err != nil {
			shortFailure(ctx, 503)
			return
		}
		items = append(items, item)
	}
	if rows.Err() != nil {
		shortFailure(ctx, 503)
		return
	}
	if id != "" {
		if len(items) != 1 {
			shortFailure(ctx, 404)
			return
		}
		writeJSON(ctx, 200, items[0])
		return
	}
	writeJSON(ctx, 200, map[string]any{"items": items})
}
