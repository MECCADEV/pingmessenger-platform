package httpapi

import (
	"bytes"
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/fasthttp/router"
	"github.com/go-playground/validator/v10"
	json "github.com/goccy/go-json"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/valyala/fasthttp"
	"golang.org/x/crypto/bcrypt"
	"pingmessenger/internal/auth"
	"pingmessenger/internal/calls"
	"pingmessenger/internal/chainindex"
	channelstore "pingmessenger/internal/channels"
	"pingmessenger/internal/disappearing"
	"pingmessenger/internal/documents"
	"pingmessenger/internal/messages"
	"pingmessenger/internal/notifications"
	"pingmessenger/internal/notify"
	"pingmessenger/internal/openapi"
	"pingmessenger/internal/openim"
	"pingmessenger/internal/payments"
	"pingmessenger/internal/ratelimit"
	"pingmessenger/internal/reports"
	"pingmessenger/internal/storage"
	"pingmessenger/internal/stories"
	"pingmessenger/internal/timers"
)

type API struct {
	shortsDB                *pgxpool.Pool
	db                      Pinger
	openIM                  openim.Client
	payments                *payments.Service
	disappearing            *disappearing.Service
	timers                  *timers.Repository
	users                   *auth.UserRepository
	email                   notify.EmailSender
	sms                     notify.SMSSender
	otpSecret               string
	tokens                  *auth.TokenManager
	deviceTokenCipher       *auth.DeviceTokenCipher
	objects                 storage.ObjectStore
	documentObjects         storage.ObjectStore
	assetBase               string
	paymentEventSecret      string
	termsRequiredVersion    string
	moderatorUsername       string
	moderatorPasswordHash   string
	chainIndexer            *chainindex.IndexerService
	stories                 *stories.Repository
	notificationPreferences *notifications.Repository
	openIMServiceToken      string
	documents               *documents.Repository
	reports                 *reports.Repository
	channels                *channelstore.Repository
	videoCalls              *calls.Repository
	callMedia               calls.Media
	liveKitClientURL        string
	liveKitAPIKey           string
	liveKitAPISecret        string
	documentPolicy          documents.Policy
	storySubsMu             sync.RWMutex
	storySubs               map[string]map[*storySubscription]struct{}
	storyURLMu              sync.Mutex
	storyURLs               map[string]storyURLCacheEntry
	validate                *validator.Validate
	limiter                 ratelimit.Limiter
}

// ConfigureChainIndexer attaches the optional chain observation path. The
// platform still serves payment intents when no RPC provider is configured.
func (a *API) ConfigureChainIndexer(indexer *chainindex.IndexerService) { a.chainIndexer = indexer }

// ConfigureCallMedia attaches the server-side LiveKit adapter. Call state and
// authorization remain available from PostgreSQL even when the media service
// is temporarily unreachable.
func (a *API) ConfigureCallMedia(media calls.Media) { a.callMedia = media }

func (a *API) ConfigureLiveKit(media calls.Media, clientURL, apiKey, apiSecret string) {
	a.callMedia = media
	a.liveKitClientURL = clientURL
	a.liveKitAPIKey = apiKey
	a.liveKitAPISecret = apiSecret
}

// RunCallPushDelivery retries call invitation projections through OpenIM's
// existing offline-push pipeline, which dispatches configured FCM/APNs pushes.
func (a *API) RunCallPushDelivery(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			items, err := a.videoCalls.ClaimPushBatch(ctx, 50)
			if err != nil {
				log.Printf("claim call push outbox: %v", err)
				continue
			}
			for _, item := range items {
				deliveryErr := a.sendCallPush(ctx, item)
				if item.ContextType == calls.Direct && deliveryErr != nil && item.Attempts >= 3 {
					log.Printf("direct call push attempts exhausted, outbox id=%d", item.ID)
					continue
				}
				if errors.Is(deliveryErr, errDirectPushUnconfirmed) {
					log.Printf("direct call push delivery unconfirmed, outbox id=%d", item.ID)
					continue
				}
				if finishErr := a.videoCalls.FinishPush(ctx, item.ID, deliveryErr); finishErr != nil {
					log.Printf("finish call push outbox id=%d: %v", item.ID, finishErr)
				}
			}
		}
	}
}

