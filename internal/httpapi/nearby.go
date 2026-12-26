package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/valyala/fasthttp"
	"pingmessenger/internal/openim"
)

type nearbyAreaInput struct {
	Row       *int `json:"row" validate:"required,gte=0,lte=179999"`
	Column    *int `json:"column" validate:"required,gte=0,lte=359999"`
	Precision int  `json:"precisionM" validate:"oneof=100 1000 2000"`
}

type nearbyCell struct{ row, column, precision int }
type nearbyPeer struct {
	Name      string `json:"displayName"`
	Distance  int    `json:"approxDistanceM"`
	Precision int    `json:"precisionM"`
}

func (a *API) nearbyIdentity(ctx *fasthttp.RequestCtx) (string, string, bool) {
	ctx.Response.Header.Set("Cache-Control", "no-store")
	user, session, ok := a.authenticated(ctx)
	if !ok {
		writeJSON(ctx, 401, map[string]string{"error": "unauthorized"})
	}
	return user, session, ok
}

func (a *API) setNearby(ctx *fasthttp.RequestCtx) {
	user, session, ok := a.nearbyIdentity(ctx)
	if !ok || !a.enforceRate(ctx, "nearby-enable", user, 6, 180) {
		return
	}
	var area nearbyAreaInput
	if a.DecodeAndValidate(ctx, &area) != nil {
		writeJSON(ctx, 422, map[string]string{"error": "invalid area"})
		return
	}
	step := area.Precision / 100
	row, column := *area.Row/step*step+step/2, *area.Column/step*step+step/2
	db, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var expiry time.Time
	var grant [32]byte
	if _, err := rand.Read(grant[:]); err != nil {
		writeJSON(ctx, 503, map[string]string{"error": "unavailable"})
		return
	}
	key := base64.RawURLEncoding.EncodeToString(grant[:])
	hash := sha256.Sum256([]byte(key))
	err := a.shortsDB.QueryRow(db, `INSERT INTO nearby_visibility(user_id,session_id,cell_row,cell_column,precision_m,renewal_hash,expires_at)
 VALUES($1,$2,$3,$4,$5,$6,now()+interval '5 minutes')
 ON CONFLICT(user_id) DO UPDATE SET session_id=EXCLUDED.session_id,renewal_hash=EXCLUDED.renewal_hash,cell_row=EXCLUDED.cell_row,
 cell_column=EXCLUDED.cell_column,precision_m=EXCLUDED.precision_m,expires_at=EXCLUDED.expires_at
 RETURNING expires_at`, user, session, row, column, area.Precision, hash[:]).Scan(&expiry)
	if err != nil {
		writeJSON(ctx, 503, map[string]string{"error": "unavailable"})
		return
	}
	writeJSON(ctx, 200, map[string]any{"expiresAt": expiry.UTC(), "renewalToken": key})
}

func (a *API) renewNearby(ctx *fasthttp.RequestCtx) {
	ctx.Response.Header.Set("Cache-Control", "no-store")
	key := string(ctx.Request.Header.Peek("X-Nearby-Renewal"))
	if len(key) != 43 {
		writeJSON(ctx, 401, map[string]string{"error": "unauthorized"})
		return
	}
	hash := sha256.Sum256([]byte(key))
	db, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var err error
	var count int64
	if ctx.IsDelete() {
		result, e := a.shortsDB.Exec(db, "DELETE FROM nearby_visibility WHERE renewal_hash=$1", hash[:])
		err = e
		if err == nil {
			count = result.RowsAffected()
		}
	} else {
		var area nearbyAreaInput
		if a.DecodeAndValidate(ctx, &area) != nil {
			writeJSON(ctx, 422, map[string]string{"error": "invalid area"})
			return
		}
		step := area.Precision / 100
		row, column := *area.Row/step*step+step/2, *area.Column/step*step+step/2
		result, e := a.shortsDB.Exec(db, `UPDATE nearby_visibility n SET cell_row=$2,cell_column=$3,precision_m=$4,expires_at=now()+interval '5 minutes'
  FROM device_sessions s, users u WHERE n.renewal_hash=$1 AND n.expires_at>now()
  AND s.id=n.session_id AND s.user_id=n.user_id AND s.revoked_at IS NULL AND s.expires_at>now()
  AND u.id=n.user_id AND u.status='active' AND u.deleted_at IS NULL`, hash[:], row, column, area.Precision)
		err = e
		if err == nil {
			count = result.RowsAffected()
		}
	}
	if err != nil {
		writeJSON(ctx, 503, map[string]string{"error": "unavailable"})
		return
	}
	if count != 1 {
		writeJSON(ctx, 401, map[string]string{"error": "unauthorized"})
		return
	}
	writeJSON(ctx, 200, map[string]bool{"ok": true})
}

