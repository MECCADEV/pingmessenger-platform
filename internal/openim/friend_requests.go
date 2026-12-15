package openim

import (
	"context"
	"errors"
)

var ErrFriendRequestUnavailable = errors.New("friend request unavailable")

const (
	friendRequestWebPlatformID = 5
	friendRequestPending = 0
	friendRequestAccepted = 1
	friendRequestDeclined = -1
)

type FriendApplication struct {
	FromUserID string `json:"fromUserID"`
	FromNickname string `json:"fromNickname"`
	ToUserID string `json:"toUserID"`
	HandleResult int `json:"handleResult"`
	CreateTime int64 `json:"createTime"`
}

// RequestFriend uses identities already resolved by the Platform API.
// requesterID must come from the authenticated session.
func (c *HTTPClient) RequestFriend(ctx context.Context, requesterID, recipientID, token string) error {
	if err := c.checkFriendPair(ctx, requesterID, recipientID); err != nil {
		return err
	}
	payload := struct {
		FromUserID string `json:"fromUserID"`
		ToUserID string `json:"toUserID"`
	}{requesterID, recipientID}
	if err := c.checkFriendUserToken(ctx, requesterID, token); err != nil {
		return err
	}
	return c.callWithToken(ctx, token, "friend/add_friend", payload, nil)
}

// RespondToFriend applies a decision only for the authenticated recipient of
// a pending OpenIM request. requesterID and recipientID are the stored pair.
func (c *HTTPClient) RespondToFriend(ctx context.Context, actorID, requesterID, recipientID, token string, accept bool) error {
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
	if err := c.checkFriendUserToken(ctx, actorID, token); err != nil {
		return err
	}
	if err := c.callWithToken(ctx, token, "friend/get_designated_friend_apply", pair, &snapshot); err != nil {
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
	return c.callWithToken(ctx, token, "friend/add_friend_response", payload, nil)
}

// ListIncomingFriendApplications reads pending requests as the authenticated
// recipient. The platform must supply the recipient from its web session.
func (c *HTTPClient) ListIncomingFriendApplications(ctx context.Context, recipientID, token string, page int) ([]FriendApplication, error) {
	if recipientID == "" || page < 1 || page > 100 {
		return nil, ErrFriendRequestUnavailable
	}
	if err := c.checkFriendUserToken(ctx, recipientID, token); err != nil {
		return nil, err
	}
	payload := struct {
		UserID string `json:"userID"`
		Pagination struct {
			PageNumber int `json:"pageNumber"`
			ShowNumber int `json:"showNumber"`
		} `json:"pagination"`
		HandleResults []int `json:"handleResults"`
	}{UserID: recipientID, HandleResults: []int{friendRequestPending}}
	payload.Pagination.PageNumber = page
	payload.Pagination.ShowNumber = 20
	var response struct {
		Requests []FriendApplication `json:"FriendRequests"`
	}
	if err := c.callWithToken(ctx, token, "friend/get_friend_apply_list", payload, &response); err != nil {
		return nil, err
	}
	visible := make([]FriendApplication, 0, len(response.Requests))
	for _, request := range response.Requests {
		if request.ToUserID != recipientID || request.HandleResult != friendRequestPending {
			continue
		}
		if err := c.checkFriendPair(ctx, request.FromUserID, recipientID); err != nil {
			if errors.Is(err, ErrFriendRequestUnavailable) {
				continue
			}
			return nil, err
		}
		visible = append(visible, request)
	}
	return visible, nil
}

// Reuse the server-held web session token. Issuing a new token can revoke
// existing sessions under OpenIM's multi-login policy.
func (c *HTTPClient) checkFriendUserToken(ctx context.Context, actorID, token string) error {
	if actorID == "" || token == "" || token == c.currentToken() {
		return ErrFriendRequestUnavailable
	}
	request := struct {
		Token string `json:"token"`
	}{Token: token}
	var claims struct {
		UserID string `json:"userID"`
		PlatformID int `json:"platformID"`
	}
	if err := c.callWithToken(ctx, token, "auth/parse_token", request, &claims); err != nil {
		return ErrFriendRequestUnavailable
	}
	if claims.UserID != actorID || claims.PlatformID != friendRequestWebPlatformID {
		return ErrFriendRequestUnavailable
	}
	return nil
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
