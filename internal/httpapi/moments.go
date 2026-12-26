package httpapi

import (
	"context"
	"errors"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/valyala/fasthttp"
	"strings"
	"time"
)

type momentComment struct {
	ID     string `json:"id"`
	Author string `json:"author"`
	Body   string `json:"body"`
	Mine   bool   `json:"mine"`
}
type momentReactions struct {
	Liked    bool            `json:"liked"`
	Likes    []string        `json:"likes"`
	Comments []momentComment `json:"comments"`
}

func (a *API) momentAccess(ctx context.Context, user, story string) (string, error) {
	var owner string
	err := a.shortsDB.QueryRow(ctx, `SELECT s.owner_id::text FROM stories s JOIN users u ON u.id=s.owner_id
 WHERE s.id=$1 AND u.status='active' AND u.deleted_at IS NULL AND s.deleted_at IS NULL AND s.expires_at>now()
 AND (s.owner_id=$2 OR EXISTS(SELECT 1 FROM story_recipients sr WHERE sr.story_id=s.id AND sr.recipient_id=$2))`, story, user).Scan(&owner)
	if err != nil {
		return "", err
	}
	if user == owner {
		return owner, nil
	}
	owners, err := a.shortOwners(ctx, user)
	if err != nil || !containsString(owners, owner) {
		return "", pgx.ErrNoRows
	}
	return owner, nil
}

func (a *API) momentInteraction(req *fasthttp.RequestCtx) {
	req.Response.Header.Set("Cache-Control", "no-store")
	user, _, ok := a.authenticated(req)
	if !ok {
		writeJSON(req, 401, map[string]string{"error": "unauthorized"})
		return
	}
	if !a.enforceRate(req, "moment-reactions", user, 120, 1200) {
		return
	}
	story, _ := req.UserValue("storyID").(string)
	if uuid.Validate(story) != nil {
		writeJSON(req, 404, map[string]string{"error": "not found"})
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	owner, err := a.momentAccess(ctx, user, story)
	if errors.Is(err, pgx.ErrNoRows) {
		writeJSON(req, 404, map[string]string{"error": "not found"})
		return
	}
	if err != nil {
		writeJSON(req, 503, map[string]string{"error": "unavailable"})
		return
	}
	if req.IsGet() {
		out, err := a.readMomentReactions(ctx, story, owner, user)
		if err != nil {
			writeJSON(req, 503, map[string]string{"error": "unavailable"})
			return
		}
		writeJSON(req, 200, out)
		return
	}
	if req.IsPut() || req.IsDelete() {
		q := "DELETE FROM moment_likes WHERE story_id=$1 AND user_id=$2"
		if req.IsPut() {
			q = "INSERT INTO moment_likes(story_id,user_id) VALUES($1,$2) ON CONFLICT DO NOTHING"
		}
		if _, err := a.shortsDB.Exec(ctx, q, story, user); err != nil {
			writeJSON(req, 503, map[string]string{"error": "unavailable"})
			return
		}
		req.SetStatusCode(204)
		return
	}
	var body struct {
		Body string `json:"body" validate:"required,max=300"`
	}
	key := string(req.Request.Header.Peek("Idempotency-Key"))
	if a.DecodeAndValidate(req, &body) != nil || strings.TrimSpace(body.Body) == "" || strings.ContainsRune(body.Body, 0) || uuid.Validate(key) != nil {
		writeJSON(req, 422, map[string]string{"error": "invalid comment"})
		return
	}
	var id, stored string
	text := strings.TrimSpace(body.Body)
	err = a.shortsDB.QueryRow(ctx, `INSERT INTO moment_comments(story_id,user_id,request_id,body)
 VALUES($1,$2,$3,$4) ON CONFLICT(story_id,user_id,request_id) DO UPDATE SET body=moment_comments.body
 RETURNING id::text,body`, story, user, key, text).Scan(&id, &stored)
	if err != nil {
		writeJSON(req, 503, map[string]string{"error": "unavailable"})
		return
	}
	if text != stored {
		writeJSON(req, 409, map[string]string{"error": "conflict"})
		return
	}
	writeJSON(req, 201, map[string]string{"id": id})
}

func (a *API) readMomentReactions(ctx context.Context, story, owner, user string) (momentReactions, error) {
	return a.readSocialReactions(ctx, story, owner, user, `SELECT id::text,user_id,body,created_at FROM moment_comments WHERE story_id=$1
 UNION ALL SELECT '',user_id,'',created_at FROM moment_likes WHERE story_id=$1`)
}

func (a *API) readSocialReactions(ctx context.Context, story, owner, user, query string) (momentReactions, error) {
	out := momentReactions{Likes: []string{}, Comments: []momentComment{}}
	rows, err := a.shortsDB.Query(ctx, `SELECT r.id,r.user_id,COALESCE(NULLIF(u.nickname,''),u.username),r.body
 FROM (`+query+`) r
 JOIN users u ON u.id=r.user_id WHERE u.status='active' AND u.deleted_at IS NULL ORDER BY r.created_at DESC,r.id LIMIT 500`, story)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	type row struct {
		actor   string
		comment momentComment
	}
	var all []row
	for rows.Next() {
		var item row
		if err = rows.Scan(&item.comment.ID, &item.actor, &item.comment.Author, &item.comment.Body); err != nil {
			return out, err
		}
		all = append(all, item)
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	visible := map[string]bool{user: true, owner: true}
	for _, item := range all {
		actor := item.actor
		if _, checked := visible[actor]; !checked {
			visible[actor] = true
			for _, pair := range [][2]string{{user, actor}, {actor, user}, {owner, actor}, {actor, owner}} {
				blocked, err := a.storyOwnerBlocked(ctx, pair[0], pair[1])
				if err != nil || blocked {
					visible[actor] = false
					break
				}
			}
		}
		if !visible[actor] {
			continue
		}
		item.comment.Mine = actor == user
		if item.comment.ID == "" {
			out.Likes = append(out.Likes, item.comment.Author)
			if actor == user {
				out.Liked = true
			}
		} else {
			out.Comments = append(out.Comments, item.comment)
		}
	}
	return out, nil
}
