package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/fasthttp/router"
	"github.com/fasthttp/websocket"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/livekit/protocol/auth"
	"github.com/livekit/protocol/webhook"
	"github.com/valyala/fasthttp"
	"golang.org/x/crypto/bcrypt"
	"pingmessenger/internal/calls"
	"pingmessenger/internal/openim"
)

type createVideoCallInput struct {
	MediaKind   string `json:"media_kind,omitempty" validate:"omitempty,oneof=voice video"`
	ContextType string `json:"context_type" validate:"required,oneof=direct group community"`
	ContextID   string `json:"context_id" validate:"required,min=1,max=256"`
	Password    string `json:"password,omitempty" validate:"omitempty,min=8,max=72"`
}

type joinVideoCallInput struct {
	Password string `json:"password,omitempty" validate:"omitempty,max=72"`
}
type communityCreateInput struct {
	Name string `json:"name" validate:"required,min=1,max=120"`
}
type communityMemberInput struct {
	UserID                string `json:"user_id" validate:"required,uuid4"`
	Role                  string `json:"role" validate:"required,oneof=admin moderator member"`
	CanStartCalls         bool   `json:"can_start_calls"`
	CanRemoveParticipants bool   `json:"can_remove_participants"`
}
type permissionRequestInput struct {
	Capability string `json:"capability" validate:"required,oneof=video screen_share"`
}
type permissionReviewInput struct {
	Decision string `json:"decision" validate:"required,oneof=approved denied"`
}

func (a *API) registerVideoCallRoutes(r *router.Router) {
	r.GET("/v1/communities", a.myCommunities)
	r.GET("/v1/communities/{communityID}", a.myCommunities)
	r.POST("/v1/communities", a.createCallCommunity)
	r.PUT("/v1/communities/{communityID}/members", a.putCallCommunityMember)
	r.DELETE("/v1/communities/{communityID}/members/{userID}", a.deleteCallCommunityMember)
	r.POST("/v1/calls/livekit/webhook", a.liveKitWebhook)
	r.POST("/v1/calls", a.createVideoCall)
	r.GET("/v1/calls", a.listVideoCalls)
	r.GET("/v1/calls/direct/incoming", a.incomingDirectCalls)
	r.POST("/v1/calls/{callID}/decline", a.declineDirectCall)
	r.GET("/v1/calls/{callID}", a.getVideoCall)
	r.GET("/v1/calls/{callID}/ws", a.videoCallWebSocket)
	r.POST("/v1/calls/{callID}/join", a.joinVideoCall)
	r.POST("/v1/calls/{callID}/leave", a.leaveVideoCall)
	r.POST("/v1/calls/{callID}/end", a.endVideoCall)
	r.POST("/v1/calls/{callID}/participants/{userID}/remove", a.removeVideoCallParticipant)
	r.POST("/v1/calls/{callID}/permission-requests", a.createVideoCallPermissionRequest)
	r.GET("/v1/calls/{callID}/permission-requests", a.listVideoCallPermissionRequests)
	r.POST("/v1/calls/{callID}/permission-requests/{requestID}/review", a.reviewVideoCallPermissionRequest)
	r.GET("/v1/call-policies/{contextType}/{contextID}", a.getVideoCallPolicy)
	r.PUT("/v1/call-policies/{contextType}/{contextID}", a.putVideoCallPolicy)
}

