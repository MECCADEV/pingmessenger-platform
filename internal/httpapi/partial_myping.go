package httpapi

import (
	"context"
	"github.com/valyala/fasthttp"
	"pingmessenger/internal/openim"
	"strings"
	"time"
)

func (a *API) partialMyPing(req *fasthttp.RequestCtx) {
	user, _, ok := a.authenticated(req)
	if !ok {
		writeJSON(req, 401, map[string]string{"error": "unauthorized"})
		return
	}
	if !a.enforceRate(req, "partial-myping", user, 20, 300) {
		return
	}
	req.Response.Header.Set("Cache-Control", "no-store")
	var input struct {
		Query string `json:"query" validate:"required,min=6,max=11"`
	}
	if a.DecodeAndValidate(req, &input) != nil || !isDigits(input.Query) {
		writeJSON(req, 422, map[string]string{"error": "invalid query"})
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	requester, err := a.users.OpenIMUserID(ctx, user)
	checker, ok := a.openIM.(openim.BlockStatusChecker)
	if err != nil || !ok || requester == "" {
		writeJSON(req, 503, map[string]string{"error": "unavailable"})
		return
	}
	rows, err := a.shortsDB.Query(ctx, `SELECT openim_user_id,COALESCE(NULLIF(trim(nickname),''),username),ping_id
 FROM users WHERE id<>$1 AND status='active' AND deleted_at IS NULL AND openim_user_id<>''
 AND strpos(ping_id,$2)>0 ORDER BY (left(ping_id,length($2))=$2) DESC,ping_id LIMIT 20`, user, input.Query)
	if err != nil {
		writeJSON(req, 503, map[string]string{"error": "unavailable"})
		return
	}
	defer rows.Close()
	type match struct {
		ID   string `json:"openim_user_id"`
		Name string `json:"nickname"`
		Ping string `json:"ping_id"`
	}
	candidates := []match{}
	for rows.Next() {
		var item match
		if err = rows.Scan(&item.ID, &item.Name, &item.Ping); err != nil {
			break
		}
		if strings.TrimSpace(item.Name) != "" {
			candidates = append(candidates, item)
		}
	}
	if err != nil || rows.Err() != nil {
		writeJSON(req, 503, map[string]string{"error": "unavailable"})
		return
	}
	results := []match{}
	for _, item := range candidates {
		blocked, err := checker.IsBlocked(ctx, item.ID, requester)
		if err != nil {
			writeJSON(req, 503, map[string]string{"error": "unavailable"})
			return
		}
		if blocked {
			continue
		}
		blocked, err = checker.IsBlocked(ctx, requester, item.ID)
		if err != nil {
			writeJSON(req, 503, map[string]string{"error": "unavailable"})
			return
		}
		if !blocked {
			results = append(results, item)
		}
		if len(results) == 10 {
			break
		}
	}
	writeJSON(req, 200, map[string]any{"results": results})
}
