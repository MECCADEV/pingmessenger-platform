# Video calls: backend contract and operations

The platform API owns call discovery, authorization, policy, durable call state,
event replay, and notification intent. LiveKit owns rooms and real-time media.
Clients obtain a room-scoped LiveKit token from the platform after joining.
This folder documents server controls and integration ownership; it does not
specify frontend work.

## Call types and controls

| Context | Who may start | Membership source | Call notification default |
| --- | --- | --- | --- |
| Direct (1:1) | Either chat participant | Existing OpenIM contact relationship | Denied |
| Group | Any group member | OpenIM group membership | Denied |
| Community | Owner, admin, moderator, or member explicitly granted `can_start_calls` | Platform community membership | Denied |

Every call has a server-enforced maximum of 100 participants. A call may have a
password. Policy controls include message notification mode (`mute_all`, `none`,
`mentions`), call invitations (`allow_all`, `deny_all`), screen sharing, maximum
parallel camera publishers, maximum parallel screen shares, and moderator
participant removal. Defaults are `none` for message notification, `deny_all`
for call invitations, screen sharing off, four concurrent video publishers,
one screen share, and participant removal off. The call creator may remove
participants; other moderators need the context's explicit removal permission.

When parallel video or screen-share capacity is reached, the new participant
joins with audio only and gets a pending permission request. The call creator or
authorized moderator can approve or deny it. Approval updates the participant's
LiveKit publish-source permission and persists a call event.

## REST API

All endpoints use the platform bearer access token.
For `POST /v1/calls` with `context_type=direct`, `context_id` is the other
participant's platform user UUID. Read/list calls can use that UUID or the
canonical pair returned in the call resource.

| Method and path | Purpose |
| --- | --- |
| `POST /v1/calls` | Start direct, group, or community call; optional password |
| `GET /v1/calls?context_type=…&context_id=…` | List calls in a chat/community context |
| `GET /v1/calls/{callID}` | Restore call, policy, and participant snapshot |
| `POST /v1/calls/{callID}/join` | Check password/capacity and return scoped LiveKit token |
| `POST /v1/calls/{callID}/leave` / `end` | Leave or end call |
| `POST /v1/calls/{callID}/participants/{userID}/remove` | Moderator removal |
| `POST /v1/calls/{callID}/permission-requests` | Request camera or screen-share capacity |
| `GET /v1/calls/{callID}/permission-requests` | Moderator queue |
| `POST /v1/calls/{callID}/permission-requests/{requestID}/review` | Approve/deny request |
| `GET` / `PUT /v1/call-policies/{contextType}/{contextID}` | Read/update server policy |
| `POST /v1/communities` and member `PUT` / `DELETE` | Manage platform community membership and roles |

Community creation and membership are currently stored by this platform service.
Group and direct membership remain authoritative in OpenIM. A community service
that already exists in another deployment should replace the platform community
repository behind this API before using both sources as independent authorities.

## WebSocket protocol and recovery

Connect to `GET /v1/calls/{callID}/ws?after={event_id}` with the same bearer
token. The server streams versioned JSON messages with `type`, `event_id`,
`version`, `call_id`, `payload`, and `created_at`. Call state changes and policy
updates are committed with their event-log row. PostgreSQL emits a notification
for other subscribers, while the current handler polls durable event rows; a
missed notification or disconnected socket does not lose state.

Reconnect with the highest received `event_id` to replay later events. Use
`GET /v1/calls/{callID}` as a snapshot fallback, then reconnect from the last
cursor. Events are retained with the call and have no time-based pruning yet.
The socket is authorized against current chat/community membership on connect.

## Client integration

Use the platform API for call lifecycle and authorization, then use the
LiveKit client SDK for media:

1. With the platform bearer token, create a call using
   `POST /v1/calls` with `context_type` (`direct`, `group`, or `community`) and
   the corresponding `context_id`. A group call uses the OpenIM group ID. A
   direct call uses the other participant's platform user UUID. Community
   calls use the platform community UUID.