func (a *API) sendCallPush(ctx context.Context, item calls.PushDelivery) error {
	if a.openIM == nil {
		return fmt.Errorf("OpenIM client is not configured")
	}
	if item.ContextType == calls.Direct {
		return a.sendDirectCallPush(ctx, item)
	}
	sender, err := a.users.OpenIMUserID(ctx, item.CreatorID)
	if err != nil || sender == "" {
		return fmt.Errorf("resolve call creator identity: %w", err)
	}
	receiver := item.RecipientGroupID
	sessionType := int32(2)
	if item.RecipientGroupID == "" {
		receiver, err = a.users.OpenIMUserID(ctx, item.RecipientUserID)
		if err != nil || receiver == "" {
			return fmt.Errorf("resolve call recipient identity: %w", err)
		}
		sessionType = 1
	}
	payload, err := json.Marshal(map[string]any{"schema": "pingmessenger.call_invite.v1", "type": "call_invite", "version": 1, "data": item.Payload})
	if err != nil {
		return err
	}
	_, err = a.openIM.SendCustomMessage(ctx, &openim.SendCustomMessageRequest{SendID: sender, RecvID: receiver, ContentType: messages.ContentTypeCustom, SessionType: sessionType, Content: map[string]any{"data": string(payload), "extension": `{"schema":"pingmessenger.call_invite.v1","render":"call_invite"}`, "description": "Incoming video call"}, OfflinePushInfo: map[string]any{"title": "Video call", "desc": "Incoming video call", "ex": string(payload)}, Ex: `{"source":"pingmessenger-platform","kind":"call_invite"}`})
	return err
}

// ConfigureOpenIMServiceToken enables the private OpenIM notification resolver.
func (a *API) ConfigureOpenIMServiceToken(token string) {
	a.openIMServiceToken = strings.TrimSpace(token)
}

func (a *API) validOpenIMServiceToken(candidate string) bool {
	if a.openIMServiceToken == "" || len(candidate) != len(a.openIMServiceToken) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(a.openIMServiceToken)) == 1
}

type Pinger interface{ Ping(context.Context) error }

func New(pool *pgxpool.Pool, openIM openim.Client, email notify.EmailSender, sms notify.SMSSender, otpSecret string, tokens *auth.TokenManager, deviceTokenCipher *auth.DeviceTokenCipher, objects storage.ObjectStore, assetBase, paymentEventSecret string) *API {
	return NewWithDocuments(pool, openIM, email, sms, otpSecret, tokens, deviceTokenCipher, objects, objects, assetBase, paymentEventSecret, documents.DefaultPolicy())
}

func NewWithDocuments(pool *pgxpool.Pool, openIM openim.Client, email notify.EmailSender, sms notify.SMSSender, otpSecret string, tokens *auth.TokenManager, deviceTokenCipher *auth.DeviceTokenCipher, objects, documentObjects storage.ObjectStore, assetBase, paymentEventSecret string, documentPolicy documents.Policy) *API {
	return &API{shortsDB: pool, db: pool, openIM: openIM, payments: payments.NewService(payments.NewRepository(pool)), disappearing: disappearing.NewService(disappearing.NewRepository(pool)), timers: timers.NewRepository(pool), users: auth.NewUserRepository(pool), email: email, sms: sms, otpSecret: otpSecret, tokens: tokens, deviceTokenCipher: deviceTokenCipher, objects: objects, documentObjects: documentObjects, assetBase: assetBase, paymentEventSecret: paymentEventSecret, termsRequiredVersion: defaultTermsRequiredVersion, stories: stories.NewRepository(pool), notificationPreferences: notifications.NewRepository(pool), documents: documents.NewRepository(pool), reports: reports.NewRepository(pool), channels: channelstore.NewRepository(pool), videoCalls: calls.NewRepository(pool), documentPolicy: documentPolicy, storySubs: make(map[string]map[*storySubscription]struct{}), storyURLs: make(map[string]storyURLCacheEntry), validate: validator.New(), limiter: ratelimit.NewLocal()}
}

// ConfigureRateLimiter replaces the development-local limiter with the shared
// Redis implementation used by a multi-replica deployment.
func (a *API) ConfigureRateLimiter(limiter ratelimit.Limiter) {
	if limiter != nil {
		a.limiter = limiter
	}
}

// ConfigureModeratorCredentials enables the separately managed, pre-created
// moderator account. An empty username or hash leaves Basic Auth disabled.
func (a *API) ConfigureModeratorCredentials(username, password string) error {
	if username == "" && password == "" {
		a.moderatorUsername = ""
		a.moderatorPasswordHash = ""
		return nil
	}
	if username == "" || len(username) > 64 || strings.ContainsAny(username, ":\r\n") || len(password) < 16 || len(password) > 72 {
		return fmt.Errorf("moderator username and a 16-72 byte password must be configured together")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return fmt.Errorf("could not hash moderator password: %w", err)
	}
	a.moderatorUsername = username
	a.moderatorPasswordHash = string(hash)
	return nil
}

