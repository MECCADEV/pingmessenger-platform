package openim

import (
	"context"
	"errors"
)

var ErrFriendRequestUnavailable = errors.New("friend request unavailable")

const (
	friendRequestPending = 0
	friendRequestAccepted = 1
	friendRequestDeclined = -1
)

type FriendApplication struct {
	FromUserID string `json:"fromUserID"`
	ToUserID string `json:"toUserID"`
	HandleResult int `json:"handleResult"`
}

// RequestFriend uses identities already resolved by the Platform API.
// requesterID must come from the authenticated session.
func (c *HTTPClient) RequestFriend(ctx context.Context, requesterID, recipientID string) error {
	if err := c.checkFriendPair(ctx, requesterID, recipientID); err != nil {
		return err
	}
	payload := struct {
		FromUserID string `json:"fromUserID"`
		ToUserID string `json:"toUserID"`
	}{requesterID, recipientID}
	if err := c.ensureAdminToken(ctx); err != nil {
		return err
	}
	return c.callOnce(ctx, "friend/add_friend", payload, nil)
}

// RespondToFriend applies a decision only for the authenticated recipient of
// a pending OpenIM request. requesterID and recipientID are the stored pair.
func (c *HTTPClient) RespondToFriend(ctx context.Context, actorID, requesterID, recipientID string, accept bool) error {
	if actorID == "" || actorID != recipientID {
		return ErrFriendRequestUnavailable
	}
	if err := c.checkFriendPair(ctx, requesterID, recipientID); err != nil {
		return err
	}
	pair := struct {
		FromUserID string `json:"fromUserID"`
		ToUserID string `json:"toUserID"`
	}{requesterID, recipientID}
	var snapshot struct {
		Requests []FriendApplication `json:"friendRequests"`
	}
	if err := c.call(ctx, "friend/get_designated_friend_apply", pair, &snapshot); err != nil {
		return err
	}
	pending := false
	for _, request := range snapshot.Requests {
		if request.FromUserID == requesterID && request.ToUserID == recipientID && request.HandleResult == friendRequestPending {
			pending = true
			break
		}
	}
	if !pending {
		return ErrFriendRequestUnavailable
	}
	result := friendRequestDeclined
	if accept {
		result = friendRequestAccepted
	}
	payload := struct {
		FromUserID string `json:"fromUserID"`
		ToUserID string `json:"toUserID"`
		HandleResult int `json:"handleResult"`
	}{requesterID, recipientID, result}
	if err := c.ensureAdminToken(ctx); err != nil {
		return err
	}
	return c.callOnce(ctx, "friend/add_friend_response", payload, nil)
}

func (c *HTTPClient) checkFriendPair(ctx context.Context, firstID, secondID string) error {
	if firstID == "" || secondID == "" || firstID == secondID {
		return ErrFriendRequestUnavailable
	}
	for _, pair := range [][2]string{{firstID, secondID}, {secondID, firstID}} {
		blocked, err := c.IsBlocked(ctx, pair[0], pair[1])
		if err != nil {
			return err
		}
		if blocked {
			return ErrFriendRequestUnavailable
		}
	}
	return nil
}