2. Discover and restore calls with
   `GET /v1/calls?context_type=…&context_id=…` and `GET /v1/calls/{callID}`.
3. Join with `POST /v1/calls/{callID}/join` (include `password` when set). The
   response contains `livekit_url`, a short-lived `token`, `expires_in_seconds`,
   the call, and the caller's participant permissions.
4. Connect the LiveKit SDK using the returned URL and token. Do not put the
   platform bearer token into the LiveKit SDK.
5. Keep call state in sync using the authenticated platform WebSocket at
   `GET /v1/calls/{callID}/ws`. Resume with `?after=<event_id>`; on socket
   failure, fetch `GET /v1/calls/{callID}` and reconnect from the last persisted
   event ID. Apply permission-request and policy events to the app's call
   controls. LiveKit remains the source for realtime media and participant
   track events.
6. Call `POST /v1/calls/{callID}/leave` when a participant leaves. Call
   `POST /v1/calls/{callID}/end` to end a call as its creator.

An audio-only participant can publish microphone audio. Camera and screen-share
publish permissions are returned on join; request access through
`POST /v1/calls/{callID}/permission-requests` if a parallel media limit is
reached. Calls are capped at 100 participants. Group and community call
notifications default to `deny_all`; administrators can change the server-side
policy with `PUT /v1/call-policies/{contextType}/{contextID}`.

### LiveKit client SDKs

Use the platform-specific LiveKit SDK and follow its current install and
permission setup instructions:

