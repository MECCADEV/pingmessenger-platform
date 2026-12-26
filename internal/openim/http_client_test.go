package openim

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"pingmessenger/internal/openim/conversationpb"
)

func TestSingleAttemptMessageDoesNotReplay(t *testing.T) {
	for _, status := range []int{http.StatusBadGateway, http.StatusGatewayTimeout, http.StatusTemporaryRedirect, http.StatusOK} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				w.Header().Set("Location", "/msg/send_msg")
				w.WriteHeader(status)
			}))
			defer server.Close()
			client, err := NewHTTPClientWithSharedSecret(server.URL, "", "fixture", "imAdmin")
			if err != nil {
				t.Fatal(err)
			}
			client.token, client.tokenExpiry = "fixture", time.Now().Add(time.Hour)
			_, err = client.SendCustomMessage(context.Background(), &SendCustomMessageRequest{SingleAttempt: true})
			if err == nil || errors.Is(err, ErrMessageNotSent) || requests != 1 {
				t.Fatalf("ambiguous send: requests=%d err=%v", requests, err)
			}
		})
	}
}

func TestSingleAttemptMessageDialFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	server.Close()
	client, err := NewHTTPClient(server.URL, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.SendCustomMessage(context.Background(), &SendCustomMessageRequest{SingleAttempt: true})
	if !errors.Is(err, ErrMessageNotSent) {
		t.Fatalf("expected pre-dispatch failure: %v", err)
	}
}

func TestSharedClientRefreshesRejectedAdminToken(t *testing.T) {
	adminRequests := 0
	operationRequests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/auth/get_admin_token":
			adminRequests++
			_, _ = w.Write([]byte(`{"errCode":0,"data":{"token":"fresh-admin","expireTimeSeconds":3600}}`))
		case "/auth/kick_tokens":
			operationRequests++
			if r.Header.Get("token") != "fresh-admin" {
				_, _ = w.Write([]byte(`{"errCode":401,"errMsg":"invalid admin token"}`))
				return
			}
			_, _ = w.Write([]byte(`{"errCode":0}`))
		default:
			t.Fatalf("path = %q", r.URL.Path)
		}
	}))
	defer server.Close()

	client, err := NewHTTPClientWithSharedSecret(server.URL, "", "shared-secret", "imAdmin")
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a token that was valid before OpenIM restarted. The retry must
	// discard it and obtain a new admin token before kicking the prior token.
	client.token = "stale-admin"
	client.tokenExpiry = time.Now().Add(time.Hour)
	if err := client.KickTokens(context.Background(), []string{"prior-token"}); err != nil {
		t.Fatal(err)
	}
	if adminRequests != 1 || operationRequests != 2 {
		t.Fatalf("admin requests=%d operation requests=%d; want 1 and 2", adminRequests, operationRequests)
	}
}

type conversationGRPCTestServer struct {
	conversationpb.UnimplementedConversationServer
}

func (conversationGRPCTestServer) GetAllConversations(context.Context, *conversationpb.GetAllConversationsReq) (*conversationpb.GetAllConversationsResp, error) {
	return &conversationpb.GetAllConversationsResp{Conversations: []*conversationpb.Conversation{
		{UserID: "u2", ConversationType: 1},
		{UserID: "group-1", ConversationType: 3},
	}}, nil
}