func (a *API) createCallCommunity(ctx *fasthttp.RequestCtx) {
	userID, _, ok := a.authenticated(ctx)
	if !ok {
		writeJSON(ctx, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	var req communityCreateInput
	if err := a.DecodeAndValidate(ctx, &req); err != nil {
		writeJSON(ctx, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	id, err := a.videoCalls.CreateCommunity(context.Background(), userID, strings.TrimSpace(req.Name))
	if err != nil {
		writeJSON(ctx, http.StatusInternalServerError, map[string]string{"error": "could not create community"})
		return
	}
	writeJSON(ctx, http.StatusCreated, map[string]any{"community_id": id, "role": "owner"})
}

func (a *API) putCallCommunityMember(ctx *fasthttp.RequestCtx) {
	actor, _, ok := a.authenticated(ctx)
	if !ok {
		writeJSON(ctx, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	communityID := strings.TrimSpace(ctx.UserValue("communityID").(string))
	if _, err := uuid.Parse(communityID); err != nil {
		writeJSON(ctx, http.StatusNotFound, map[string]string{"error": "community not found"})
		return
	}
	var req communityMemberInput
	if err := a.DecodeAndValidate(ctx, &req); err != nil {
		writeJSON(ctx, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	err := a.videoCalls.PutCommunityMember(context.Background(), communityID, actor, req.UserID, calls.MemberRole{Role: req.Role, CanStartCalls: req.CanStartCalls, CanRemoveParticipants: req.CanRemoveParticipants})
	a.writeCallError(ctx, err)
	if err == nil {
		writeJSON(ctx, http.StatusOK, map[string]string{"status": "updated"})
	}
}

func (a *API) deleteCallCommunityMember(ctx *fasthttp.RequestCtx) {
	actor, _, ok := a.authenticated(ctx)
	if !ok {
		writeJSON(ctx, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	communityID := strings.TrimSpace(ctx.UserValue("communityID").(string))
	userID := strings.TrimSpace(ctx.UserValue("userID").(string))
	if _, err := uuid.Parse(communityID); err != nil {
		writeJSON(ctx, http.StatusNotFound, map[string]string{"error": "community not found"})
		return
	}
	if _, err := uuid.Parse(userID); err != nil {
		writeJSON(ctx, http.StatusUnprocessableEntity, map[string]string{"error": "invalid user id"})
		return
	}
	err := a.videoCalls.DeleteCommunityMember(context.Background(), communityID, actor, userID)
	a.writeCallError(ctx, err)
	if err == nil {
		ctx.SetStatusCode(http.StatusNoContent)
	}
}

func (a *API) createVideoCall(ctx *fasthttp.RequestCtx) {
	userID, _, ok := a.authenticated(ctx)
	if !ok {
		writeJSON(ctx, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	if a.callMedia == nil {
		writeJSON(ctx, http.StatusServiceUnavailable, map[string]string{"error": "video calling is not configured"})
		return
	}
	var req createVideoCallInput
	if err := a.DecodeAndValidate(ctx, &req); err != nil {
		writeJSON(ctx, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	typ := calls.ContextType(req.ContextType)
	if typ == calls.Direct && uuid.Validate(strings.TrimSpace(req.ContextID)) != nil {
		writeJSON(ctx, http.StatusUnprocessableEntity, map[string]string{"error": "direct calls require the other participant's user id"})
		return
	}
	if !a.contextMember(ctx, typ, req.ContextID, userID) {
		return
	}
	if typ == calls.Community {
		role, member, err := a.videoCalls.CommunityRole(context.Background(), req.ContextID, userID)
		if err != nil {
			writeJSON(ctx, http.StatusInternalServerError, map[string]string{"error": "could not verify community role"})
			return
		}
		if !member || !canStartCommunityCall(role) {
			writeJSON(ctx, http.StatusForbidden, map[string]string{"error": "community moderators or admins may start calls"})
			return
		}
	}
	hash := ""
	if req.Password != "" {
		encoded, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
		if err != nil {
			writeJSON(ctx, http.StatusInternalServerError, map[string]string{"error": "could not secure call password"})
			return
		}
		hash = string(encoded)
	}
	if req.MediaKind != "" && typ != calls.Direct {
		writeJSON(ctx, http.StatusUnprocessableEntity, map[string]string{"error": "media kind requires a direct call"})
		return
	}
	call, err := a.videoCalls.CreateWithMedia(context.Background(), userID, typ, strings.TrimSpace(req.ContextID), hash, req.MediaKind)
	if err != nil {
		a.writeCallError(ctx, err)
		return
	}
	writeJSON(ctx, http.StatusCreated, map[string]any{"call": call})
}

func (a *API) listVideoCalls(ctx *fasthttp.RequestCtx) {
	userID, _, ok := a.authenticated(ctx)
	if !ok {
		writeJSON(ctx, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	typ := calls.ContextType(strings.TrimSpace(string(ctx.QueryArgs().Peek("context_type"))))
	contextID := strings.TrimSpace(string(ctx.QueryArgs().Peek("context_id")))
	if !a.validCallContext(typ, contextID) {
		writeJSON(ctx, http.StatusUnprocessableEntity, map[string]string{"error": "invalid call context"})
		return
	}
	if !a.contextMember(ctx, typ, contextID, userID) {
		return
	}
	if typ == calls.Direct {
		contextID = canonicalAPIDirectContext(contextID, userID)
	}
	items, err := a.videoCalls.List(context.Background(), typ, contextID, 100)
	if err != nil {
		writeJSON(ctx, http.StatusInternalServerError, map[string]string{"error": "could not list calls"})
		return
	}
	writeJSON(ctx, http.StatusOK, map[string]any{"calls": items})
}

func (a *API) getVideoCall(ctx *fasthttp.RequestCtx) {
	userID, _, ok := a.authenticated(ctx)
	if !ok {
		writeJSON(ctx, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	call, allowed := a.callForUser(ctx, strings.TrimSpace(ctx.UserValue("callID").(string)), userID)
	if !allowed {
		return
	}
	policy, err := a.videoCalls.Policy(context.Background(), call.ContextType, call.ContextID)
	if err != nil {
		writeJSON(ctx, http.StatusInternalServerError, map[string]string{"error": "could not load call settings"})
		return
	}
	count, err := a.videoCalls.CountActive(context.Background(), call.ID)
	if err != nil {
		writeJSON(ctx, http.StatusInternalServerError, map[string]string{"error": "could not load call participants"})
		return
	}
	participants, err := a.videoCalls.Participants(context.Background(), call.ID)
	if err != nil {
		writeJSON(ctx, http.StatusInternalServerError, map[string]string{"error": "could not load call participants"})
		return
	}
	writeJSON(ctx, http.StatusOK, map[string]any{"call": call, "policy": policy, "participant_count": count, "participants": participants})
}

func (a *API) joinVideoCall(ctx *fasthttp.RequestCtx) {
	userID, _, ok := a.authenticated(ctx)
	if !ok {
		writeJSON(ctx, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	if a.callMedia == nil {
		writeJSON(ctx, http.StatusServiceUnavailable, map[string]string{"error": "video calling is not configured"})
		return
	}
	call, allowed := a.callForUser(ctx, strings.TrimSpace(ctx.UserValue("callID").(string)), userID)
	if !allowed {
		return
	}
	var req joinVideoCallInput
	if len(ctx.PostBody()) > 0 {
		if err := a.DecodeAndValidate(ctx, &req); err != nil {
			writeJSON(ctx, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
			return
		}
	}
	hash, err := a.videoCalls.CallPasswordHash(context.Background(), call.ID)
	if err != nil {
		a.writeCallError(ctx, err)
		return
	}
	passwordOK := hash == ""
	if hash != "" && req.Password != "" {
		passwordOK = bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.Password)) == nil
	}
	if hash != "" && !passwordOK {
		writeJSON(ctx, http.StatusUnauthorized, map[string]string{"error": "invalid call password"})
		return
	}
	policy, err := a.videoCalls.Policy(context.Background(), call.ContextType, call.ContextID)
	if err != nil {
		writeJSON(ctx, http.StatusInternalServerError, map[string]string{"error": "could not load call settings"})
		return
	}
	p, err := a.videoCalls.Join(context.Background(), call.ID, userID, passwordOK, policy.MaxParallelVideo, policy.MaxParallelScreenShare, policy.ScreenShareEnabled)
	if err != nil {
		a.writeCallError(ctx, err)
		return
	}
	if !p.CanPublishVideo {
		_, _ = a.videoCalls.CreatePermissionRequest(context.Background(), call.ID, userID, "video")
	}
	if !policy.ScreenShareEnabled || policy.MaxParallelScreenShare == 0 {
		p.CanShareScreen = false
	}
	if policy.ScreenShareEnabled && policy.MaxParallelScreenShare > 0 && !p.CanShareScreen {
		_, _ = a.videoCalls.CreatePermissionRequest(context.Background(), call.ID, userID, "screen_share")
	}
	token, err := a.callMedia.JoinToken(call.RoomName, userID, p.CanPublishVideo, p.CanShareScreen)
	if err != nil {
		_ = a.videoCalls.Leave(context.Background(), call.ID, userID, false)
		writeJSON(ctx, http.StatusBadGateway, map[string]string{"error": "media service could not issue a room token"})
		return
	}
	writeJSON(ctx, http.StatusOK, map[string]any{"call": call, "participant": p, "livekit_url": a.liveKitClientURL, "token": token, "expires_in_seconds": 600})
}

func (a *API) leaveVideoCall(ctx *fasthttp.RequestCtx) {
	userID, _, ok := a.authenticated(ctx)
	if !ok {
		writeJSON(ctx, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	call, allowed := a.callForUser(ctx, strings.TrimSpace(ctx.UserValue("callID").(string)), userID)
	if !allowed {
		return
	}
	err := a.videoCalls.Leave(context.Background(), call.ID, userID, false)
	a.writeCallError(ctx, err)
	if err == nil {
		ctx.SetStatusCode(http.StatusNoContent)
	}
}

func (a *API) endVideoCall(ctx *fasthttp.RequestCtx) {
	userID, _, ok := a.authenticated(ctx)
	if !ok {
		writeJSON(ctx, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	call, allowed := a.callForUser(ctx, strings.TrimSpace(ctx.UserValue("callID").(string)), userID)
	if !allowed {
		return
	}
	err := a.videoCalls.End(context.Background(), call.ID, userID)
	if err != nil {
		a.writeCallError(ctx, err)
		return
	}
	if a.callMedia != nil {
		_ = a.callMedia.DeleteRoom(context.Background(), call.RoomName)
	}
	ctx.SetStatusCode(http.StatusNoContent)
}

func (a *API) removeVideoCallParticipant(ctx *fasthttp.RequestCtx) {
	actor, _, ok := a.authenticated(ctx)
	if !ok {
		writeJSON(ctx, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	call, allowed := a.callForUser(ctx, strings.TrimSpace(ctx.UserValue("callID").(string)), actor)
	if !allowed {
		return
	}
	target := strings.TrimSpace(ctx.UserValue("userID").(string))
	if _, err := uuid.Parse(target); err != nil {
		writeJSON(ctx, http.StatusUnprocessableEntity, map[string]string{"error": "invalid user id"})
		return
	}
	if actor != call.CreatedBy && !a.canModerateCall(ctx, call, actor) {
		writeJSON(ctx, http.StatusForbidden, map[string]string{"error": "participant removal is not permitted"})
		return
	}
	if a.callMedia != nil {
		_ = a.callMedia.RemoveParticipant(context.Background(), call.RoomName, target)
	}
	err := a.videoCalls.Leave(context.Background(), call.ID, target, true)
	a.writeCallError(ctx, err)
	if err == nil {
		ctx.SetStatusCode(http.StatusNoContent)
	}
}

func (a *API) createVideoCallPermissionRequest(ctx *fasthttp.RequestCtx) {
	userID, _, ok := a.authenticated(ctx)
	if !ok {
		writeJSON(ctx, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	call, allowed := a.callForUser(ctx, strings.TrimSpace(ctx.UserValue("callID").(string)), userID)
	if !allowed {
		return
	}
	var req permissionRequestInput
	if err := a.DecodeAndValidate(ctx, &req); err != nil {
		writeJSON(ctx, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	p, err := a.videoCalls.CreatePermissionRequest(context.Background(), call.ID, userID, req.Capability)
	a.writeCallError(ctx, err)
	if err == nil {
		writeJSON(ctx, http.StatusCreated, map[string]any{"request": p})
	}
}

func (a *API) reviewVideoCallPermissionRequest(ctx *fasthttp.RequestCtx) {
	actor, _, ok := a.authenticated(ctx)
	if !ok {
		writeJSON(ctx, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	call, allowed := a.callForUser(ctx, strings.TrimSpace(ctx.UserValue("callID").(string)), actor)
	if !allowed {
		return
	}
	if actor != call.CreatedBy && !a.canReviewCall(call, actor) {
		writeJSON(ctx, http.StatusForbidden, map[string]string{"error": "permission review is not allowed"})
		return
	}
	var req permissionReviewInput
	if err := a.DecodeAndValidate(ctx, &req); err != nil {
		writeJSON(ctx, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	p, err := a.videoCalls.ResolvePermission(context.Background(), call.ID, strings.TrimSpace(ctx.UserValue("requestID").(string)), actor, req.Decision)
	a.writeCallError(ctx, err)
	if err != nil {
		return
	}
	if req.Decision == "approved" && a.callMedia != nil {
		part, partErr := a.videoCalls.Participant(context.Background(), call.ID, p.UserID)
		if partErr == nil {
			videoAllowed := part.CanPublishVideo || p.Capability == "video"
			screenAllowed := part.CanShareScreen || p.Capability == "screen_share"
			_ = a.callMedia.SetParticipantPermissions(context.Background(), call.RoomName, p.UserID, videoAllowed, screenAllowed)
		}
	}
	writeJSON(ctx, http.StatusOK, map[string]any{"request": p})
}

func (a *API) listVideoCallPermissionRequests(ctx *fasthttp.RequestCtx) {
	actor, _, ok := a.authenticated(ctx)
	if !ok {
		writeJSON(ctx, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	call, allowed := a.callForUser(ctx, strings.TrimSpace(ctx.UserValue("callID").(string)), actor)
	if !allowed {
		return
	}
	if actor != call.CreatedBy && !a.canReviewCall(call, actor) {
		writeJSON(ctx, http.StatusForbidden, map[string]string{"error": "permission review is not allowed"})
		return
	}
	items, err := a.videoCalls.PermissionRequests(context.Background(), call.ID)
	if err != nil {
		writeJSON(ctx, http.StatusInternalServerError, map[string]string{"error": "could not load permission requests"})
		return
	}
	writeJSON(ctx, http.StatusOK, map[string]any{"requests": items})
}

func (a *API) getVideoCallPolicy(ctx *fasthttp.RequestCtx) {
	userID, _, ok := a.authenticated(ctx)
	if !ok {
		writeJSON(ctx, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	typ := calls.ContextType(strings.TrimSpace(ctx.UserValue("contextType").(string)))
	id := strings.TrimSpace(ctx.UserValue("contextID").(string))
	if !a.validCallContext(typ, id) {
		writeJSON(ctx, http.StatusUnprocessableEntity, map[string]string{"error": "invalid call context"})
		return
	}
	if !a.contextMember(ctx, typ, id, userID) {
		return
	}
	if typ == calls.Direct {
		id = canonicalAPIDirectContext(id, userID)
	}
	p, err := a.videoCalls.Policy(context.Background(), typ, id)
	if err != nil {
		writeJSON(ctx, http.StatusInternalServerError, map[string]string{"error": "could not load call settings"})
		return
	}
	writeJSON(ctx, http.StatusOK, map[string]any{"policy": p})
}

func (a *API) putVideoCallPolicy(ctx *fasthttp.RequestCtx) {
	userID, _, ok := a.authenticated(ctx)
	if !ok {
		writeJSON(ctx, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	typ := calls.ContextType(strings.TrimSpace(ctx.UserValue("contextType").(string)))
	id := strings.TrimSpace(ctx.UserValue("contextID").(string))
	if !a.validCallContext(typ, id) {
		writeJSON(ctx, http.StatusUnprocessableEntity, map[string]string{"error": "invalid call context"})
		return
	}
	if !a.contextAdmin(ctx, typ, id, userID) {
		return
	}
	var req calls.PolicyInput
	if err := a.DecodeAndValidate(ctx, &req); err != nil {
		writeJSON(ctx, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	p, err := a.videoCalls.PutPolicy(context.Background(), userID, typ, id, req)
	if err != nil {
		a.writeCallError(ctx, err)
		return
	}
	writeJSON(ctx, http.StatusOK, map[string]any{"policy": p})
}

func (a *API) videoCallWebSocket(ctx *fasthttp.RequestCtx) {
	userID, _, ok := a.authenticated(ctx)
	if !ok {
		writeJSON(ctx, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	call, allowed := a.callForUser(ctx, strings.TrimSpace(ctx.UserValue("callID").(string)), userID)
	if !allowed {
		return
	}
	afterID, _ := strconv.ParseInt(string(ctx.QueryArgs().Peek("after")), 10, 64)
	if afterID < 0 {
		afterID = 0
	}
	upgrader := websocket.FastHTTPUpgrader{HandshakeTimeout: 10 * time.Second, CheckOrigin: func(ctx *fasthttp.RequestCtx) bool {
		origin := strings.TrimSpace(string(ctx.Request.Header.Peek("Origin")))
		return origin == "" || strings.Contains(origin, string(ctx.Host()))
	}}
	if err := upgrader.Upgrade(ctx, func(conn *websocket.Conn) {
		defer conn.Close()
		conn.SetReadLimit(4096)
		lastID := afterID
		closed := make(chan struct{})
		go func() {
			for {
				if _, _, e := conn.ReadMessage(); e != nil {
					close(closed)
					return
				}
			}
		}()
		poll := time.NewTicker(400 * time.Millisecond)
		defer poll.Stop()
		ping := time.NewTicker(25 * time.Second)
		defer ping.Stop()
		for {
			select {
			case <-closed:
				return
			case <-poll.C:
				events, e := a.videoCalls.Events(context.Background(), call.ID, lastID, 100)
				if e != nil {
					continue
				}
				for _, event := range events {
					if event.ID <= lastID {
						continue
					}
					if e = conn.WriteJSON(map[string]any{"type": event.Type, "event_id": event.ID, "version": event.Version, "call_id": event.CallID, "payload": event.Payload, "created_at": event.CreatedAt}); e != nil {
						return
					}
					lastID = event.ID
				}
			case <-ping.C:
				if e := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)); e != nil {
					return
				}
			}
		}
	}); err != nil {
		return
	}
}

func (a *API) liveKitWebhook(ctx *fasthttp.RequestCtx) {
	if a.liveKitAPIKey == "" || a.liveKitAPISecret == "" {
		writeJSON(ctx, http.StatusServiceUnavailable, map[string]string{"error": "LiveKit webhook is not configured"})
		return
	}
	body := append([]byte(nil), ctx.PostBody()...)
	request, err := http.NewRequest(http.MethodPost, "http://localhost/v1/calls/livekit/webhook", strings.NewReader(string(body)))
	if err != nil {
		writeJSON(ctx, http.StatusBadRequest, map[string]string{"error": "invalid webhook request"})
		return
	}
	if token := string(ctx.Request.Header.Peek("Authorization")); token != "" {
		request.Header.Set("Authorization", token)
	}
	event, err := webhook.ReceiveWebhookEvent(request, auth.NewSimpleKeyProvider(a.liveKitAPIKey, a.liveKitAPISecret))
	if err != nil {
		writeJSON(ctx, http.StatusUnauthorized, map[string]string{"error": "invalid LiveKit webhook signature"})
		return
	}
	room := ""
	identity := ""
	if event.Room != nil {
		room = event.Room.Name
	}
	if event.Participant != nil {
		identity = event.Participant.Identity
	}
	if room != "" {
		call, findErr := a.videoCalls.ByRoom(context.Background(), room)
		if findErr == nil {
			createdAt := time.Unix(event.CreatedAt, 0).UTC()
			if event.Event == "participant_joined" || event.Event == "participant_left" {
				if identity != "" {
					_ = a.videoCalls.ApplyLiveKitEvent(context.Background(), event.Id, call.ID, event.Event, identity, createdAt)
				}
			} else if event.Event == "room_finished" {
				_ = a.videoCalls.ApplyLiveKitEvent(context.Background(), event.Id, call.ID, event.Event, "", createdAt)
			}
		}
	}
	ctx.SetStatusCode(http.StatusOK)
}

func (a *API) callForUser(ctx *fasthttp.RequestCtx, id, userID string) (*calls.Call, bool) {
	if uuid.Validate(id) != nil {
		writeJSON(ctx, http.StatusNotFound, map[string]string{"error": "call not found"})
		return nil, false
	}
	call, err := a.videoCalls.Get(context.Background(), id)
	if err != nil {
		a.writeCallError(ctx, err)
		return nil, false
	}
	if !a.contextMember(ctx, call.ContextType, call.ContextID, userID) {
		return nil, false
	}
	return call, true
}

func (a *API) contextMember(ctx *fasthttp.RequestCtx, typ calls.ContextType, id, userID string) bool {
	if !a.validCallContext(typ, id) {
		writeJSON(ctx, http.StatusUnprocessableEntity, map[string]string{"error": "invalid call context"})
		return false
	}
	switch typ {
	case calls.Direct:
		parts := strings.Split(id, ":")
		peerID := id
		if len(parts) == 2 {
			if parts[0] == userID {
				peerID = parts[1]
			} else if parts[1] == userID {
				peerID = parts[0]
			} else {
				writeJSON(ctx, http.StatusForbidden, map[string]string{"error": "not a direct call participant"})
				return false
			}
		}
		if peerID == userID {
			writeJSON(ctx, http.StatusUnprocessableEntity, map[string]string{"error": "a direct call requires another participant"})
			return false
		}
		peerOpenIMID, peerErr := a.users.OpenIMUserID(context.Background(), peerID)
		selfOpenIMID, selfErr := a.users.OpenIMUserID(context.Background(), userID)
		if peerErr != nil || selfErr != nil || peerOpenIMID == "" || selfOpenIMID == "" {
			writeJSON(ctx, http.StatusBadGateway, map[string]string{"error": "OpenIM identity unavailable"})
			return false
		}
		friends, friendErr := a.openIM.ListFriendIDs(context.Background(), &openim.ListFriendIDsRequest{UserID: selfOpenIMID})
		if friendErr != nil {
			writeJSON(ctx, http.StatusBadGateway, map[string]string{"error": "could not verify direct chat participants"})
			return false
		}
		if !containsString(friends, peerOpenIMID) {
			writeJSON(ctx, http.StatusForbidden, map[string]string{"error": "direct call requires an existing chat contact"})
			return false
		}
		for _, pair := range [][2]string{{userID, peerID}, {peerID, userID}} {
			blocked, err := a.storyOwnerBlocked(context.Background(), pair[0], pair[1])
			if err != nil {
				writeJSON(ctx, http.StatusBadGateway, map[string]string{"error": "cannot verify call permissions"})
				return false
			}
			if blocked {
				writeJSON(ctx, http.StatusForbidden, map[string]string{"error": "direct call not permitted"})
				return false
			}
		}
		return true
	case calls.Group:
		openID, err := a.users.OpenIMUserID(context.Background(), userID)
		if err != nil || openID == "" {
			writeJSON(ctx, http.StatusBadGateway, map[string]string{"error": "OpenIM identity unavailable"})
			return false
		}
		_, member, err := a.openIM.GetGroupMemberRole(context.Background(), id, openID)
		if err != nil {
			writeJSON(ctx, http.StatusBadGateway, map[string]string{"error": "could not verify group membership"})
			return false
		}
		if !member {
			writeJSON(ctx, http.StatusForbidden, map[string]string{"error": "group membership required"})
			return false
		}
		return true
	case calls.Community:
		_, member, err := a.videoCalls.CommunityRole(context.Background(), id, userID)
		if err != nil {
			writeJSON(ctx, http.StatusInternalServerError, map[string]string{"error": "could not verify community membership"})
			return false
		}
		if !member {
			writeJSON(ctx, http.StatusForbidden, map[string]string{"error": "community membership required"})
			return false
		}
		return true
	default:
		writeJSON(ctx, http.StatusUnprocessableEntity, map[string]string{"error": "invalid call context"})
		return false
	}
}

func (a *API) contextAdmin(ctx *fasthttp.RequestCtx, typ calls.ContextType, id, userID string) bool {
	if !a.contextMember(ctx, typ, id, userID) {
		return false
	}
	switch typ {
	case calls.Direct:
		writeJSON(ctx, http.StatusForbidden, map[string]string{"error": "direct call policy is not group-managed"})
		return false
	case calls.Group:
		openID, err := a.users.OpenIMUserID(context.Background(), userID)
		if err != nil {
			writeJSON(ctx, http.StatusBadGateway, map[string]string{"error": "OpenIM identity unavailable"})
			return false
		}
		role, _, err := a.openIM.GetGroupMemberRole(context.Background(), id, openID)
		if err != nil {
			writeJSON(ctx, http.StatusBadGateway, map[string]string{"error": "could not verify group role"})
			return false
		}
		if !isChannelAdminRole(role) {
			writeJSON(ctx, http.StatusForbidden, map[string]string{"error": "group admin permission required"})
			return false
		}
		return true
	case calls.Community:
		role, _, err := a.videoCalls.CommunityRole(context.Background(), id, userID)
		if err != nil {
			writeJSON(ctx, http.StatusInternalServerError, map[string]string{"error": "could not verify community role"})
			return false
		}
		if role.Role != "owner" && role.Role != "admin" {
			writeJSON(ctx, http.StatusForbidden, map[string]string{"error": "community admin permission required"})
			return false
		}
		return true
	}
	return false
}

func (a *API) canModerateCall(ctx *fasthttp.RequestCtx, call *calls.Call, userID string) bool {
	policy, err := a.videoCalls.Policy(context.Background(), call.ContextType, call.ContextID)
	if err != nil || !policy.AllowParticipantRemoval {
		return false
	}
	switch call.ContextType {
	case calls.Group:
		openID, err := a.users.OpenIMUserID(context.Background(), userID)
		if err != nil {
			return false
		}
		role, member, err := a.openIM.GetGroupMemberRole(context.Background(), call.ContextID, openID)
		return err == nil && member && isChannelAdminRole(role)
	case calls.Community:
		role, member, err := a.videoCalls.CommunityRole(context.Background(), call.ContextID, userID)
		return err == nil && member && role.CanRemoveParticipants && (role.Role == "owner" || role.Role == "admin" || role.Role == "moderator")
	default:
		return false
	}
}

func (a *API) canReviewCall(call *calls.Call, userID string) bool {
	switch call.ContextType {
	case calls.Group:
		openID, err := a.users.OpenIMUserID(context.Background(), userID)
		if err != nil {
			return false
		}
		role, member, err := a.openIM.GetGroupMemberRole(context.Background(), call.ContextID, openID)
		return err == nil && member && isChannelAdminRole(role)
	case calls.Community:
		role, member, err := a.videoCalls.CommunityRole(context.Background(), call.ContextID, userID)
		return err == nil && member && (role.Role == "owner" || role.Role == "admin" || role.Role == "moderator")
	default:
		return false
	}
}

func canStartCommunityCall(role calls.MemberRole) bool {
	return role.Role == "owner" || role.Role == "admin" || role.Role == "moderator" || role.CanStartCalls
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func (a *API) validCallContext(typ calls.ContextType, id string) bool {
	switch typ {
	case calls.Direct:
		parts := strings.Split(id, ":")
		if uuid.Validate(id) == nil {
			return true
		}
		return len(parts) == 2 && parts[0] != parts[1] && uuid.Validate(parts[0]) == nil && uuid.Validate(parts[1]) == nil
	case calls.Group:
		return len(id) > 0 && len(id) <= 128 && strings.TrimSpace(id) == id
	case calls.Community:
		return uuid.Validate(id) == nil
	}
	return false
}

func canonicalAPIDirectContext(contextID, userID string) string {
	parts := strings.Split(contextID, ":")
	peerID := contextID
	if len(parts) == 2 {
		peerID = parts[0]
		if peerID == userID {
			peerID = parts[1]
		}
	}
	if peerID > userID {
		peerID, userID = userID, peerID
	}
	return peerID + ":" + userID
}

func (a *API) writeCallError(ctx *fasthttp.RequestCtx, err error) {
	switch {
	case err == nil:
		return
	case errors.Is(err, calls.ErrNotFound), errors.Is(err, pgx.ErrNoRows):
		writeJSON(ctx, http.StatusNotFound, map[string]string{"error": "call or community not found"})
	case errors.Is(err, calls.ErrPermission), errors.Is(err, calls.ErrNotMember):
		writeJSON(ctx, http.StatusForbidden, map[string]string{"error": "permission denied"})
	case errors.Is(err, calls.ErrCapacity):
		writeJSON(ctx, http.StatusConflict, map[string]string{"error": "call participant limit reached"})
	case errors.Is(err, calls.ErrPassword):
		writeJSON(ctx, http.StatusUnauthorized, map[string]string{"error": "invalid call password"})
	case errors.Is(err, calls.ErrRequestExists):
		writeJSON(ctx, http.StatusConflict, map[string]string{"error": "permission request is already pending"})
	case errors.Is(err, calls.ErrConflict):
		writeJSON(ctx, http.StatusConflict, map[string]string{"error": "an active call already exists for this context"})
	default:
		writeJSON(ctx, http.StatusInternalServerError, map[string]string{"error": "video call operation failed", "detail": fmt.Sprint(err)})
	}
}

var _ = openim.GroupInfo{}
