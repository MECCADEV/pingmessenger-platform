package httpapi

import (
	"context"
	"encoding/json"
	"errors"

	"pingmessenger/internal/calls"
	"pingmessenger/internal/messages"
	"pingmessenger/internal/openim"
)

var errDirectPushUnconfirmed = errors.New("direct call push delivery unconfirmed")

func directPushKind(item calls.PushDelivery) string {
	kind, _ := item.Payload["kind"].(string)
	if item.Payload["call_id"] != item.CallID || (kind != "voice" && kind != "video") {
		return ""
	}
	return kind
}

func (a *API) sendDirectCallPush(ctx context.Context, item calls.PushDelivery) error {
	kind := directPushKind(item)
	if kind == "" {
		return nil
	}
	if a.videoCalls == nil || a.notificationPreferences == nil || a.users == nil {
		return errors.New("direct notification dependencies unavailable")
	}
	allowed, err := a.videoCalls.DirectPushEligible(ctx, item, kind)
	if err != nil || !allowed {
		return err
	}
	sender, err := a.users.OpenIMUserID(ctx, item.CreatorID)
	if err != nil {
		return err
	}
	receiver, err := a.users.OpenIMUserID(ctx, item.RecipientUserID)
	if err != nil {
		return err
	}
	if sender == "" || receiver == "" || sender == receiver {
		return nil
	}
	friends, err := a.openIM.ListFriendIDs(ctx, &openim.ListFriendIDsRequest{UserID: receiver})
	if err != nil || !containsString(friends, sender) {
		return err
	}
	for _, pair := range [][2]string{{item.CreatorID, item.RecipientUserID}, {item.RecipientUserID, item.CreatorID}} {
		blocked, err := a.storyOwnerBlocked(ctx, pair[0], pair[1])
		if err != nil || blocked {
			return err
		}
	}
	global, err := a.notificationPreferences.GetGlobal(ctx, item.RecipientUserID)
	if err != nil || !global.Enabled || global.Mode != "all" {
		return err
	}
	first, second := sender, receiver
	if first > second {
		first, second = second, first
	}
	prefs, err := a.notificationPreferences.GetConversation(ctx, item.RecipientUserID, "si_"+first+"_"+second)
	if err != nil || !prefs.Enabled || prefs.Mode != "all" {
		return err
	}
	allowed, err = a.videoCalls.DirectPushEligible(ctx, item, kind)
	if err != nil || !allowed {
		return err
	}
	request, err := directPushRequest(sender, receiver, item.CallID, kind)
	if err != nil {
		return err
	}
	reserved, err := a.videoCalls.ReserveDirectPush(ctx, item)
	if err != nil || !reserved {
		return err
	}
	if _, err = a.openIM.SendCustomMessage(ctx, request); err != nil {
		if errors.Is(err, openim.ErrMessageNotSent) && item.Attempts < 3 {
			return err
		}
		return errDirectPushUnconfirmed
	}
	return nil
}

func directPushRequest(sender, receiver, callID, kind string) (*openim.SendCustomMessageRequest, error) {
	title := "Voice call"
	if kind == "video" {
		title = "Video call"
	}
	payload, err := json.Marshal(map[string]any{
		"schema": "pingmessenger.call_invite.v1", "type": "call_invite", "version": 1,
		"data": map[string]any{"call_id": callID, "kind": kind},
	})
	if err != nil {
		return nil, err
	}
	return &openim.SendCustomMessageRequest{
		SingleAttempt: true,
		SendID:        sender, RecvID: receiver, SessionType: 1, ContentType: messages.ContentTypeCustom,
		Content:         map[string]any{"data": string(payload), "extension": `{"schema":"pingmessenger.call_invite.v1","render":"call_invite"}`, "description": "Incoming " + title},
		OfflinePushInfo: map[string]any{"title": title, "desc": "Incoming call", "ex": string(payload)},
		Ex:              `{"source":"pingmessenger-platform","kind":"call_invite"}`,
	}, nil
}