func TestListSessionsUsesSharedClientAndPlatformAuth(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/auth/sessions/list" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		if got := r.Header.Get("token"); got != "platform-token" {
			t.Fatalf("OpenIM token header = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errCode":0,"data":{"sessions":[{"SessionID":"session-1"}]}}`))
	}))
	defer server.Close()

	client, err := NewHTTPClient(server.URL, "platform-token")
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := client.ListSessions(context.Background(), &ListSessionsRequest{UserID: "user-1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].SessionID != "session-1" {
		t.Fatalf("sessions = %#v", sessions)
	}
}

func TestProvisionAndProfileUsePinnedOpenIMContract(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		body, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/user/user_register":
			if !strings.Contains(string(body), `"users":[{"userID":"u1","nickname":"Ada"`) {
				t.Fatalf("registration body = %s", body)
			}
			_, _ = w.Write([]byte(`{"errCode":0,"data":{}}`))
		case "/user/update_user_info_ex":
			if !strings.Contains(string(body), `"userInfo":{"userID":"u1","faceURL":"https://cdn.example/avatar.png"}`) {
				t.Fatalf("profile body = %s", body)
			}
			_, _ = w.Write([]byte(`{"errCode":0,"data":{}}`))
		default:
			t.Fatalf("path = %q", r.URL.Path)
		}
	}))
	defer server.Close()

	client, err := NewHTTPClient(server.URL, "admin-token")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = client.ProvisionUser(context.Background(), &ProvisionUserRequest{UserID: "u1", Nickname: "Ada"}); err != nil {
		t.Fatal(err)
	}
	faceURL := "https://cdn.example/avatar.png"
	if err = client.UpdateProfile(context.Background(), &UpdateProfileRequest{UserID: "u1", FaceURL: &faceURL}); err != nil {
		t.Fatal(err)
	}
	if requests != 2 {
		t.Fatalf("requests = %d", requests)
	}
}

func TestMessageLifecycleClientUsesForkRoutes(t *testing.T) {
	paths := make([]string, 0, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		paths = append(paths, r.URL.Path)
		if r.URL.Path == "/msg/modify_message" && !strings.Contains(string(body), `"userID":"sender"`) {
			t.Fatalf("modify request = %s", body)
		}
		if r.URL.Path == "/msg/revoke_msg" && !strings.Contains(string(body), `"seq":42`) {
			t.Fatalf("revoke request = %s", body)
		}
		_, _ = w.Write([]byte(`{"errCode":0,"data":{}}`))
	}))
	defer server.Close()
	client, err := NewHTTPClient(server.URL, "admin-token")
	if err != nil {
		t.Fatal(err)
	}
	if err = client.ModifyMessage(context.Background(), &ModifyMessageRequest{ConversationID: "si_a_b", Seq: 42, UserID: "sender", OldContent: `{"text":"old"}`, NewContent: `{"text":"new"}`}); err != nil {
		t.Fatal(err)
	}
	if err = client.RevokeMessage(context.Background(), &RevokeMessageRequest{ConversationID: "si_a_b", Seq: 42, UserID: "sender"}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(paths, ",") != "/msg/modify_message,/msg/revoke_msg" {
		t.Fatalf("paths = %v", paths)
	}
}

func TestUpdateGroupInfoUsesOpenIMGroupInfoEndpoint(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/group/set_group_info" {
			t.Fatalf("path=%q", r.URL.Path)
		}
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), `"groupInfoForSet":`) {
			t.Fatalf("request missing groupInfoForSet wrapper: %s", body)
		}
		for _, want := range []string{`"groupID":"ch_123"`, `"groupName":"Channel"`, `"introduction":"News"`, `"faceURL":"https://cdn.example/channel.png"`, `"needVerification":1`} {
			if !strings.Contains(string(body), want) {
				t.Fatalf("request missing %s: %s", want, body)
			}
		}
		_, _ = w.Write([]byte(`{"errCode":0,"data":{}}`))
	}))
	defer server.Close()
	client, err := NewHTTPClient(server.URL, "admin-token")
	if err != nil {
		t.Fatal(err)
	}
	name, introduction, photo := "Channel", "News", "https://cdn.example/channel.png"
	verification := int32(1)
	if err = client.UpdateGroupInfo(context.Background(), &UpdateGroupInfoRequest{GroupID: "ch_123", GroupName: &name, Introduction: &introduction, FaceURL: &photo, NeedVerification: &verification}); err != nil {
		t.Fatal(err)
	}
}

func TestGetMessageBySeqReturnsAuthoritativeOpenIMMessage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/msg/pull_msg_by_seq" {
			t.Fatalf("path=%q", r.URL.Path)
		}
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), `"userID":"reporter"`) || !strings.Contains(string(body), `"conversationID":"conv-1","begin":9,"end":9,"num":1`) {
			t.Fatalf("request=%s", body)
		}
		_, _ = w.Write([]byte(`{"errCode":0,"data":{"msgs":{"conv-1":{"Msgs":[{"clientMsgID":"msg-9","sendID":"target","seq":9,"contentType":101,"content":"eyJ0ZXh0IjoiaGkifQ=="}]}}}}`))
	}))
	defer server.Close()
	client, err := NewHTTPClient(server.URL, "admin-token")
	if err != nil {
		t.Fatal(err)
	}
	message, err := client.GetMessageBySeq(context.Background(), "reporter", "conv-1", 9)
	if err != nil {
		t.Fatal(err)
	}
	if message.ClientMsgID != "msg-9" || message.SendID != "target" || message.Seq != 9 || string(message.Content) != `{"text":"hi"}` {
		t.Fatalf("message=%+v content=%s", message, message.Content)
	}
}

func TestChannelGroupClientUsesStableGroupEndpoints(t *testing.T) {
	paths := make([]string, 0, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		paths = append(paths, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/group/create_group":
			for _, expected := range []string{`"ownerUserID":"owner-im"`, `"groupID":"ch_abc"`, `"groupType":2`, `"needVerification":2`} {
				if !strings.Contains(string(body), expected) {
					t.Fatalf("create channel request missing %s: %s", expected, body)
				}
			}
			_, _ = w.Write([]byte(`{"errCode":0,"data":{"groupInfo":{"groupID":"ch_abc","groupName":"News","faceURL":"https://cdn.example/channel.png","memberCount":1}}}`))
		case "/group/get_groups_info":
			if !strings.Contains(string(body), `"groupIDs":["ch_abc"]`) {
				t.Fatalf("group info request = %s", body)
			}
			_, _ = w.Write([]byte(`{"errCode":0,"data":{"groupInfos":[{"groupID":"ch_abc","memberCount":4}]}}`))
		case "/group/get_group_members_info":
			_, _ = w.Write([]byte(`{"errCode":0,"data":{"members":[{"userID":"owner-im","roleLevel":100}]}}`))
		case "/group/dismiss_group":
			_, _ = w.Write([]byte(`{"errCode":0,"data":{}}`))
		default:
			t.Fatalf("path = %q", r.URL.Path)
		}
	}))
	defer server.Close()
	client, err := NewHTTPClient(server.URL, "admin-token")
	if err != nil {
		t.Fatal(err)
	}
	created, err := client.CreateGroup(context.Background(), &CreateGroupRequest{
		OwnerUserID: "owner-im", GroupID: "ch_abc", GroupName: "News", FaceURL: "https://cdn.example/channel.png", NeedVerification: 2,
	})
	if err != nil || created.GroupID != "ch_abc" {
		t.Fatalf("CreateGroup() = %#v, %v", created, err)
	}
	groups, err := client.GetGroupsInfo(context.Background(), []string{"ch_abc"})
	if err != nil || len(groups) != 1 || groups[0].MemberCount != 4 {
		t.Fatalf("GetGroupsInfo() = %#v, %v", groups, err)
	}
	role, member, err := client.GetGroupMemberRole(context.Background(), "ch_abc", "owner-im")
	if err != nil || !member || role != 100 {
		t.Fatalf("GetGroupMemberRole() = %d, %v, %v", role, member, err)
	}
	if err = client.DismissGroup(context.Background(), "ch_abc"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(paths, ",") != "/group/create_group,/group/get_groups_info,/group/get_group_members_info,/group/dismiss_group" {
		t.Fatalf("group API paths = %v", paths)
	}
}

func TestIsBlockedChecksDirectionalOwner(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/friend/is_black" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), `"userID1":"blocker"`) || !strings.Contains(string(body), `"userID2":"viewer"`) {
			t.Fatalf("request = %s", body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errCode":0,"data":{"inUser1Blacks":true,"inUser2Blacks":false}}`))
	}))
	defer server.Close()
	client, err := NewHTTPClient(server.URL, "admin-token")
	if err != nil {
		t.Fatal(err)
	}
	blocked, err := client.IsBlocked(context.Background(), "blocker", "viewer")
	if err != nil || !blocked {
		t.Fatalf("IsBlocked() = %t, %v", blocked, err)
	}
}