| Client | Official SDK guide |
| --- | --- |
| Flutter | [Flutter SDK](https://docs.livekit.io/reference/client-sdk-flutter/) |
| Android | [Android SDK](https://docs.livekit.io/reference/client-sdk-android/) |
| iOS / Swift | [Swift SDK](https://docs.livekit.io/reference/client-sdk-swift/) |
| React Native | [React Native SDK](https://docs.livekit.io/reference/client-sdk-react-native/) |
| Web / JavaScript | [JavaScript SDK](https://docs.livekit.io/reference/client-sdk-js/) |
| SDK index and connection guide | [Platform SDKs](https://docs.livekit.io/transport/sdk-platforms/), [connecting to a room](https://docs.livekit.io/intro/basics/connect/) |

The LiveKit URL returned by the platform must be reachable by the client, and
the production media network must allow the configured ICE paths. See the
[self-hosted port and firewall requirements](https://docs.livekit.io/transport/self-hosting/ports-firewall/).

## Notification delivery

Call invite intent is inserted into a PostgreSQL outbox in the same transaction
as call creation, only when the context policy is `allow_all`. A worker retries
delivery through OpenIM's custom message and offline-push pipeline. OpenIM's
configured FCM and APNs credentials deliver the device push; this service does
not keep provider credentials. Group invitations are sent as an OpenIM group
message projection. In-app call state uses the call REST/WebSocket APIs.

## Control and ownership matrix

| Capability | Owner / dependency | Platform API work in this repository | External configuration or client work |
| --- | --- | --- | --- |
| Room creation, room tokens, participant removal, publish permissions | LiveKit | Token minting, permission checks, room-service calls, signed webhooks | LiveKit URL/key/secret; reachable signaling and media ports, TURN for networks that require relay |
| Direct/group membership | OpenIM | Query relationship/group role before authorizing API calls | OpenIM API and credentials must be healthy |
| Community roles and call settings | Platform PostgreSQL | Roles, policy, call state, limits and audit/replay events | Existing community service integration if it is authoritative elsewhere |
| Push transport | OpenIM notification service | Durable invitation outbox and retry; custom call-invite payload | FCM service account and APNs key/certificate configured in OpenIM; mobile clients must handle invite payload |
| Native incoming-call UI, ringtone, camera/mic prompts | iOS/Android/web client | Return LiveKit URL/token and call metadata | CallKit/Android Telecom/browser UI and media SDK integration are client work |
| Enterprise provider-managed push identity or device policy | Apple/Google organization accounts | No provider-account API is owned here | Organization must configure APNs/FCM and any managed-device policy in the provider/admin consoles |

The platform cannot create Apple/Google organization credentials or enforce
CallKit/Android OS presentation from a backend. It can only deliver an
authorized invitation through configured push infrastructure and expose the
call state for an app client.

## Local deployment

The chart's optional `livekit.enabled` dev node is for API token and room
control integration. Its default client URL is loopback for local port-forward
testing. It is not a production media topology. Configure externally reachable
client URL, UDP/TCP firewall and TURN settings before connecting real clients.
On a local MicroK8s host where kubelet port-forward is unavailable, run the API
E2E suite against the current API pod IP from `microk8s kubectl get pods -n
video-calls-e2e -o wide`.

## Production deployment

The production EKS cluster is private for application workloads, so LiveKit
media runs on a dedicated public EKS node. This follows LiveKit's host-network
deployment model and keeps the UDP/TCP media rules off the general worker-node
security group. Provision the isolated node group from the repository root:

```sh
AWS_PROFILE=chainsystems AWS_REGION=ap-south-1 EKS_CLUSTER=shark \
  ./deploy/livekit/provision-public-nodegroup.sh
```

The script adds TCP 7881 and UDP 50000–60000 inbound only to the dedicated
LiveKit media security group. TCP 7880 is allowed from the existing EKS worker
security group for server-to-server signaling/API traffic. Then install the
server and signaling route with an EKS kubeconfig for `shark`:

```sh
KUBECONFIG=/tmp/shark-kubeconfig aws eks update-kubeconfig \
  --profile chainsystems --region ap-south-1 --name shark \
  --kubeconfig /tmp/shark-kubeconfig
KUBECONFIG=/tmp/shark-kubeconfig ./deploy/livekit/install-production.sh
```

The install script generates an API key and secret and stores them in
Kubernetes Secrets in the LiveKit and `pingmessenger` namespaces. It does not
print the credentials. The production API workflow reads
`pingmessenger-livekit-runtime` and fails before changing the API image if the
secret is missing. The script installs one LiveKit node (not a highly available
or autoscaling media cluster); multi-node scale requires Redis and additional
dedicated public nodes. TURN is not enabled in this first deployment, so clients
whose networks block UDP and TCP 7881 may require a later TURN/TLS service.

The `pingmessenger-livekit-signaling` HTTPRoute sends `/rtc` to the `livekit-media`
service on the existing
HTTPS API host, so no additional public signaling port or certificate is
needed. Clients still connect to the LiveKit host candidates on the dedicated
node's public address for media.

Live E2E tests are opt-in:

```sh
E2E_BASE_URL=http://<api-pod-ip>:8080 go test -tags=e2e ./tests/e2e -run TestCommunityVideoCallPolicyWebSocketAndReconnect
E2E_BASE_URL=https://api-platform-pingmessenger.meainternal.com go test -tags=e2e ./tests/e2e -run '^TestGroupVideoCallUsesOpenIMMembershipAndLiveKit$' -count=1
TEST_DATABASE_URL=postgres://... go test ./internal/calls -run 'TestConcurrentJoins|TestLiveKitWebhook'
LIVEKIT_TEST_URL=http://<livekit-pod-ip>:7880 LIVEKIT_TEST_API_KEY=... LIVEKIT_TEST_API_SECRET=... go test ./internal/calls -run TestLiveKitRoomServiceCredentialsAndReachability
```

Database tests cover direct/group/community call discovery, 101 simultaneous
joins (exactly 100 succeed), duplicate/reordered webhook handling, and
policy-gated invitation outbox retries. An HTTP integration test races a
simulated OpenIM call-invite failure/retry alongside ordinary message delivery.
The deployed API test covers community-role authorization, default deny,
password call join, parallel video and screen-share limits, permission approval,
WebSocket replay, settings delivery, and REST recovery. A client-side WebRTC
media session is not tested by these backend-only checks.
