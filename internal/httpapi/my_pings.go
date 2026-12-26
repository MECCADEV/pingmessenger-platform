package httpapi

import (
	"context"
	"github.com/valyala/fasthttp"
	"net/http"
	"strings"
	"time"
)

type myPingRecord struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	Expires     time.Time `json:"expires_at"`
}

func (a *API) myPings(ctx *fasthttp.RequestCtx) {
	user, _, ok := a.authenticated(ctx)
	if !ok {
		writeJSON(ctx, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	dbCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rows, err := a.shortsDB.Query(dbCtx, `SELECT id::text,title,description,expires_at FROM my_pings
 WHERE user_id=$1 AND expires_at>now() ORDER BY created_at DESC,id`, user)
	if err != nil {
		writeJSON(ctx, http.StatusServiceUnavailable, map[string]string{"error": "unavailable"})
		return
	}
	defer rows.Close()
	items := make([]myPingRecord, 0)
	for rows.Next() {
		var p myPingRecord
		if err = rows.Scan(&p.ID, &p.Title, &p.Description, &p.Expires); err != nil {
			break
		}
		items = append(items, p)
	}
	if err != nil || rows.Err() != nil {
		writeJSON(ctx, http.StatusServiceUnavailable, map[string]string{"error": "unavailable"})
		return
	}
	writeJSON(ctx, http.StatusOK, map[string]any{"pings": items})
}

func (a *API) createMyPing(ctx *fasthttp.RequestCtx) {
	user, _, ok := a.authenticated(ctx)
	if !ok {
		writeJSON(ctx, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	var input struct {
		Title       string `json:"title" validate:"required,max=40"`
		Description string `json:"description" validate:"required,max=200"`
		Hours       int    `json:"expiry_hours" validate:"min=1,max=24"`
	}
	err := a.DecodeAndValidate(ctx, &input)
	input.Title = strings.TrimSpace(input.Title)
	input.Description = strings.TrimSpace(input.Description)
	if err != nil || input.Title == "" || input.Description == "" || strings.ContainsRune(input.Title+input.Description, 0) {
		writeJSON(ctx, http.StatusUnprocessableEntity, map[string]string{"error": "invalid ping"})
		return
	}
	var p myPingRecord
	dbCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = a.shortsDB.QueryRow(dbCtx, `INSERT INTO my_pings(user_id,title,description,expires_at)
 VALUES($1,$2,$3,now()+make_interval(hours=>$4)) RETURNING id::text,title,description,expires_at`,
		user, input.Title, input.Description, input.Hours).Scan(&p.ID, &p.Title, &p.Description, &p.Expires)
	if err != nil {
		writeJSON(ctx, http.StatusServiceUnavailable, map[string]string{"error": "unavailable"})
		return
	}
	writeJSON(ctx, http.StatusCreated, p)
}