func TestBlockedByUsesSingleBatchEndpoint(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/friend/is_black_batch" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), `"viewerUserID":"viewer"`) || !strings.Contains(string(body), `"targetUserIDs":["owner-a","owner-b"]`) {
			t.Fatalf("request = %s", body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errCode":0,"data":{"statuses":[{"userID":"owner-a","blocked":true},{"userID":"owner-b","blocked":false}]}}`))
	}))
	defer server.Close()
	client, err := NewHTTPClient(server.URL, "admin-token")
	if err != nil {
		t.Fatal(err)
	}
	blocked, err := client.BlockedBy(context.Background(), "viewer", []string{"owner-a", "owner-b"})
	if err != nil || !blocked["owner-a"] || blocked["owner-b"] {
		t.Fatalf("BlockedBy() = %#v, %v", blocked, err)
	}
}

func TestBlockedByRejectsIncompleteBatchResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errCode":0,"data":{"statuses":[{"userID":"owner-a","blocked":false}]}}`))
	}))
	defer server.Close()
	client, err := NewHTTPClient(server.URL, "admin-token")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = client.BlockedBy(context.Background(), "viewer", []string{"owner-a", "owner-b"}); err == nil {
		t.Fatal("BlockedBy() accepted an incomplete response")
	}
}

