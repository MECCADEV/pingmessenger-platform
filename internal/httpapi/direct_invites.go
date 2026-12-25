package httpapi

import (
	"context"
	"net/http"

	"github.com/valyala/fasthttp"
	"pingmessenger/internal/calls"
)

func (a *API) incomingDirectCalls(ctx *fasthttp.RequestCtx) {
	userID, _, ok := a.authenticated(ctx)
	if !ok {
		writeJSON(ctx, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	if a.callMedia == nil || a.liveKitClientURL == "" {
		writeJSON(ctx, http.StatusServiceUnavailable, map[string]string{"error": "video calling is not configured"})
		return
	}
	items, err := a.videoCalls.PendingDirect(context.Background(), userID)
	if err != nil {
		writeJSON(ctx, http.StatusInternalServerError, map[string]string{"error": "could not load incoming calls"})
		return
	}
	allowed := make([]calls.DirectInvite, 0, len(items))
	for _, item := range items {
		if !a.contextMember(ctx, calls.Direct, item.ContextID, userID) {
			if ctx.Response.StatusCode() == http.StatusForbidden {
				ctx.Response.Reset()
				continue
			}
			return
		}
		allowed = append(allowed, item)
	}
	writeJSON(ctx, http.StatusOK, map[string]any{"items": allowed, "livekit_url": a.liveKitClientURL})
}

func (a *API) declineDirectCall(ctx *fasthttp.RequestCtx) {
	userID, _, ok := a.authenticated(ctx)
	if !ok {
		writeJSON(ctx, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	call, ok := a.callForUser(ctx, ctx.UserValue("callID").(string), userID)
	if !ok {
		return
	}
	if call.ContextType != calls.Direct || call.CreatedBy == userID {
		writeJSON(ctx, http.StatusForbidden, map[string]string{"error": "recipient required"})
		return
	}
	if err := a.videoCalls.DeclineDirect(context.Background(), call.ID, userID); err != nil {
		a.writeCallError(ctx, err)
		return
	}
	ctx.SetStatusCode(http.StatusNoContent)
}
