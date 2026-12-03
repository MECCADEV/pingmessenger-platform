# LiveKit video calls — backend implementation plan

## Goal and boundaries

Implement backend support for direct, group, and community video calls in the PingMessenger platform API. The platform owns authorization, durable call state, policy, capacity, permission requests, REST recovery, WebSocket delivery, and push dispatch. LiveKit owns media transport and room state; clients receive short-lived scoped tokens. This plan does not modify Flutter or other frontends.

The current platform API has authenticated HTTP and WebSocket patterns, PostgreSQL persistence and notification preferences. It has no call service or LiveKit integration. Communities currently have no server-side membership/role source in this backend, so the implementation must establish an authoritative community membership boundary before enabling community calls. Group identity/membership should use OpenIM where available. Never trust IDs or roles asserted by the caller.

## Behavior and defaults

- Direct calls are limited to the two members of a direct conversation.
- Any current group member may create a group call. A group call is limited to 100 participants server-side.
- Community call creation is limited to owners/admins/moderators or a member explicitly granted `can_start_calls`.
- Community call notifications default disabled. Group message notification mode supports `mute_all`, `none`, and `mentions`; call notifications support `allow_all`/`deny_all` and default to deny. Controls are server-owned.
- Screen-share permission, participant removal, and parallel published video/screen-share limits are policy fields enforced on each request and reflected to connected clients.
- Host-approved permission requests are required when configured video or screen-share limits are reached.
- Passwords are stored as salted password hashes, never plaintext. Call tokens are short-lived and scoped to a single room and current permissions.
- WebSocket events are an optimization for connected clients. REST snapshots/cursors and persisted state remain the recovery source of truth. LiveKit webhooks reconcile media participant/room lifecycle.
- Call events and ordinary message delivery are independent. The call service must not block or replace OpenIM message delivery. WebSocket fanout failure must be recoverable from REST and must not make a committed call or policy update appear rolled back.

## Implementation phases

1. **Service contracts and configuration** — define call/policy models, repository/service interfaces, authorization boundaries, LiveKit configuration, endpoint/OpenAPI contracts, and deterministic IDs/versions.
2. **Durable API and policy enforcement** — migrations and handlers for create/list/get/join/leave/end, admin actions, call settings, permission requests, capacity and concurrency enforcement, and LiveKit room/token operations.
3. **Community authority and OpenIM boundary** — establish server-verifiable community roles/membership for calls; use OpenIM group membership/role APIs for group calls; enforce the server group-member cap where group create/member-add operations are owned. Document any OpenIM upstream limitation rather than accepting caller-supplied authorization.
4. **WebSocket and delivery recovery** — authenticated call subscriptions, versioned event envelope, per-user/context authorization, replay/snapshot cursor, heartbeats, bounded queues, and cross-replica fanout. Persist before publish; fall back to REST when delivery is lost.
5. **Push integration and deploy configuration** — policy-filtered invitation outbox delivered through OpenIM's configured FCM/APNs pipeline, LiveKit webhook secrets, Helm values/secrets/service configuration, and deployment documentation.
6. **E2E and concurrency verification** — API E2E coverage for direct/group/community authorization, settings/defaults, password, permissions, removals, 100 participant cap, LiveKit token/webhook behavior, concurrent call/message delivery, duplicate/reordered events, WebSocket disconnect/reconnect, event fanout failure, and REST fallback.
7. **Review and verification gates** — audit implementation against this plan and OpenAPI/migrations; resolve all mismatches before runtime deployment.
8. **Local MicroK8s runtime gate** — build and deploy the isolated worktree to MicroK8s with local dependencies, exercise the E2E harness against deployed endpoints, capture logs/results, and clean only task-owned Kubernetes resources.

## E2E acceptance matrix

| Scenario | Expected result |
| --- | --- |
| Direct caller is not a participant | create/join rejected; no room token issued |
| Group member starts a call | call created and authorized members can join |
| Community member starts a call | rejected unless server role grants call creation |
| Community admin/moderator starts a call | allowed; notification remains off by default |
| Group reaches 100 call participants | next join receives stable capacity error; no extra LiveKit participant token |
| Parallel video/screen-share limit reached | request enters approval path; media grant withheld until approval |
| Unauthorized user changes policy/removes participant | rejected and no event emitted |
| Valid setting update while clients are connected | committed version delivered to all authorized subscribers |
| WebSocket disconnected during update | reconnect/replay or REST snapshot returns committed version exactly once semantically |
| Concurrent message traffic and call events | message API/OpenIM delivery continues; neither path blocks or loses durable call state |
| Event fanout/Redis/notification path unavailable | API result reflects committed DB state; connected clients can recover through REST; push failure does not roll back call state |
| Duplicate/out-of-order LiveKit webhook/event | idempotent state transition; version/cursor does not regress |
| Local MicroK8s deployment | migrations ready, health checks pass, LiveKit reachable, E2E matrix passes against deployed API |

## Runtime prerequisites and known risks

- The host's default kubectl context is AWS; use `microk8s kubectl` and verify cluster/namespace before any apply or cleanup.
- Local runtime uses the optional LiveKit dev node in the task-owned Helm release; production requires external credentials, public signaling/media reachability, and TURN configuration where needed.
- Community membership persistence and group membership APIs may require a larger interface than the current platform exposes. If authorization cannot be verified from an authoritative backend, fail closed and record the missing integration as an explicit residual rather than trusting clients.
- Push provider credentials may not exist in the local cluster. Verify dispatch through a fake provider in E2E and report production delivery as unverified if credentials/configuration are absent.

## Verification record

- `go test ./...` and E2E-tag compilation pass.
- DB-backed tests pass for direct/group/community repository discovery, 101-way participant contention (100 accepted), reordered/duplicate LiveKit webhook events, call-invite default-deny/outbox retry, and concurrent ordinary-message send during an invite failure/retry.
- `TestLiveKitRoomServiceCredentialsAndReachability` passes against the local LiveKit RoomService using the MicroK8s dev credentials.
- `TestCommunityVideoCallPolicyWebSocketAndReconnect` passes against the deployed API, covering role gating, notification default, password validation, parallel camera and screen-share limits/requests, event replay/settings, and REST recovery.
- The task-owned `video-calls-e2e` Helm release is healthy in namespace `video-calls-e2e`; migration init completed and API/LiveKit/PostgreSQL pods are ready.
- Live direct/group authorization against OpenIM remains unverified because the existing OpenIM MySQL pod is CrashLoopBackOff. Those checks fail closed when OpenIM cannot verify membership. Real client WebRTC media and native APNs/FCM presentation are not covered because frontend/provider setup is outside this backend task.
