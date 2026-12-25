package openapi

import (
	"strings"
	"testing"
)

func TestDocumentCoversRuntimeRoutes(t *testing.T) {
	doc, err := Document()
	if err != nil {
		t.Fatal(err)
	}
	if doc.OpenAPI != "3.1.0" {
		t.Fatalf("OpenAPI version = %q", doc.OpenAPI)
	}
	if doc.Info.Version != "0.19.0" {
		t.Fatalf("API version = %q", doc.Info.Version)
	}
	for _, path := range []string{
		"/v1/auth/signup", "/v1/auth/verify-username", "/v1/auth/login", "/v1/auth/login/start", "/v1/auth/login/verify", "/v1/auth/refresh",
		"/v1/mfa/challenge", "/v1/mfa/verify", "/v1/security/backup-codes", "/v1/security/backup-codes/regenerate",
		"/v1/mfa/contacts", "/v1/account/terms", "/v1/users/{pingID}/status",
		"/v1/auth/password/recovery/options", "/v1/auth/password/recovery/start", "/v1/auth/password/recovery/verify", "/v1/auth/password/recovery/complete",
		"/v1/security/activity", "/v1/security/revoke", "/v1/profile/", "/v1/profile/mood", "/v1/profile/update", "/v1/profile/image", "/v1/friends", "/v1/friends/discover-network", "/v1/friends/search", "/v1/contacts/discovered", "/v1/blocks", "/v1/blocks/{pingID}", "/v1/account/delete",
		"/v1/reports", "/v1/admin/session", "/v1/admin/reports", "/v1/admin/reports/summary", "/v1/admin/reports/{reportID}",
		"/v1/conversations/{conversationID}/payments", "/v1/conversations/{conversationID}/payments/ws",
		"/v1/payments/{paymentID}/chain",
		"/v1/calls/direct/incoming", "/v1/calls/{callID}/decline", "/v1/social/shorts", "/v1/social/shorts/{shortID}", "/v1/social/shorts/{shortID}/media", "/v1/stories", "/v1/stories/{storyID}", "/v1/stories/{storyID}/view", "/v1/stories/{storyID}/views", "/v1/stories/ws",
		"/v1/documents", "/v1/documents/{documentID}",
		"/v1/channels", "/v1/channels/search", "/v1/channels/{channelID}", "/v1/channels/by-openim-group/{groupID}", "/v1/channels/{channelID}/photo", "/v1/channels/{channelID}/posts/{messageID}/like", "/v1/channels/{channelID}/pins", "/v1/channels/{channelID}/pins/{messageID}",
	} {
		if doc.Paths[path] == nil {
			t.Errorf("missing documented path %s", path)
		}
	}
	if doc.Paths["/v1/mfa/contacts/{kind}"] != nil {
		t.Fatal("immutable MFA contacts must not document change or delete routes")
	}
	if doc.Paths["/v1/blocks/incoming"] != nil {
		t.Fatal("incoming block list must not be exposed")
	}
	userStatus := doc.Paths["/v1/users/{pingID}/status"].Get
	if userStatus == nil || userStatus.Responses["403"] == nil || !strings.Contains(userStatus.Description, "BLOCKED_BY_USER") {
		t.Fatal("targeted user status must document the blocked-by-user result")
	}
	if doc.Components.SecuritySchemes["bearerAuth"] == nil {
		t.Fatal("missing bearerAuth scheme")
	}
	if doc.Components.SecuritySchemes["openIMServiceAuth"] == nil || doc.Components.SecuritySchemes["openIMServiceAuth"].Name != "X-OpenIM-Service-Token" {
		t.Fatal("missing dedicated OpenIM notification resolver auth scheme")
	}
	login := doc.Paths["/v1/auth/login"].Post
	if login == nil {
		t.Fatal("password login operation is missing")
	}
	loginThrottle := login.Responses["429"]
	if loginThrottle == nil || loginThrottle.Content["application/json"] == nil {
		t.Fatal("password login must document a JSON 429 response")
	}
	throttleSchema := loginThrottle.Content["application/json"].Schema
	if throttleSchema.Properties["retry_after_seconds"] == nil || throttleSchema.Properties["retry_after_seconds"].Type != "integer" {
		t.Fatal("password login 429 response must include integer retry_after_seconds")
	}
	if loginThrottle.Headers["Retry-After"] == nil {
		t.Fatal("password login 429 response must document Retry-After")
	}
	schemas := doc.Components.Schemas.Map()
	for _, schemaName := range []string{"SignupBody", "PasswordLoginBody", "PasswordChallengeBody", "PasswordChangeBody"} {
		schema := schemas[schemaName]
		if schema == nil {
			t.Errorf("missing password request schema %q", schemaName)
			continue
		}
		field := "password"
		if schemaName == "PasswordChallengeBody" || schemaName == "PasswordChangeBody" {
			field = "new_password"
		}
		password := schema.Properties[field]
		if password == nil || password.MinLength == nil || *password.MinLength != 6 || password.MaxLength == nil || *password.MaxLength != 256 {
			t.Errorf("%s.%s must document minLength 6 and maxLength 256", schemaName, field)
		}
	}
	token := schemas["TokenResponse"]
	if token == nil || token.Properties["ping_id"] == nil {
		t.Fatal("successful session response must document ping_id")
	}
	discovery := doc.Paths["/v1/friends/discover-network"].Post
	if len(discovery.Security) != 1 || discovery.Security[0]["bearerAuth"] == nil {
		t.Fatal("contact discovery must require bearer authentication")
	}
	for _, status := range []string{"200", "401", "422", "500"} {
		if discovery.Responses[status] == nil {
			t.Errorf("contact discovery must document response %s", status)
		}
	}
	if discovery.Responses["429"] != nil {
		t.Fatal("contact discovery must not claim a 429 response without a runtime rate limit")
	}
	if !strings.Contains(discovery.Description, "at least one non-empty array") || !strings.Contains(discovery.Description, "OpenIM user IDs") || !strings.Contains(discovery.Description, "docs/friend-contact-discovery.md") {
		t.Fatalf("contact discovery description is missing contract details: %q", discovery.Description)
	}
	discovered := doc.Paths["/v1/contacts/discovered"]
	if discovered.Get == nil || discovered.Post == nil || discovered.Delete == nil {
		t.Fatal("discovered contacts must expose GET, POST, and DELETE")
	}
	if !strings.Contains(discovered.Post.Description, "additive") || !strings.Contains(discovered.Delete.Description, "Clear") {
		t.Fatal("discovered contacts must document additive POST and explicit DELETE semantics")
	}
	discoveryBody := doc.Components.Schemas.Map()["DiscoverBody"]
	if discoveryBody == nil {
		t.Fatal("contact discovery request schema is missing")
	}
	emails := discoveryBody.Properties["emails"]
	if emails == nil || emails.MaxItems == nil || *emails.MaxItems != 100 || emails.Items == nil || emails.Items.Format != "email" {
		t.Fatal("contact discovery email list must document email format and the 100-item cap")
	}
	phones := discoveryBody.Properties["mobile_no"]
	if phones == nil || phones.MaxItems == nil || *phones.MaxItems != 100 || phones.Items == nil || phones.Items.MaxLength == nil || *phones.Items.MaxLength != 32 {
		t.Fatal("contact discovery phone list must document the 100-item cap and 32-character item limit")
	}
	if len(discoveryBody.AnyOf) != 2 {
		t.Fatal("contact discovery request schema must require at least one non-empty contact list")
	}
	for _, alternative := range discoveryBody.AnyOf {
		if len(alternative.Required) != 1 || len(alternative.Properties) != 1 {
			t.Fatalf("contact discovery anyOf branch must require one contact list: %#v", alternative)
		}
		for field, constraint := range alternative.Properties {
			if field != "emails" && field != "mobile_no" {
				t.Errorf("unexpected contact discovery anyOf field %q", field)
			}
			if constraint.MinItems == nil || *constraint.MinItems != 1 {
				t.Errorf("contact discovery %s alternative must require a non-empty array", field)
			}
		}
	}
	for _, path := range []string{
		"/v1/settings/notifications",
		"/v1/conversations/{conversationID}/notifications",
		"/v1/internal/notifications/resolve",
	} {
		if doc.Paths[path] == nil {
			t.Errorf("missing documented notification preference path %s", path)
		}
	}
	notificationPath := doc.Paths["/v1/conversations/{conversationID}/notifications"]
	if notificationPath.Delete.RequestBody != nil {
		t.Fatal("deleting conversation notification overrides must not require a request body")
	}
	preferencesBody := doc.Components.Schemas.Map()["NotificationPreferencesBody"]
	if preferencesBody == nil || preferencesBody.MinProperties == nil || *preferencesBody.MinProperties != 1 || len(preferencesBody.AnyOf) != 4 {
		t.Fatal("notification preference updates must require at least one supplied field")
	}
	for i, field := range []string{"enabled", "mode", "sound", "max_update_frequency_seconds"} {
		branch := preferencesBody.AnyOf[i]
		if len(branch.Required) != 1 || branch.Required[0] != field {
			t.Errorf("notification preference update must accept a body containing %q", field)
		}
	}
	resolver := doc.Paths["/v1/internal/notifications/resolve"].Post
	if len(resolver.Security) != 1 || resolver.Security[0]["openIMServiceAuth"] == nil {
		t.Fatal("notification resolver must document dedicated service authentication")
	}
	for _, term := range []string{"successful partial result", "503", "storage/query failure 500", "fail-open or fail-closed"} {
		if !strings.Contains(resolver.Description, term) {
			t.Errorf("notification resolver description missing %q: %q", term, resolver.Description)
		}
	}
	resolverBody := doc.Components.Schemas.Map()["NotificationResolveBody"]
	if resolverBody == nil || resolverBody.Properties["openim_user_ids"] == nil || resolverBody.Properties["openim_user_ids"].Nullable || resolverBody.Properties["openim_user_ids"].Items == nil || resolverBody.Properties["openim_user_ids"].Items.MaxLength == nil || *resolverBody.Properties["openim_user_ids"].Items.MaxLength != 128 {
		t.Fatal("notification resolver must document the 128-character recipient ID limit")
	}
	settings := doc.Paths["/v1/settings/notifications"]
	for _, description := range []string{settings.Get.Description, settings.Put.Description} {
		for _, term := range []string{"mentions_only", "native OS channel settings"} {
			if !strings.Contains(description, term) {
				t.Errorf("notification preference description missing %q: %q", term, description)
			}
		}
	}
	profile := doc.Paths["/v1/profile/update"].Post.RequestBody.Content["multipart/form-data"]
	if profile == nil || profile.Schema == nil || profile.Schema.Properties["image"] == nil {
		t.Fatal("profile upload must be documented as a multipart image field")
	}
	if profile.Schema.Properties["nickname"] == nil {
		t.Fatal("profile update must document the nickname field")
	}
	storyCreate := doc.Paths["/v1/stories"].Post
	if !strings.Contains(storyCreate.Description, "Idempotency-Key") || !strings.Contains(storyCreate.Description, "30 days") || !strings.Contains(storyCreate.Description, "409") || !strings.Contains(storyCreate.Description, "410") {
		t.Fatal("story create contract must document idempotency, retention, and terminal replay responses")
	}
	var hasIdempotencyHeader bool
	for _, parameter := range storyCreate.Parameters {
		if parameter.In == "header" && parameter.Name == "Idempotency-Key" && !parameter.Required {
			hasIdempotencyHeader = true
		}
	}
	if !hasIdempotencyHeader {
		t.Fatal("story create must expose an optional Idempotency-Key header")
	}
	storySync := doc.Paths["/v1/stories/ws"].Get
	for _, term := range []string{"type:sync|get", "has_more", "type:ack", "cursors cannot move backwards", "maximum 200", "/v1/stories/{storyID}/media", "docs/story-sync-contract.md"} {
		if !strings.Contains(storySync.Description, term) {
			t.Errorf("story sync WebSocket documentation missing %q: %q", term, storySync.Description)
		}
	}
	storyForm := storyCreate.RequestBody.Content["multipart/form-data"]
	if storyForm == nil || storyForm.Schema == nil || storyForm.Schema.Properties["user_ids"] == nil {
		t.Fatal("story create must document selected audience IDs")
	}
	userIDsDescription := storyForm.Schema.Properties["user_ids"].Description
	for _, term := range []string{"Platform account UUIDs", "not OpenIM IDs", "GET /v1/friends", "openim_user_id", "user_id"} {
		if !strings.Contains(userIDsDescription, term) {
			t.Errorf("story user_ids documentation missing %q: %q", term, userIDsDescription)
		}
	}
	friendsList := doc.Paths["/v1/friends"].Get
	for _, term := range []string{"user_id", "Platform account UUID", "openim_user_id", "OpenIM identity", "without assuming the values match"} {
		if !strings.Contains(friendsList.Description, term) {
			t.Errorf("friends identity mapping documentation missing %q: %q", term, friendsList.Description)
		}
	}
	for _, status := range []string{"409", "410"} {
		if storyCreate.Responses[status] == nil {
			t.Fatalf("story create must document response %s", status)
		}
	}
	storyView := doc.Paths["/v1/stories/{storyID}/view"].Post
	for _, term := range []string{"Idempotency-Key", "original view snapshot", "different input returns 409", "story deletion or expiry returns 410", "fresh key"} {
		if !strings.Contains(storyView.Description, term) {
			t.Errorf("story view retry contract missing %q: %q", term, storyView.Description)
		}
	}
	var storyViewHasOptionalKey bool
	for _, parameter := range storyView.Parameters {
		if parameter.In == "header" && parameter.Name == "Idempotency-Key" && !parameter.Required {
			storyViewHasOptionalKey = true
		}
	}
	if !storyViewHasOptionalKey {
		t.Fatal("story view must expose an optional Idempotency-Key header")
	}
	if storyView.Responses["200"].Headers["Idempotency-Replayed"] == nil {
		t.Fatal("story view must document its idempotency replay response header")
	}
	for _, status := range []string{"409", "410"} {
		if storyView.Responses[status] == nil {
			t.Fatalf("story view must document response %s", status)
		}
	}
	storyMedia := doc.Paths["/v1/stories/{storyID}/media"].Get
	if !strings.Contains(storyMedia.Description, "raw response body") || !strings.Contains(storyMedia.Description, "does not implement byte ranges") {
		t.Fatal("story media contract must describe the raw full-object response and unsupported ranges")
	}
	for _, contentType := range []string{"image/*", "video/*", "application/octet-stream"} {
		if storyMedia.Responses["200"].Content[contentType] == nil {
			t.Fatalf("story media contract must declare binary response type %q", contentType)
		}
	}
	document := doc.Paths["/v1/documents"].Post.RequestBody.Content["multipart/form-data"]
	if document == nil || document.Schema == nil || document.Schema.Properties["document"] == nil {
		t.Fatal("document upload must be documented as a multipart document field")
	}
	documentUpload := doc.Paths["/v1/documents"].Post
	for _, term := range []string{"Idempotency-Key", "exact same filename, MIME type, and bytes", "returns the original document", "tombstones"} {
		if !strings.Contains(documentUpload.Description, term) {
			t.Errorf("document upload idempotency contract missing %q: %q", term, documentUpload.Description)
		}
	}
	for _, status := range []string{"200", "201", "409", "410"} {
		if documentUpload.Responses[status] == nil {
			t.Errorf("document upload must document response %s", status)
		}
	}
	if documentUpload.Responses["200"].Content["application/json"].Schema.Ref != documentUpload.Responses["201"].Content["application/json"].Schema.Ref {
		t.Fatal("idempotent replay and first upload must share the response schema")
	}
	keyHeader := false
	for _, parameter := range documentUpload.Parameters {
		if parameter.Name == "Idempotency-Key" && parameter.In == "header" {
			keyHeader = true
			break
		}
	}
	if !keyHeader {
		t.Fatal("document upload must expose Idempotency-Key as a request header")
	}
	if doc.Paths["/v1/account/terms"].Post == nil {
		t.Fatal("terms acceptance endpoint is missing")
	}
	if doc.Paths["/v1/openim/token/issue"].Post.Responses["403"] != nil || doc.Paths["/v1/stories"].Post.Responses["403"] != nil || doc.Paths["/v1/friends/search"].Post.Responses["403"] != nil {
		t.Fatal("terms acceptance must remain non-blocking for legacy app actions")
	}
	if doc.Paths["/openapi.json"] != nil || doc.Paths["/docs"] != nil {
		t.Fatal("schema-only generation must not add Huma HTTP routes")
	}
}