func (a *API) stopNearby(ctx *fasthttp.RequestCtx) {
	user, session, ok := a.nearbyIdentity(ctx)
	if !ok {
		return
	}
	db, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := a.shortsDB.Exec(db, "DELETE FROM nearby_visibility WHERE user_id=$1 AND session_id=$2", user, session); err != nil {
		writeJSON(ctx, 503, map[string]string{"error": "unavailable"})
		return
	}
	writeJSON(ctx, 200, map[string]bool{"removed": true})
}

func nearbyDistance(a, b nearbyCell) float64 {
	const unit = math.Pi / 180000
	latA := (float64(a.row) + 0.5 - 90000) * unit
	latB := (float64(b.row) + 0.5 - 90000) * unit
	dLon := float64(a.column-b.column) * unit
	h := math.Pow(math.Sin((latB-latA)/2), 2) + math.Cos(latA)*math.Cos(latB)*math.Pow(math.Sin(dLon/2), 2)
	return 12742000 * math.Asin(math.Sqrt(math.Min(1, h)))
}

func (a *API) nearbyPeople(ctx *fasthttp.RequestCtx) {
	user, session, ok := a.nearbyIdentity(ctx)
	if !ok || !a.enforceRate(ctx, "nearby-list", user, 12, 600) {
		return
	}
	db, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	items, err := a.nearbyMatches(db, user, session)
	if err != nil {
		writeJSON(ctx, 503, map[string]string{"error": "unavailable"})
		return
	}
	writeJSON(ctx, http.StatusOK, map[string]any{"items": items})
}

func (a *API) nearbyMatches(ctx context.Context, user, session string) ([]nearbyPeer, error) {
	items := make([]nearbyPeer, 0)
	rows, err := a.shortsDB.Query(ctx, `SELECT me.cell_row,me.cell_column,me.precision_m,
 n.cell_row,n.cell_column,n.precision_m,u.openim_user_id,meUser.openim_user_id,COALESCE(u.nickname,'')
 FROM nearby_visibility me JOIN users meUser ON meUser.id=me.user_id
 JOIN nearby_visibility n ON n.user_id<>me.user_id AND ABS(n.cell_row-me.cell_row)<=91
 JOIN users u ON u.id=n.user_id JOIN device_sessions s ON s.id=n.session_id AND s.user_id=n.user_id
 WHERE me.user_id=$1 AND me.session_id=$2 AND me.expires_at>now() AND n.expires_at>now()
 AND s.revoked_at IS NULL AND s.expires_at>now() AND u.status='active' AND u.deleted_at IS NULL
 AND u.openim_user_id<>'' AND meUser.openim_user_id<>'' AND trim(COALESCE(u.nickname,''))<>''
 ORDER BY n.expires_at DESC LIMIT 200`, user, session)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type match struct {
		peer     nearbyPeer
		id       string
		distance float64
	}
	var candidates []match
	var viewer string
	for rows.Next() {
		var me, peer nearbyCell
		var id, name string
		if err = rows.Scan(&me.row, &me.column, &me.precision, &peer.row, &peer.column, &peer.precision, &id, &viewer, &name); err != nil {
			return nil, err
		}
		distance := nearbyDistance(me, peer)
		if distance > 10000 || id == viewer {
			continue
		}
		precision := max(me.precision, peer.precision)
		approx := max(precision, int(math.Round(distance/float64(precision)))*precision)
		candidates = append(candidates, match{nearbyPeer{strings.TrimSpace(name), approx, precision}, id, distance})
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	sort.SliceStable(candidates, func(i, j int) bool { return candidates[i].distance < candidates[j].distance })
	checker, ok := a.openIM.(openim.BlockStatusChecker)
	if !ok {
		return items, nil
	}
	for _, c := range candidates {
		blocked, err := checker.IsBlocked(ctx, viewer, c.id)
		if err != nil {
			return nil, err
		}
		if blocked {
			continue
		}
		blocked, err = checker.IsBlocked(ctx, c.id, viewer)
		if err != nil {
			return nil, err
		}
		if !blocked {
			items = append(items, c.peer)
		}
		if len(items) == 12 {
			break
		}
	}
	return items, nil
}

func (a *API) RunNearbyCleanup(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			db, cancel := context.WithTimeout(ctx, 5*time.Second)
			_, _ = a.shortsDB.Exec(db, "DELETE FROM nearby_visibility WHERE expires_at<=now()")
			cancel()
		}
	}
}
