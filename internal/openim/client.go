// Package openim is the application boundary around OpenIM's Platform API.
// Keep OpenIM-specific JSON and transport details here; services depend only on
// Client and these request/response structs.
package openim

import "context"

type Client interface {
	ProvisionUser(context.Context, *ProvisionUserRequest) (*ProvisionUserResponse, error)
	UpdateProfile(context.Context, *UpdateProfileRequest) error
	ListSessions(context.Context, *ListSessionsRequest) ([]*Session, error)
	RevokeSessions(context.Context, *RevokeSessionsRequest) error
	DiscoverUsers(context.Context, *DiscoverUsersRequest) (*DiscoverUsersResponse, error)
	ListFriendIDs(context.Context, *ListFriendIDsRequest) ([]string, error)
	ListBlocks(context.Context, *ListBlocksRequest) ([]*BlockInfo, error)
	AddBlock(context.Context, *BlockRequest) error
	RemoveBlock(context.Context, *BlockRequest) error
	DeleteUser(context.Context, *DeleteUserRequest) error
	ForceLogout(context.Context, *ForceLogoutRequest) error
	ListConversationUserIDs(context.Context, *ListConversationUserIDsRequest) ([]string, error)
	GetUserToken(context.Context, *GetUserTokenRequest) (*GetUserTokenResponse, error)
	KickTokens(context.Context, []string) error
	SendCustomMessage(context.Context, *SendCustomMessageRequest) (*SendCustomMessageResponse, error)
	ModifyMessage(context.Context, *ModifyMessageRequest) error
	RevokeMessage(context.Context, *RevokeMessageRequest) error
	CreateGroup(context.Context, *CreateGroupRequest) (*GroupInfo, error)
	DismissGroup(context.Context, string) error
	GetGroupsInfo(context.Context, []string) ([]*GroupInfo, error)
	GetGroupMemberRole(context.Context, string, string) (int32, bool, error)
}

type CreateGroupRequest struct {
	OwnerUserID      string
	GroupID          string
	GroupName        string
	Introduction     string
	FaceURL          string
	NeedVerification int32
}

type UpdateGroupInfoRequest struct {
	GroupID          string
	GroupName        *string
	Introduction     *string
	FaceURL          *string
	NeedVerification *int32
}

type GroupInfo struct {
	GroupID      string `json:"groupID"`
	GroupName    string `json:"groupName"`
	Introduction string `json:"introduction"`
	FaceURL      string `json:"faceURL"`
	MemberCount  int    `json:"memberCount"`
	Status       int32  `json:"status"`
}

// MessageFetcher is implemented by OpenIM clients that can retrieve one
// authoritative message using a conversation sequence. It is kept separate
// from Client so non-message test doubles and deployments remain compatible.
type MessageFetcher interface {
	GetMessageBySeq(context.Context, string, string, int64) (*MessageSnapshot, error)
}

// BlockStatusChecker checks block direction without exposing a block list.
// The first argument is the potential blocker; the second is the target.
type BlockStatusChecker interface {
	IsBlocked(context.Context, string, string) (bool, error)
}

// BlockStatusBatchChecker checks whether any candidate blocked the viewer in
// one trusted OpenIM request.
type BlockStatusBatchChecker interface {
	BlockedBy(context.Context, string, []string) (map[string]bool, error)
}

type ProvisionUserRequest struct {
	UserID   string `json:"userID"`
	Nickname string `json:"nickname"`
	FaceURL  string `json:"faceURL,omitempty"`
}
type ProvisionUserResponse struct {
	UserID string `json:"userID"`
}
type UpdateProfileRequest struct {
	UserID            string  `json:"userID"`
	Nickname, FaceURL *string `json:"-"`
}
type ListSessionsRequest struct{ UserID string }
type Session struct {
	SessionID, PlatformID, DeviceName, DeviceID string
	LastActiveAt                                int64
}
type RevokeSessionsRequest struct {
	UserID     string
	SessionIDs []string
	AllExcept  string
}
type DiscoverUsersRequest struct{ UserIDs []string }
type DiscoverUsersResponse struct{ UserIDs []string }
type ListFriendIDsRequest struct {
	UserID string `json:"userID"`
}
type ListBlocksRequest struct {
	UserID string `json:"userID"`
}
type BlockRequest struct {
	OwnerUserID string `json:"ownerUserID"`
	BlockUserID string `json:"blackUserID"`
}
type BlockInfo struct {
	UserID    string `json:"userID"`
	CreatedAt int64  `json:"createTime"`
}
type DeleteUserRequest struct {
	UserID string `json:"userID"`
}
type ForceLogoutRequest struct {
	UserID     string `json:"userID"`
	PlatformID int32  `json:"platformID"`
}
type ListConversationUserIDsRequest struct {
	UserID string `json:"ownerUserID"`
}
type GetUserTokenRequest struct {
	UserID     string `json:"userID"`
	PlatformID int32  `json:"platformID"`
}
type GetUserTokenResponse struct {
	Token             string `json:"token"`
	ExpireTimeSeconds int64  `json:"expireTimeSeconds"`
}

type SendCustomMessageRequest struct {
	// The send endpoint does not support a caller-defined idempotency key.
	SingleAttempt   bool
	SendID          string
	RecvID          string
	Content         map[string]any
	SenderNickname  string
	SessionType     int32
	ContentType     int32
	NotOfflinePush  bool
	OfflinePushInfo map[string]any
	Ex              string
}

type SendCustomMessageResponse struct {
	ServerMsgID string `json:"serverMsgID"`
	ClientMsgID string `json:"clientMsgID"`
	SendTime    int64  `json:"sendTime"`
}

type ModifyMessageRequest struct {
	ConversationID string `json:"conversationID"`
	Seq            int64  `json:"seq"`
	UserID         string `json:"userID,omitempty"`
	OldContent     string `json:"oldContent"`
	NewContent     string `json:"newContent"`
}

type RevokeMessageRequest struct {
	ConversationID string `json:"conversationID"`
	Seq            int64  `json:"seq"`
	UserID         string `json:"userID"`
}

type MessageSnapshot struct {
	ClientMsgID string `json:"clientMsgID"`
	SendID      string `json:"sendID"`
	RecvID      string `json:"recvID,omitempty"`
	GroupID     string `json:"groupID,omitempty"`
	Seq         int64  `json:"seq"`
	ContentType int32  `json:"contentType"`
	Content     []byte `json:"content"`
	CreateTime  int64  `json:"createTime"`
	SendTime    int64  `json:"sendTime"`
	Ex          string `json:"ex,omitempty"`
}