func (a *API) Router() fasthttp.RequestHandler {
	r := router.New()
	r.GET("/healthz", a.health)
	r.GET("/openapi.json", a.openAPIDocument)
	r.GET("/admin", a.serveModeratorUI)
	r.GET("/admin/{filepath:*}", a.serveModeratorUI)
	a.registerAuthRoutes(r)
	a.registerAccountRoutes(r)
	a.registerUsernameAvailabilityWS(r)
	a.registerPasswordRoutes(r)
	a.registerMFARoutes(r)
	a.registerSecurityRoutes(r)
	a.registerProfileRoutes(r)
	a.registerFriendRoutes(r)
	a.registerBlockRoutes(r)
	a.registerOpenIMRoutes(r)
	a.registerPaymentRoutes(r)
	a.registerDisappearingRoutes(r)
	a.registerStoryRoutes(r)
	a.registerShortRoutes(r)
	a.registerDocumentRoutes(r)
	a.registerChannelRoutes(r)
	a.registerNotificationRoutes(r)
	a.registerVideoCallRoutes(r)
	r.POST("/v1/nearby/visibility", a.setNearby)
	r.POST("/v1/nearby/renew", a.renewNearby)
	r.DELETE("/v1/nearby/renew", a.renewNearby)
	r.DELETE("/v1/nearby/visibility", a.stopNearby)
	r.GET("/v1/nearby/people", a.nearbyPeople)
	r.GET("/v1/pings/mine", a.myPings)
	r.POST("/v1/pings", a.createMyPing)
	a.registerReportRoutes(r)
	return r.Handler
}

// openAPIDocument exposes the checked-in Huma-derived schema while leaving
// FastHTTP as the only runtime router and handler implementation.
func (a *API) openAPIDocument(ctx *fasthttp.RequestCtx) {
	document, err := openapi.Document()
	if err != nil {
		writeJSON(ctx, http.StatusInternalServerError, map[string]string{"error": "could not generate OpenAPI document"})
		return
	}
	body, err := document.MarshalJSON()
	if err != nil {
		writeJSON(ctx, http.StatusInternalServerError, map[string]string{"error": "could not marshal OpenAPI document"})
		return
	}
	ctx.SetStatusCode(http.StatusOK)
	ctx.SetContentType("application/vnd.oai.openapi+json;version=3.1")
	_, _ = ctx.Write(body)
}

type signupRequest struct {
	Username     string `json:"username" validate:"omitempty,min=3,max=64"`
	Password     string `json:"password" validate:"required,min=6,max=256"`
	Nickname     string `json:"nickname" validate:"omitempty,max=128"`
	Email        string `json:"email" validate:"omitempty,email,max=254"`
	Phone        string `json:"phone" validate:"omitempty,max=32"`
	PlatformID   string `json:"platform_id" validate:"omitempty,max=64"`
	DeviceName   string `json:"device_name" validate:"omitempty,max=128"`
	DeviceID     string `json:"device_id" validate:"omitempty,max=128"`
	TermsVersion string `json:"terms_version" validate:"omitempty,max=64"`
}
type usernameRequest struct {
	Username string `json:"username" validate:"required,min=3,max=64"`
}

