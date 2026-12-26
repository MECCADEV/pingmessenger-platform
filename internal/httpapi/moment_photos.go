package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image/jpeg"
	"io"
	"mime/multipart"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/valyala/fasthttp"
)

func momentPhotos(form *multipart.Form, mime string, primary []byte) ([][]byte, bool) {
	files := form.File["photos"]
	if len(files) == 0 {
		return nil, true
	}
	if len(files) > 8 || mime != "image/jpeg" || len(form.File["media"]) != 1 || !validMomentJPEG(primary) {
		return nil, false
	}
	total := len(primary)
	photos := make([][]byte, 0, len(files))
	for _, file := range files {
		if file.Header.Get("Content-Type") != "image/jpeg" || file.Size > 1<<20 {
			return nil, false
		}
		r, err := file.Open()
		if err != nil {
			return nil, false
		}
		data, err := io.ReadAll(io.LimitReader(r, 1<<20+1))
		r.Close()
		total += len(data)
		if err != nil || total > 10<<20 || !validMomentJPEG(data) {
			return nil, false
		}
		photos = append(photos, data)
	}
	return photos, true
}
func validMomentJPEG(data []byte) bool {
	if len(data) > 1<<20 {
		return false
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width > 1600 || cfg.Height > 1600 {
		return false
	}
	_, err = jpeg.Decode(bytes.NewReader(data))
	return err == nil
}
func momentPhotoHash(base string, photos [][]byte) string {
	hash := sha256.New()
	hash.Write([]byte(base))
	for _, photo := range photos {
		digest := sha256.Sum256(photo)
		hash.Write(digest[:])
	}
	return hex.EncodeToString(hash.Sum(nil))
}
func (a *API) readMomentPhotos(req *fasthttp.RequestCtx) {
	req.Response.Header.Set("Cache-Control", "no-store")
	user, _, ok := a.authenticated(req)
	if !ok {
		writeJSON(req, 401, map[string]string{"error": "unauthorized"})
		return
	}
	if !a.enforceRate(req, "moment-photos", user, 60, 600) {
		return
	}
	story, _ := req.UserValue("storyID").(string)
	if uuid.Validate(story) != nil {
		writeJSON(req, 404, map[string]string{"error": "not found"})
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	_, err := a.momentAccess(ctx, user, story)
	if errors.Is(err, pgx.ErrNoRows) {
		writeJSON(req, 404, map[string]string{"error": "not found"})
		return
	}
	if err == nil {
		var rows pgx.Rows
		rows, err = a.shortsDB.Query(ctx, "SELECT photo FROM moment_photos WHERE story_id=$1 ORDER BY position", story)
		if err == nil {
			photos, readErr := pgx.CollectRows(rows, pgx.RowTo[[]byte])
			if readErr == nil {
				writeJSON(req, 200, map[string][][]byte{"photos": photos})
				return
			}
		}
	}
	writeJSON(req, 503, map[string]string{"error": "unavailable"})
}