func TestListConversationUserIDsFiltersGroupConversations(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/conversation/get_all_conversations" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"errCode":0,"data":{"conversations":[{"userID":"u2","conversationType":1},{"userID":"g1","conversationType":3}]}}`))
	}))
	defer server.Close()
	client, err := NewHTTPClient(server.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	ids, err := client.ListConversationUserIDs(context.Background(), &ListConversationUserIDsRequest{UserID: "u1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != "u2" {
		t.Fatalf("ids = %#v", ids)
	}
}

func TestListConversationUserIDsUsesConversationGRPC(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	conversationpb.RegisterConversationServer(server, conversationGRPCTestServer{})
	go server.Serve(listener)
	defer server.Stop()

	client, err := NewHTTPClientWithSharedSecretAndConversationGRPC("http://127.0.0.1:1", "", "", "imAdmin", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ids, err := client.ListConversationUserIDs(context.Background(), &ListConversationUserIDsRequest{UserID: "u1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != "u2" {
		t.Fatalf("ids = %#v", ids)
	}
}

func TestBlockAndDeleteUserUseAdminRoutes(t *testing.T) {
	paths := make([]string, 0, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/friend/get_black_list":
			_, _ = w.Write([]byte(`{"errCode":0,"data":{"blacks":[{"blackUserInfo":{"userID":"u2"},"createTime":1700000000000}]}}`))
		default:
			_, _ = w.Write([]byte(`{"errCode":0,"data":{}}`))
		}
	}))
	defer server.Close()
	client, err := NewHTTPClient(server.URL, "admin-token")
	if err != nil {
		t.Fatal(err)
	}
	blocks, err := client.ListBlocks(context.Background(), &ListBlocksRequest{UserID: "u1"})
	if err != nil || len(blocks) != 1 || blocks[0].UserID != "u2" {
		t.Fatalf("blocks=%#v err=%v", blocks, err)
	}
	if err = client.AddBlock(context.Background(), &BlockRequest{OwnerUserID: "u1", BlockUserID: "u2"}); err != nil {
		t.Fatal(err)
	}
	if err = client.RemoveBlock(context.Background(), &BlockRequest{OwnerUserID: "u1", BlockUserID: "u2"}); err != nil {
		t.Fatal(err)
	}
	if err = client.DeleteUser(context.Background(), &DeleteUserRequest{UserID: "u1"}); err != nil {
		t.Fatal(err)
	}
	if err = client.ForceLogout(context.Background(), &ForceLogoutRequest{UserID: "u1", PlatformID: 5}); err != nil {
		t.Fatal(err)
	}
	want := "/friend/get_black_list,/friend/add_black,/friend/remove_black,/user/delete_users,/auth/force_logout"
	if strings.Join(paths, ",") != want {
		t.Fatalf("paths=%s want=%s", strings.Join(paths, ","), want)
	}
}
