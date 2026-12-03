//go:build e2e

package e2e

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/fasthttp/websocket"
)

// This test exercises the backend call protocol against a deployed API. It
// requires a deployment with LiveKit configured and creates disposable users.
func TestCommunityVideoCallPolicyWebSocketAndReconnect(t *testing.T) {
	base := os.Getenv("E2E_BASE_URL")
	if base == "" {
		t.Skip("E2E_BASE_URL is not configured")
	}
	client := &http.Client{Timeout: 20 * time.Second}
	password := "correct-horse-battery-staple"
	newUser := func(label string) (string, string) {
		t.Helper()
		username := fmt.Sprintf("call-%s-%d", label, time.Now().UnixNano())
		created := postJSON(t, client, base+"/v1/auth/signup", fmt.Sprintf(`{"username":%q,"password":%q,"platform_id":"web"}`, username, password), http.StatusCreated)
		return created["access_token"].(string), created["user_id"].(string)
	}
	ownerToken, ownerID := newUser("owner")
	memberToken, memberID := newUser("member")
	community := postAuthenticatedJSON(t, client, base+"/v1/communities", ownerToken, `{"name":"video call e2e"}`, http.StatusCreated)
	communityID := community["community_id"].(string)
	putAuthenticatedJSON(t, client, base+"/v1/communities/"+communityID+"/members", ownerToken, fmt.Sprintf(`{"user_id":%q,"role":"member"}`, memberID), http.StatusOK)

	policyURL := base + "/v1/call-policies/community/" + communityID
	defaults := getAuthenticatedJSON(t, client, policyURL, ownerToken, http.StatusOK)["policy"].(map[string]any)
	if defaults["call_notifications"] != "deny_all" {
		t.Fatalf("community call notifications default=%v, want deny_all", defaults["call_notifications"])
	}
	// A regular member cannot initiate a community call, even when authorized
	// for the same community context.
	assertAuthenticatedStatus(t, client, http.MethodPost, base+"/v1/calls", memberToken, fmt.Sprintf(`{"context_type":"community","context_id":%q}`, communityID), http.StatusForbidden, "member community call start")
	// Enabling invitations is an explicit server-side setting. The owner then
	// starts a password-protected call.
	putAuthenticatedJSON(t, client, policyURL, ownerToken, `{"call_notifications":"allow_all","max_parallel_video":1,"screen_share_enabled":true,"max_parallel_screenshare":1}`, http.StatusOK)
	created := postAuthenticatedJSON(t, client, base+"/v1/calls", ownerToken, fmt.Sprintf(`{"context_type":"community","context_id":%q,"password":"call-secret-123"}`, communityID), http.StatusCreated)
	call := created["call"].(map[string]any)
	callID := call["id"].(string)

	// Connection after the initial event replays durable events from cursor 0.
	wsURL := "ws" + strings.TrimPrefix(base, "http") + "/v1/calls/" + callID + "/ws?after=0"
	connect := func() *websocket.Conn {
		t.Helper()
		header := http.Header{"Authorization": []string{"Bearer " + ownerToken}}
		conn, response, err := websocket.DefaultDialer.Dial(wsURL, header)
		if err != nil {
			if response != nil {
				t.Fatalf("dial call WebSocket: %v (HTTP %d)", err, response.StatusCode)
			}
			t.Fatalf("dial call WebSocket: %v", err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(8 * time.Second))
		return conn
	}
	conn := connect()
	var first struct {
		Type    string `json:"type"`
		EventID int64  `json:"event_id"`
	}
	if err := conn.ReadJSON(&first); err != nil {
		t.Fatalf("read initial call event: %v", err)
	}
	if first.Type != "call.created" || first.EventID == 0 {
		t.Fatalf("unexpected initial call event: %#v", first)
	}
	_ = conn.Close()

	// One participant gets camera access. The second concurrent join still
	// receives a room token but must request video permission at the configured
	// parallel-video limit.
	assertAuthenticatedStatus(t, client, http.MethodPost, base+"/v1/calls/"+callID+"/join", ownerToken, `{"password":"wrong-password"}`, http.StatusUnauthorized, "reject wrong call password")
	joined := postAuthenticatedJSON(t, client, base+"/v1/calls/"+callID+"/join", ownerToken, `{"password":"call-secret-123"}`, http.StatusOK)
	if joined["token"] == "" || joined["livekit_url"] == "" {
		t.Fatalf("join response lacks LiveKit credentials: %#v", joined)
	}
	memberJoin := postAuthenticatedJSON(t, client, base+"/v1/calls/"+callID+"/join", memberToken, `{"password":"call-secret-123"}`, http.StatusOK)
	participant := memberJoin["participant"].(map[string]any)
	if participant["can_publish_video"] != false {
		t.Fatalf("second participant exceeded parallel video limit: %#v", participant)
	}
	requests := getAuthenticatedJSON(t, client, base+"/v1/calls/"+callID+"/permission-requests", ownerToken, http.StatusOK)["requests"].([]any)
	requestIDs := map[string]string{}
	for _, raw := range requests {
		request := raw.(map[string]any)
		requestIDs[request["capability"].(string)] = request["id"].(string)
	}
	if requestIDs["video"] == "" || requestIDs["screen_share"] == "" {
		t.Fatalf("expected video and screen-share requests at their respective limits: %#v", requests)
	}
	// Approval does not bypass the server's parallel limit; release the first
	// camera and screen slots, then grant the queued requests.
	assertAuthenticatedStatus(t, client, http.MethodPost, base+"/v1/calls/"+callID+"/leave", ownerToken, "{}", http.StatusNoContent, "release video slot")
	for _, capability := range []string{"video", "screen_share"} {
		postAuthenticatedJSON(t, client, base+"/v1/calls/"+callID+"/permission-requests/"+requestIDs[capability]+"/review", ownerToken, `{"decision":"approved"}`, http.StatusOK)
	}

	// Verify live settings delivery, then disconnect and prove REST snapshot is
	// sufficient to restore call/policy state after a missed WebSocket event.
	putAuthenticatedJSON(t, client, policyURL, ownerToken, `{"max_parallel_video":2}`, http.StatusOK)
	conn = connect()
	seenCreated, seenSettings := false, false
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) && !seenSettings {
		var event struct {
			Type    string `json:"type"`
			EventID int64  `json:"event_id"`
		}
		if err := conn.ReadJSON(&event); err != nil {
			break
		}
		if event.Type == "call.created" {
			seenCreated = true
		}
		if event.Type == "call.settings.updated" {
			seenSettings = true
		}
	}
	_ = conn.Close()
	if !seenCreated || !seenSettings {
		t.Fatalf("reconnect replay missed events: created=%v settings=%v", seenCreated, seenSettings)
	}
	state := getAuthenticatedJSON(t, client, base+"/v1/calls/"+callID, ownerToken, http.StatusOK)
	if state["call"] == nil || state["policy"] == nil || state["participants"] == nil {
		t.Fatalf("REST fallback snapshot incomplete: %#v", state)
	}
	_ = ownerID // signup ID is retained for diagnostics and future cleanup support.
}

