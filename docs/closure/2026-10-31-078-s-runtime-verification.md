---
title: "078-S runtime verification"
date: 2026-10-31
agent: ship
shipment: 078-S
feature: 085-F
verification_status: PASS_WITH_FOLLOW_UP
updated_at: 2026-11-01T03:51:07Z
tested_head: 402ceeecf76c24855fd2320ad29414d000adf81e
---

## Contract and environment

The runtime-verification skill used the installed workspace profile's
`runtime_validation.validator_manifest` and `validation_expectations`.
Expected surfaces are CLI and API; minimum verdict is `PASS_WITH_FOLLOW_UP`.
The workspace is Windows, on the shipment feature branch.
CLI help compiled and ran the shipment source. The parent subsequently ran
`go test ./internal/app -run TestE2E -v -count=1`: exit 0, all `TestE2E*`
cases PASS. These headless tests exercised real loopback WebSocket connections
with test fixtures, including authenticated upgrades, hydration and reconnect.
No interactive terminal, external Dev Tunnel, or browser session was observed.
The workspace has no web UI or browser runner; browser verification is not
applicable to these CLI and API surfaces.

## Validator evidence

| Surface | Adapter | Probe | Expected | Observed | Status |
| --- | --- | --- | --- | --- | --- |
| CLI | command | `go run ./cmd/intercom --help` | Usage without panic | Usage and flags printed; exit 0 | PASS |
| API | command driving real loopback WebSocket | `go test ./internal/app -run TestE2E -v -count=1` | Authenticated upgrade, history hydration and reconnect | Parent reports exit 0; all `TestE2E*` PASS on real loopback connections | PASS |
| CLI/API | command, headless application fixtures | Same E2E command | TUI stream/permissions, both first responders, destructive arbitration, auth rejection and shutdown | All corresponding E2E cases PASS | PASS |
| API | http | `ws-keepalive` | Pong within interval | Not exercised; optional probe | Not run |

Independent local checks passed at the tested HEAD:

* `gofmt -l .`: empty output
* `go vet ./...`: exit 0
* `go test ./...`: exit 0, including integration tests
* `go test -race ./internal/hub/... ./internal/agent/copilot/... ./internal/pathsafe/... ./internal/config/... ./internal/tui/...`: exit 0
* `go build ./...`: exit 0

The command adapter overrides the manifest's HTTP hint because the application
E2E harness drives real dynamically allocated loopback WebSocket endpoints.
This supplies headless connect/hydrate/approval runtime evidence, not an external
tunnel or visually observed TUI session. The optional keepalive probe has no
separate recorded result.

## Manual checkpoint evidence

| ID | Required for release | Evidence | Status |
| --- | --- | --- | --- |
| `tui-render` | true | Headless TUI stream/permission cases PASS; visual rendering and keyboard input not observed | Post-merge observation condition |
| `devtunnel-connect` | true | No external authenticated-connect confirmation; no Dev Tunnel change | Post-merge observation condition |
| `tool-approval-routing` | true | Both first-responder paths and destructive arbitration PASS headlessly; interactive local/remote flow not observed | Post-merge observation condition |

The operator explicitly adjudicated the headless evidence to
`PASS_WITH_FOLLOW_UP` and accepted these interactive checks as post-merge
observation conditions. This is a disposition of when evidence must be gathered,
not confirmation that the manual observations occurred. No checkpoint is marked
manually satisfied.

For the external tunnel check, use the existing
[Dev Tunnel credential guidance](../compound/2026-10-20-devtunnel-edge-token-and-tui-only-credential-harness.md).
Keep the edge access token separate from the intercom credential and out of logs.
No Dev Tunnel or wire changes are part of this shipment.

## Invariants and handoff

Late-joining clients must hydrate full session history. The active-tool lock
must prevent duplicate approvals. Live authenticated upgrades must work, and
polymorphic ACP payloads must not panic in the TUI.

Verification is **PASS_WITH_FOLLOW_UP**, meeting the profile's minimum verdict.
No authenticated-upgrade failure or TUI payload-decode panic was reported.
Operational closure retains the three unobserved manual checkpoints as explicit
post-merge conditions under the operator's adjudication. Monitoring, rollback,
ownership, the validation window, and risky rollout actions are recorded in the
linked
[pre-merge closure](2026-10-31-078-s-closure.md).
