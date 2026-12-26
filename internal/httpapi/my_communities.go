package httpapi

import (
	"context"
	"github.com/google/uuid"
	"github.com/valyala/fasthttp"
	"net/http"
	"time"
)

type communityMembership struct {
	ID   string `json:"community_id"`
	Name string `json:"name"`
	Role string `json:"role"`
}

func (a *API) myCommunities(ctx *fasthttp.RequestCtx) {
	user, _, ok := a.authenticated(ctx)
	if !ok {
		writeJSON(ctx, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	id, detail := ctx.UserValue("communityID").(string)
	if detail {
		if _, err := uuid.Parse(id); err != nil {
			writeJSON(ctx, http.StatusNotFound, map[string]string{"error": "not found"})
			return
		}
	}
	query := `SELECT c.id::text,c.name,m.role FROM community_members m
 JOIN communities c ON c.id=m.community_id WHERE m.user_id=$1`
	args := []any{user}
	if detail {
		query += " AND c.id=$2"
		args = append(args, id)
	}
	dbCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rows, err := a.shortsDB.Query(dbCtx, query+" ORDER BY c.name,c.id", args...)
	if err != nil {
		writeJSON(ctx, http.StatusServiceUnavailable, map[string]string{"error": "unavailable"})
		return
	}
	defer rows.Close()
	items := make([]communityMembership, 0)
	for rows.Next() {
		var item communityMembership
		if err = rows.Scan(&item.ID, &item.Name, &item.Role); err != nil {
			break
		}
		items = append(items, item)
	}
	if err != nil || rows.Err() != nil {
		writeJSON(ctx, http.StatusServiceUnavailable, map[string]string{"error": "unavailable"})
		return
	}
	if !detail {
		writeJSON(ctx, http.StatusOK, map[string]any{"communities": items})
		return
	}
	if len(items) == 0 {
		writeJSON(ctx, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	writeJSON(ctx, http.StatusOK, items[0])
}
