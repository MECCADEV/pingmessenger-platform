package httpapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/valyala/fasthttp"
	"pingmessenger/internal/auth"
)

type issueRecoveryKeyRequest struct {
	CurrentPassword string `json:"current_password" validate:"required,max=256"`
}

type resetRecoveryKeyRequest struct {
	RecoveryKey string `json:"recovery_key" validate:"required,len=39"`
	NewPassword string `json:"new_password" validate:"required,min=6,max=256"`
}

func (a *API) issueAccountRecoveryKey(ctx *fasthttp.RequestCtx) {
	ctx.Response.Header.Set("Cache-Control", "no-store")
	userID, sessionID, ok := a.authenticated(ctx)
	if !ok {
		writeJSON(ctx, 401, map[string]string{"error": "unauthorized"})
		return
	}
	if !a.enforceRate(ctx, "recovery-key-issue", userID, 5, 30) {
		return
	}
	var input issueRecoveryKeyRequest
	if err := a.DecodeAndValidate(ctx, &input); err != nil {
		writeJSON(ctx, 422, map[string]string{"error": "invalid request"})
		return
	}
	db, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	account, err := a.users.PasswordLoginByID(db, userID)
	if err != nil || !auth.VerifyPassword(input.CurrentPassword, account.PasswordHash) {
		writeJSON(ctx, 401, map[string]string{"error": "invalid current password"})
		return
	}
	key, err := auth.NewAccountRecoveryKey()
	if err == nil {
		var digest string
		digest, err = auth.AccountRecoveryKeyHash(a.otpSecret, key)
		if err == nil {
			err = a.users.IssueAccountRecoveryKey(db, userID, sessionID, account.PasswordHash, digest)
		}
	}
	if err != nil {
		writeJSON(ctx, 503, map[string]string{"error": "recovery unavailable"})
		return
	}
	writeJSON(ctx, http.StatusOK, map[string]string{"recovery_key": key})
}

func (a *API) resetWithAccountRecoveryKey(ctx *fasthttp.RequestCtx) {
	ctx.Response.Header.Set("Cache-Control", "no-store")
	if !a.enforceRate(ctx, "recovery-key-reset", requestIP(ctx), 5, 5) {
		return
	}
	var input resetRecoveryKeyRequest
	if err := a.DecodeAndValidate(ctx, &input); err != nil {
		writeJSON(ctx, 422, map[string]string{"error": "invalid request"})
		return
	}
	invalid := func() { writeJSON(ctx, 401, map[string]string{"error": "invalid recovery key"}) }
	keyHash, err := auth.AccountRecoveryKeyHash(a.otpSecret, input.RecoveryKey)
	if err != nil {
		invalid()
		return
	}
	passwordHash, err := auth.HashPassword(input.NewPassword)
	if err != nil {
		writeJSON(ctx, 503, map[string]string{"error": "recovery unavailable"})
		return
	}
	db, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	pingID, openID, platforms, err := a.users.ResetWithAccountRecoveryKey(db, keyHash, passwordHash)
	if errors.Is(err, auth.ErrInvalidRecoveryKey) {
		invalid()
		return
	}
	if err != nil {
		writeJSON(ctx, 503, map[string]string{"error": "recovery unavailable"})
		return
	}
	revoked := a.revokeRecoverySessions(openID, platforms)
	writeJSON(ctx, 200, map[string]any{"status": "password changed", "ping_id": pingID, "openim_sessions_revoked": revoked})
}
