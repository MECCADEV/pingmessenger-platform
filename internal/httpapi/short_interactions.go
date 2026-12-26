package httpapi

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/valyala/fasthttp"
)

func (a *API) shortInteraction(req *fasthttp.RequestCtx) {
	req.Response.Header.Set("Cache-Control", "private, no-store")
	user, _, ok := a.authenticated(req)
	if !ok {
		shortFailure(req, 401)
		return
	}
	if !a.enforceRate(req, "short-interactions", user, 120, 1200) {
		return
	}
	id, _ := req.UserValue("shortID").(string)
	comment, _ := req.UserValue("commentID").(string)
	if uuid.Validate(id) != nil || (comment != "" && uuid.Validate(comment) != nil) {
		shortFailure(req, 404)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	var owner, audience string
	err := a.shortsDB.QueryRow(ctx, `SELECT s.owner_id::text,s.audience FROM shorts s JOIN users u ON u.id=s.owner_id
 WHERE s.id=$1 AND u.status='active' AND u.deleted_at IS NULL`, id).Scan(&owner, &audience)
	if errors.Is(err, pgx.ErrNoRows) {
		shortFailure(req, 404)
		return
	}
	if err != nil {
		shortFailure(req, 503)
		return
	}
	if user != owner {
		var allowed []string
		switch audience {
		case "friends":
			allowed, err = a.shortOwners(ctx, user)
		case "public":
			allowed, err = a.publicShortOwners(ctx, user, id)
		}
		if err != nil || !containsString(allowed, owner) {
			shortFailure(req, 404)
			return
		}
	}
	path := string(req.Path())
	switch {
	case req.IsGet():
		reactions, err := a.readSocialReactions(ctx, id, owner, user, `SELECT id::text,user_id,body,created_at FROM short_comments WHERE short_id=$1
    UNION ALL SELECT '',user_id,'',created_at FROM short_likes WHERE short_id=$1`)
		if err != nil {
			shortFailure(req, 503)
			return
		}
		writeJSON(req, 200, map[string]any{"likes": len(reactions.Likes), "liked": reactions.Liked, "comments": reactions.Comments})
		return
	case strings.HasSuffix(path, "/audience"):
		if owner != user {
			shortFailure(req, 404)
			return
		}
		var input struct {
			Audience string `json:"audience"`
		}
		if a.DecodeAndValidate(req, &input) != nil || !validShortAudience(input.Audience) {
			shortFailure(req, 422)
			return
		}
		_, err = a.shortsDB.Exec(ctx, "UPDATE shorts SET audience=$1 WHERE id=$2 AND owner_id=$3", input.Audience, id, user)
	case strings.HasSuffix(path, "/like"):
		query := "DELETE FROM short_likes WHERE short_id=$1 AND user_id=$2"
		if req.IsPut() {
			query = "INSERT INTO short_likes(short_id,user_id) VALUES($1,$2) ON CONFLICT DO NOTHING"
		}
		_, err = a.shortsDB.Exec(ctx, query, id, user)
	case req.IsDelete() && comment != "":
		result, e := a.shortsDB.Exec(ctx, "DELETE FROM short_comments WHERE short_id=$1 AND id=$2 AND user_id=$3", id, comment, user)
		if e == nil && result.RowsAffected() == 0 {
			shortFailure(req, 404)
			return
		}
		err = e
	case req.IsPost() && comment != "":
		var input struct {
			Reason string `json:"reason"`
		}
		if a.DecodeAndValidate(req, &input) != nil || input.Reason != "other" {
			shortFailure(req, 422)
			return
		}
		_, err = a.shortsDB.Exec(ctx, `INSERT INTO short_comment_reports(comment_id,user_id) SELECT id,$3 FROM short_comments
     WHERE short_id=$1 AND id=$2 AND user_id<>$3 ON CONFLICT DO NOTHING`, id, comment, user)
	case req.IsPost():
		var input struct {
			Body string `json:"body" validate:"required,max=300"`
		}
		key, e := uuid.Parse(string(req.Request.Header.Peek("Idempotency-Key")))
		if e != nil || key.Version() != 4 || a.DecodeAndValidate(req, &input) != nil || strings.TrimSpace(input.Body) == "" || strings.ContainsRune(input.Body, 0) {
			shortFailure(req, 422)
			return
		}
		var cid, stored string
		text := strings.TrimSpace(input.Body)
		err = a.shortsDB.QueryRow(ctx, `INSERT INTO short_comments(short_id,user_id,request_id,body) VALUES($1,$2,$3,$4)
    ON CONFLICT(short_id,user_id,request_id) DO UPDATE SET body=short_comments.body RETURNING id::text,body`, id, user, key, text).Scan(&cid, &stored)
		if err != nil {
			shortFailure(req, 503)
			return
		}
		if stored != text {
			shortFailure(req, 409)
			return
		}
		writeJSON(req, 201, map[string]string{"id": cid})
		return
	default:
		shortFailure(req, 404)
		return
	}
	if err != nil {
		shortFailure(req, 503)
		return
	}
	req.SetStatusCode(204)
}
