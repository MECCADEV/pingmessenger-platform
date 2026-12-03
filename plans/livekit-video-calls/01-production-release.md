# Production release follow-up

## Objective

Reconcile the call implementation against current `origin/main`, publish the
client contract, provision a reachable production LiveKit media service in the
`chainsystems` EKS account, deploy the API, then run production-safe checks.

## Findings and decisions

- Current `origin/main` is newer than the implementation's original base and
  owns migration versions 0034 and 0035. Call persistence is migration 0036.
- Production deploy workflow builds and deploys the API but requires a runtime
  LiveKit secret. It now fails before image mutation if that secret is absent.
- EKS cluster `shark` has public subnets and a private worker node group. LiveKit
  self-hosting requires host networking and direct ICE traffic, so the media
  server is isolated on a dedicated public node group with a separate security
  group. The existing HTTPS API hostname carries signaling under `/rtc`.
- The initial production topology is one media node and does not enable TURN or
  multi-node Redis. This is enough to validate connectivity and supported media
  paths, but is not a high availability topology.
- Client lifecycle and authorization use Platform REST/WebSocket APIs; the
  LiveKit client SDK handles the media session. See
  `docs/video-calls/README.md` and `changesets/0.18.0.yaml`.

## Acceptance matrix

| Scenario | Verification |
| --- | --- |
| Updated main compatibility | Unit/integration suite and generated OpenAPI check pass after rebase. |
| EKS media nodes | Dedicated node group is ACTIVE, tainted/labeled, and public. Only media ports are open on its extra security group. |
| LiveKit and signaling | Official pinned Helm chart is healthy; `/rtc` HTTPRoute is Accepted and ResolvedRefs. |
| API production rollout | Production workflow preflight passes, migration 0036 runs, API rollout and existing smoke checks pass, OpenAPI includes call paths. |
| Call service | Authenticated call API can create/join/end a disposable test call; LiveKit room control and scoped token work. |
| Client media | SDK client joins with returned URL/token and carries audio/video over production ICE ports. |
| Membership | Successful group membership authorization and rejection of a non-member against production OpenIM. |
| Existing chat reliability | Invitation dispatch/retry does not block ordinary OpenIM message delivery. |

## Execution notes

Production E2E must use test users and must never send an invitation to real
members. Client-media verification needs a real test client; API room-control
checks do not prove WebRTC packet flow. The current automated E2E creates
disposable records and does not yet delete the community/call rows, so do not
run that full community scenario against production without adding cleanup or
using an isolated test tenant.
