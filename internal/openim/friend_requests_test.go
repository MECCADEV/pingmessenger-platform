package openim

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestFriendRequestOpenIMContract(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		mode string
		actor string
		blocked bool
		pending bool
		wrongToken bool
		wrongClaims bool
		accept bool
		wantPath string
		wantData map[string]any
	}{
		{name: "request", mode: "request", actor: "alice", wantPath: "/friend/add_friend",
			wantData: map[string]any{"fromUserID": "alice", "toUserID": "bob"}},
		{name: "self request", mode: "request", actor: "bob"},
		{name: "admin token cannot be used for a request", mode: "request", actor: "alice", wrongToken: true},
		{name: "token for another user cannot be used", mode: "request", actor: "alice", wrongClaims: true},
		{name: "reverse block", mode: "request", actor: "alice", blocked: true},
		{name: "sender cannot decide", mode: "respond", actor: "alice", pending: true},
		{name: "no pending invitation", mode: "respond", actor: "bob"},
		{name: "recipient accepts", mode: "respond", actor: "bob", pending: true, accept: true,
			wantPath: "/friend/add_friend_response",
			wantData: map[string]any{"fromUserID": "alice", "toUserID": "bob", "handleResult": float64(1)}},
		{name: "recipient declines", mode: "respond", actor: "bob", pending: true,
			wantPath: "/friend/add_friend_response",
			wantData: map[string]any{"fromUserID": "alice", "toUserID": "bob", "handleResult": float64(-1)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mutations := make(chan string, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var payload map[string]any
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				expectedToken := "fixture-" + tc.actor
				if r.URL.Path == "/friend/is_black" {
					expectedToken = "fixture-admin"
				}
				if r.Header.Get("token") != expectedToken || r.Header.Get("operationID") == "" {
					t.Error("missing upstream transport headers")
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				var data any
				switch r.URL.Path {
				case "/auth/parse_token":
					if !reflect.DeepEqual(payload, map[string]any{"token": expectedToken}) {
						t.Errorf("unexpected token validation request")
					}
					userID := tc.actor
					if tc.wrongClaims {
						userID = "another-user"
					}
					data = map[string]any{"userID": userID, "platformID": 5}
				case "/friend/is_black":
					data = map[string]bool{"inUser1Blacks": tc.blocked && payload["userID1"] == "bob"}
				case "/friend/get_designated_friend_apply":
					requests := []FriendApplication{}
					if tc.pending {
						requests = append(requests, FriendApplication{FromUserID: "alice", ToUserID: "bob"})
					}
					data = map[string]any{"friendRequests": requests}
				default:
					select {
					case mutations <- r.URL.Path:
					default:
						t.Error("mutation replayed")
					}
					if r.URL.Path != tc.wantPath || !reflect.DeepEqual(payload, tc.wantData) {
						t.Errorf("unexpected mutation: %s %#v", r.URL.Path, payload)
					}
				}
				if err := json.NewEncoder(w).Encode(map[string]any{"errCode": 0, "data": data}); err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			client, err := NewHTTPClient(server.URL, "fixture-admin")
			if err != nil {
				t.Fatal(err)
			}
			token := "fixture-" + tc.actor
			if tc.wrongToken {
				token = "fixture-admin"
			}
			if tc.mode == "request" {
				err = client.RequestFriend(ctx, tc.actor, "bob", token)
			} else {
				err = client.RespondToFriend(ctx, tc.actor, "alice", "bob", token, tc.accept)
			}
			var changed string
			select {
			case changed = <-mutations:
			default:
			}
			if tc.wantPath == "" {
				if !errors.Is(err, ErrFriendRequestUnavailable) || changed != "" {
					t.Fatalf("unexpected outcome: mutation=%q error=%v", changed, err)
				}
			} else if err != nil || changed != tc.wantPath {
				t.Fatalf("expected mutation %q, got %q, error=%v", tc.wantPath, changed, err)
			}
		})
	}
}

func TestListIncomingFriendApplicationsUsesRecipientToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var response any
		expected := "fixture-admin"
		switch r.URL.Path {
		case "/auth/parse_token":
			expected = "fixture-bob"
			if payload["token"] != expected {
				t.Error("unexpected token validation request")
			}
			response = map[string]any{"userID":"bob","platformID":5}
		case "/friend/get_friend_apply_list":
			expected = "fixture-bob"
			if payload["userID"] != "bob" || !reflect.DeepEqual(payload["handleResults"], []any{float64(0)}) {
				t.Errorf("unexpected incoming request query: %#v", payload)
			}
			response = map[string]any{"FriendRequests": []FriendApplication{
				{FromUserID: "alice", ToUserID: "bob"},
				{FromUserID: "blocked", ToUserID: "bob"},
				{FromUserID: "bob", ToUserID: "bob"},
				{FromUserID: "alice", ToUserID: "other"},
				{FromUserID: "alice", ToUserID: "bob", HandleResult: 1},
			}}
		case "/friend/is_black":
			response = map[string]bool{"inUser1Blacks": payload["userID1"] == "blocked"}
		default:
			t.Errorf("unexpected endpoint: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("token") != expected {
			t.Errorf("incorrect token on %s", r.URL.Path)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"errCode": 0, "data": response}); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	client, err := NewHTTPClient(server.URL, "fixture-admin")
	if err != nil {
		t.Fatal(err)
	}
	requests, err := client.ListIncomingFriendApplications(context.Background(), "bob", "fixture-bob", 1)
	if err != nil {
		t.Fatal(err)
	}
	want := []FriendApplication{{FromUserID: "alice", ToUserID: "bob"}}
	if !reflect.DeepEqual(requests, want) {
		t.Fatalf("incoming applications: got %#v, want %#v", requests, want)
	}
}