// TestGroupVideoCallUsesOpenIMMembershipAndLiveKit runs against an API backed
// by the real OpenIM group service and LiveKit room service. It deletes its
// temporary OpenIM channel and soft-deletes the two generated test accounts.
func TestGroupVideoCallUsesOpenIMMembershipAndLiveKit(t *testing.T) {
	base := os.Getenv("E2E_BASE_URL")
	if base == "" {
		t.Skip("E2E_BASE_URL is not configured")
	}
	client := &http.Client{Timeout: 20 * time.Second}
	password := "correct-horse-battery-staple"
	newUser := func(label string) (string, string) {
		t.Helper()
		username := fmt.Sprintf("call-group-%s-%d", label, time.Now().UnixNano())
		created := postJSON(t, client, base+"/v1/auth/signup", fmt.Sprintf(`{"username":%q,"password":%q,"platform_id":"web"}`, username, password), http.StatusCreated)
		return created["access_token"].(string), created["user_id"].(string)
	}
	ownerToken, _ := newUser("owner")
	outsiderToken, _ := newUser("outsider")
	channelID, callID := "", ""
	t.Cleanup(func() {
		if callID != "" {
			cleanupRequest(t, client, http.MethodPost, base+"/v1/calls/"+callID+"/end", ownerToken, "{}")
		}
		if channelID != "" {
			cleanupRequest(t, client, http.MethodDelete, base+"/v1/channels/"+channelID, ownerToken, "")
		}
		for _, token := range []string{ownerToken, outsiderToken} {
			body := fmt.Sprintf(`{"current_password":%q,"accept_terms":true}`, password)
			cleanupRequest(t, client, http.MethodPost, base+"/v1/account/delete", token, body)
		}
	})

	createdChannel := postAuthenticatedJSON(t, client, base+"/v1/channels", ownerToken,
		fmt.Sprintf(`{"name":%q,"description":"temporary LiveKit group call test","visibility":"private"}`, fmt.Sprintf("call-e2e-%d", time.Now().UnixNano())), http.StatusCreated)
	channel := createdChannel["channel"].(map[string]any)
	channelID = channel["id"].(string)
	groupID := channel["openim_group_id"].(string)

	assertAuthenticatedStatus(t, client, http.MethodPost, base+"/v1/calls", outsiderToken,
		fmt.Sprintf(`{"context_type":"group","context_id":%q}`, groupID), http.StatusForbidden, "reject non-member group call")
	createdCall := postAuthenticatedJSON(t, client, base+"/v1/calls", ownerToken,
		fmt.Sprintf(`{"context_type":"group","context_id":%q}`, groupID), http.StatusCreated)
	call := createdCall["call"].(map[string]any)
	callID = call["id"].(string)
	joined := postAuthenticatedJSON(t, client, base+"/v1/calls/"+callID+"/join", ownerToken, "{}", http.StatusOK)
	if joined["token"] == "" || joined["livekit_url"] == "" {
		t.Fatalf("group call join did not return LiveKit credentials: %#v", joined)
	}
	participant := joined["participant"].(map[string]any)
	if participant["can_publish_video"] != true {
		t.Fatalf("first group participant did not receive the free video slot: %#v", participant)
	}
	assertAuthenticatedStatus(t, client, http.MethodPost, base+"/v1/calls/"+callID+"/end", ownerToken, "{}", http.StatusNoContent, "end group call")
	callID = ""

}

func cleanupRequest(t *testing.T, client *http.Client, method, endpoint, access, body string) {
	t.Helper()
	var requestBody io.Reader
	if body != "" {
		requestBody = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, endpoint, requestBody)
	if err != nil {
		t.Logf("cleanup request %s: %v", endpoint, err)
		return
	}
	req.Header.Set("Authorization", "Bearer "+access)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Logf("cleanup request %s: %v", endpoint, err)
		return
	}
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		t.Logf("cleanup request %s returned %d", endpoint, resp.StatusCode)
	}
}

func assertAuthenticatedStatus(t *testing.T, client *http.Client, method, endpoint, access, body string, want int, label string) {
	t.Helper()
	req, err := http.NewRequest(method, endpoint, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+access)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != want {
		t.Fatalf("%s: got %d want %d", label, resp.StatusCode, want)
	}
}