func (a *API) signup(ctx *fasthttp.RequestCtx) {
	var request signupRequest
	if err := a.DecodeAndValidate(ctx, &request); err != nil {
		writeJSON(ctx, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	if request.Email != "" && request.Phone != "" {
		writeJSON(ctx, http.StatusUnprocessableEntity, map[string]string{"error": "provide at most one contact during signup"})
		return
	}
	platform := request.PlatformID
	if platform == "" {
		platform = "web"
	}
	platform, ok := auth.NormalizePlatform(platform)
	if !ok {
		writeJSON(ctx, http.StatusUnprocessableEntity, map[string]string{"error": "unsupported platform_id"})
		return
	}
	username := strings.ToLower(strings.TrimSpace(request.Username))
	passwordHash, err := auth.HashPassword(request.Password)
	if err != nil {
		writeJSON(ctx, http.StatusInternalServerError, map[string]string{"error": "could not secure password"})
		return
	}
	var kind, value *string
	if request.Email != "" {
		k, v := "email", strings.ToLower(strings.TrimSpace(request.Email))
		kind, value = &k, &v
	}
	if request.Phone != "" {
		k := "phone"
		v, phoneErr := normalizeContactValue(k, request.Phone)
		if phoneErr != nil {
			writeJSON(ctx, http.StatusUnprocessableEntity, map[string]string{"error": phoneErr.Error()})
			return
		}
		kind, value = &k, &v
	}
	nickname := strings.TrimSpace(request.Nickname)
	created, err := a.users.Create(context.Background(), &auth.CreateUserParams{Username: username, PasswordHash: passwordHash, Nickname: nickname, ContactKind: kind, ContactValue: value, TermsAcceptedVersion: optionalTermsVersion(request.TermsVersion)})
	if err != nil {
		var pgError *pgconn.PgError
		if strings.Contains(err.Error(), "duplicate key") || strings.Contains(err.Error(), "identity already reserved") || (errors.As(err, &pgError) && pgError.Code == "23505") {
			writeJSON(ctx, http.StatusConflict, map[string]string{"error": "username or contact already exists"})
			return
		}
		writeJSON(ctx, http.StatusInternalServerError, map[string]string{"error": "could not create account"})
		return
	}
	// OpenIM's deployed storage accepts only alphanumeric user IDs. Keep the
	// platform UUID as the database identity, and derive a stable safe OpenIM
	// identity from it rather than sending UUID hyphens to OpenIM.
	sync := "complete"
	openIMUserID := "pm" + strings.ReplaceAll(created.ID, "-", "")
	openIMNickname := nickname
	if openIMNickname == "" {
		openIMNickname = username
		if openIMNickname == "" {
			openIMNickname = created.PingID
		}
	}
	// Keep the upstream provision result explicit. Only persist the mapping once
	// OpenIM accepted the user; a failed provision remains repairable by the
	// token-issue path instead of leaving a false local mapping behind.
	_, provisionErr := a.openIM.ProvisionUser(context.Background(), &openim.ProvisionUserRequest{UserID: openIMUserID, Nickname: openIMNickname})
	var mapErr error
	if provisionErr == nil || strings.Contains(strings.ToLower(provisionErr.Error()), "already") {
		mapErr = a.users.SetOpenIMUserID(context.Background(), created.ID, openIMUserID)
	}
	if (provisionErr != nil && !strings.Contains(strings.ToLower(provisionErr.Error()), "already")) || mapErr != nil {
		sync = "pending"
	}
	tokens, err := a.newSession(created.ID, platform, request.DeviceName, request.DeviceID)
	if err != nil {
		writeJSON(ctx, http.StatusInternalServerError, map[string]string{"error": "account created but could not issue session"})
		return
	}
	response := make(map[string]any, len(tokens)+5)
	for key, value := range tokens {
		response[key] = value
	}
	response["user_id"] = created.ID
	response["ping_id"] = created.PingID
	response["status"] = "active"
	response["openim_sync"] = sync
	response["terms_accepted_version"] = optionalTermsVersion(request.TermsVersion)
	response["terms_required_version"] = a.termsRequiredVersion
	writeJSON(ctx, http.StatusCreated, response)
}

func (a *API) verifyUsername(ctx *fasthttp.RequestCtx) {
	var request usernameRequest
	if err := a.DecodeAndValidate(ctx, &request); err != nil {
		writeJSON(ctx, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	available, err := a.users.UsernameAvailable(context.Background(), strings.ToLower(strings.TrimSpace(request.Username)))
	if err != nil {
		writeJSON(ctx, http.StatusInternalServerError, map[string]string{"error": "could not verify username"})
		return
	}
	writeJSON(ctx, http.StatusOK, map[string]bool{"available": available})
}

func (a *API) health(ctx *fasthttp.RequestCtx) {
	if err := a.db.Ping(context.Background()); err != nil {
		writeJSON(ctx, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
		return
	}
	writeJSON(ctx, http.StatusOK, map[string]string{"status": "ok"})
}
func (a *API) authenticated(ctx *fasthttp.RequestCtx) (string, string, bool) {
	raw := strings.TrimSpace(string(ctx.Request.Header.Peek("Authorization")))
	if !strings.HasPrefix(raw, "Bearer ") {
		return "", "", false
	}
	claims, err := a.tokens.VerifyAccess(strings.TrimPrefix(raw, "Bearer "))
	if err != nil {
		return "", "", false
	}
	userID, ok1 := claims["sub"].(string)
	sessionID, ok2 := claims["sid"].(string)
	if !ok1 || !ok2 || !a.users.SessionActive(context.Background(), userID, sessionID) {
		return "", "", false
	}
	return userID, sessionID, true
}

// DecodeAndValidate is the only request-body entry point for API handlers.
// It rejects typoed/unknown fields and a second JSON value before validating
// the DTO's structural constraints. Authorization and database checks belong
// to the service layer.
func (a *API) DecodeAndValidate(ctx *fasthttp.RequestCtx, target any) error {
	// FastHTTP commonly buffers request bodies, in which case RequestBodyStream
	// is nil. Decode the stable buffered slice instead of dereferencing it.
	decoder := json.NewDecoder(bytes.NewReader(ctx.PostBody()))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("invalid JSON payload: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf("request body must contain exactly one JSON value")
	}
	if err := a.validate.Struct(target); err != nil {
		return fmt.Errorf("invalid payload: %w", err)
	}
	return nil
}

func writeJSON(ctx *fasthttp.RequestCtx, status int, body any) {
	ctx.SetStatusCode(status)
	ctx.SetContentType("application/json; charset=utf-8")
	if err := json.NewEncoder(ctx).Encode(body); err != nil {
		ctx.SetStatusCode(http.StatusInternalServerError)
	}
}
