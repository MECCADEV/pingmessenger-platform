package main

import (
	"context"
	"log"
	"net"
	"net/http"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/valyala/fasthttp"
	"google.golang.org/grpc"
	"pingmessenger/internal/auth"
	"pingmessenger/internal/calls"
	"pingmessenger/internal/chainindex"
	"pingmessenger/internal/config"
	"pingmessenger/internal/documents"
	"pingmessenger/internal/httpapi"
	"pingmessenger/internal/notify"
	"pingmessenger/internal/openim"
	"pingmessenger/internal/ratelimit"
	"pingmessenger/internal/storage"
	"pingmessenger/internal/webhookgrpc"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}
	pool, err := pgxpool.New(context.Background(), cfg.DatabaseURL)
	if err != nil {
		log.Fatal(err)
	}
	defer pool.Close()
	if err := pool.Ping(context.Background()); err != nil {
		log.Fatal(err)
	}
	openIM, err := openim.NewHTTPClientWithSharedSecretAndConversationGRPC(cfg.OpenIMAPIBaseURL, cfg.OpenIMAPIToken, cfg.OpenIMSharedSecret, cfg.OpenIMAdminUserID, cfg.OpenIMConversationGRPCTarget)
	if err != nil {
		log.Fatal(err)
	}
	defer openIM.Close()
	email, err := notify.New(context.Background(), cfg)
	if err != nil {
		log.Fatal(err)
	}
	sms, err := notify.NewDirectSMS(context.Background(), cfg.AWSRegion, cfg.SMSMirrorTopicARN)
	if err != nil {
		log.Fatal(err)
	}
	tokens := auth.NewTokenManager(cfg.JWTSigningSecret, cfg.JWTIssuer, cfg.AccessTokenTTL, cfg.RefreshTokenTTL)
	deviceTokenCipher, err := auth.NewDeviceTokenCipher(cfg.DeviceTokenEncryptionKey)
	if err != nil {
		log.Fatal(err)
	}
	objects, err := storage.NewS3(context.Background(), cfg)
	if err != nil {
		log.Fatal(err)
	}
	documentObjects, err := storage.NewS3WithBucket(context.Background(), cfg, cfg.DocumentS3Bucket)
	if err != nil {
		log.Fatal(err)
	}
	documentPolicy := documents.NewPolicy(cfg.DocumentMaxBytes, cfg.DocumentMaxCount, cfg.DocumentMaxBytes24h, cfg.DocumentRetention, cfg.DocumentAllowedMIMEs)
	api := httpapi.NewWithDocuments(pool, openIM, email, sms, cfg.JWTSigningSecret, tokens, deviceTokenCipher, objects, documentObjects, cfg.S3PublicBaseURL, cfg.PingPayEventSecret, documentPolicy)
	api.ConfigureOpenIMServiceToken(cfg.OpenIMServiceToken)
	if cfg.LiveKitURL != "" {
		media, mediaErr := calls.NewLiveKit(cfg.LiveKitURL, cfg.LiveKitAPIKey, cfg.LiveKitAPISecret, cfg.LiveKitTokenTTL)
		if mediaErr != nil {
			log.Fatalf("configure LiveKit: %v", mediaErr)
		}
		api.ConfigureLiveKit(media, cfg.LiveKitClientURL, cfg.LiveKitAPIKey, cfg.LiveKitAPISecret)
	}
	api.ConfigureTermsRequiredVersion(cfg.TermsRequiredVersion)
	if err := api.ConfigureModeratorCredentials(cfg.ModeratorUsername, cfg.ModeratorPassword); err != nil {
		log.Fatal(err)
	}
	if cfg.RedisURL != "" {
		limiter, limiterErr := ratelimit.NewRedis(cfg.RedisURL)
		if limiterErr != nil {
			log.Fatal(limiterErr)
		}
		if limiterErr = limiter.Ping(context.Background()); limiterErr != nil {
			log.Fatalf("Redis rate-limit backend unavailable: %v", limiterErr)
		}
		defer limiter.Close()
		api.ConfigureRateLimiter(limiter)
	} else {
		log.Printf("REDIS_URL is empty; using process-local rate limits")
	}
	if cfg.SolanaRPCURL != "" {
		chainRepo := chainindex.NewRepository(pool)
		chainRPC := &chainindex.SolanaRPC{Endpoint: cfg.SolanaRPCURL, Client: &http.Client{Timeout: cfg.SolanaRPCTimeout}}
		api.ConfigureChainIndexer(chainindex.NewService(chainRPC, chainRepo))
	}
	grpcListener, err := net.Listen("tcp", cfg.OpenIMWebhookGRPCAddr)
	if err != nil {
		log.Fatal(err)
	}
	grpcServer := grpc.NewServer()
	webhookgrpc.Serve(grpcServer, api)
	go func() {
		if err := grpcServer.Serve(grpcListener); err != nil {
			log.Printf("webhook gRPC stopped: %v", err)
		}
	}()
	go api.RunStoryExpiry(context.Background())
	go api.RunStoryEvents(context.Background())
	go api.RunPaymentExpiry(context.Background())
	go api.RunDocumentCleanup(context.Background())
	go api.RunCallPushDelivery(context.Background())
	go api.RunNearbyCleanup(context.Background())
	// Leave room for multipart headers while allowing the story/profile handlers
	// to enforce their own 10 MiB and 5 MiB media limits with a 413 response.
	server := &fasthttp.Server{Handler: api.Router(), Name: "pingmessenger-api", MaxRequestBodySize: int(cfg.DocumentMaxBytes + 1<<20)}
	log.Printf("PingMessenger API listening on %s (%s)", cfg.HTTPAddr, cfg.AppEnv)
	if err := server.ListenAndServe(cfg.HTTPAddr); err != nil {
		log.Printf("server stopped: %v", err)
		os.Exit(1)
	}
}
