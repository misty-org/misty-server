# Misty cleanup report

**Pass 1 · Server, CLI and cloud · Local branch `cleanup`**

The three repositories built and passed their final suites. The cleanup removed 43 server method-and-path pairs and 9,032 lines across 23 implementation commits. Two add-on callers still need app changes. Cloud VM retirement remains partial because the desktop host picker still uses the service.

## Scope and results

| Repository | Compared revisions | Commits | Files | Removed lines | Added lines |
|---|---|---:|---:|---:|---:|
| misty-server | `84d74ac9..21aa8418` | 17 | 168 | 8,653 | 586 |
| misty-cli | `8f6b553f..dbaa0a19` | 3 | 11 | 208 | 4 |
| misty-cloud | `0e9a54d..1070d77` | 3 | 14 | 171 | 6 |
| **Total** | | **23** | **193** | **9,032** | **596** |

Counts compare the recorded revisions directly and exclude this report. Nothing was pushed. No migrations, licenses or notices changed. Database checks ran against disposable PostgreSQL instances. The development database was untouched.

- **Server** removed bot schedule and delegation copies, task execution tracking, unused owner sync APIs, add-ons, Journal writes and uploads, and unused push, profile and boost endpoints. Old rate policies and obsolete host test launchers were removed.
- **CLI** removed desktop app catalog sync, standalone SDK repository hooks and the background-host check. All four Go tests invoked by its launcher were already absent. Embedded SDK checks remain in use.
- **Cloud** removed the public artifact deployment, unused VM lookup and heartbeat endpoints, and unused metrics helpers. VM creation, listing, deletion and expiry remain live.

## App handoff

Remove these callers before shipping the app against the cleaned server. Paths are relative to `misty/`.

| Removed endpoint | Caller and follow-up |
|---|---|
| `GET /v1/spaces/{spaceID}/extension-bundle` | Remove `fetchSpaceExtensionBundle` from `src/features/plugins/api/space_bundles.ts` and its use in `src/desktop/shell/DesktopLayout/hub/HubExtensionsView.tsx`. |
| `POST /v1/auth/integration` | Remove the integration-token branch and `integrationSignIn` in `packages/sdk/src/sign_in.ts`. Update `packages/sdk/src/sign_in.test.ts`. Preserve ordinary sign-in. |

The caller search found no live requests to Space integration management or the extension bundle PUT endpoint.

## Routes retained for live callers

| Endpoint | Dependency |
|---|---|
| GET and PUT workspace threads, DELETE individual threads under `/v1/me/workspaces/{workspaceID}/threads` | `src/features/sessions/workspace_threads_api.ts` |
| `GET /v1/spaces/{spaceID}/threads` | `src/features/spaces/api/chat.ts` |
| `PUT /v1/me/sessions/current/push/activities/{threadID}` | `src/features/settings/mobile_push.ts` registers APNs activities. Session cleanup and sign-out still remove targets. |
| `GET /.well-known/misty-push-key` | The standalone relay fetches origin keys in `cmd/misty-push-relay/origins.go`. |
| `GET /v1/spaces/{spaceID}/notes/{noteID}` | Agent runs resolve references in `src/features/agents/runs/local-run/resolved_context.ts`. Realtime presence also requires database access checks for existing notes. |
| `PUT /v1/spaces/{spaceID}/items/{kind}/{itemID}/visibility` | `packages/sdk/src/api_client.ts` changes artifact visibility. |
| Cloud GET and POST `/v1/vms`, DELETE `/v1/vms/{id}` and corresponding preflight requests | Desktop `HostPicker.tsx` renders `CloudVmsSection.tsx`, which calls `cloud_vms.ts`. Remove that dependency before retiring the remaining service. |

The LiveKit webhook, bots and mentions, private and published memory, Space messaging and calls, sign-in, 2FA and credential protection remain in place.

## Migration review

These are candidates for the later schema review. No schema changes were made.

| Status | Tables or columns |
|---|---|
| Feature paths removed | `owner_workflows`, `owner_workflow_runs`, `owner_bot_delegations`, `owner_run_requests`, `owner_run_events`, `space_task_executions`, `space_extension_bundles` |
| Retired features with account cleanup references | `space_personal_item_state` and `space_integrations`. Review `internal/platform/db/account_purge.go` before dropping either. |
| Columns to review | `account_controls.integrations_per_space`, `space_library_uploads.note_id` and the `owner_workspaces` fields `device_id`, `name`, `metadata_json`, `revision`, `archived_at`, `created_at` and `updated_at`. Check constraints and triggers during the squash. |
| Still required | Workspace threads and agent sessions use `owner_workspaces.id`, `server_id` and `owner_user_id`. Existing note reads, search, presence, export and retention still use Journal data. Space limits read `space_boosts`. The VM service uses `billing.cloud_vms`. |

## Verification

| Check | Baseline | Final |
|---|---|---|
| Server · `misty server test --isolated` | Passed | Passed |
| CLI · `cargo test` | 262 passed | 260 passed after obsolete tests were removed |
| Cloud · `go test ./...` | Passed | Passed |

No pre-existing failures reproduced, and no new failures remained. A temporary test fixture forced public visibility in solo Spaces. The corrected fixture uses the database default, and the privacy test and full isolated suite passed.

Both Go repositories passed build and vet. The CLI passed build, formatting and Clippy. The server route inventory was regenerated through the isolated runner. The three modified collaboration TypeScript test files passed syntax checks. Their separate browser suite was not run.

## Removed server routes

The following entries come directly from the [route inventory](../test/contract/http/app/routes.golden) diff. Cloud routes are tracked separately.

```text
DELETE /v1/me/sessions/current/push/activities/{threadID}
DELETE /v1/spaces/{spaceID}/integrations/{integrationID}
DELETE /v1/spaces/{spaceID}/notes/{noteID}
DELETE /v1/spaces/{spaceID}/notes/{noteID}/assets/{assetID}
GET /v1/me/bots/{botID}/delegations
GET /v1/me/bots/{botID}/schedules
GET /v1/me/capabilities
GET /v1/me/runs/{runID}/events
GET /v1/me/workspaces
GET /v1/people/{userID}/shared-spaces
GET /v1/push/vapid
GET /v1/spaces/{spaceID}/boosts
GET /v1/spaces/{spaceID}/extension-bundle
GET /v1/spaces/{spaceID}/integrations
GET /v1/spaces/{spaceID}/item-state
GET /v1/spaces/{spaceID}/notes
GET /v1/spaces/{spaceID}/notes/{noteID}/assets
GET /v1/spaces/{spaceID}/notes/{noteID}/assets/{assetID}/download
GET /v1/spaces/{spaceID}/notes/{noteID}/backlinks
GET /v1/spaces/{spaceID}/tasks/{taskID}/executions
PATCH /v1/spaces/{spaceID}/integrations/{integrationID}
PATCH /v1/spaces/{spaceID}/item-state
PATCH /v1/spaces/{spaceID}/notes/{noteID}
PATCH /v1/spaces/{spaceID}/notes/{noteID}/metadata
PATCH /v1/spaces/{spaceID}/tasks/{taskID}/executions/{executionID}
POST /operator/v1/push-relay/link
POST /v1/auth/integration
POST /v1/me/bots/{botID}/schedules/{scheduleID}/claim
POST /v1/me/runs
POST /v1/me/runs/{runID}/events
POST /v1/server/push-relay/link
POST /v1/spaces/{spaceID}/integrations
POST /v1/spaces/{spaceID}/integrations/{integrationID}/token
POST /v1/spaces/{spaceID}/notes
POST /v1/spaces/{spaceID}/notes/{noteID}/assets/uploads
POST /v1/spaces/{spaceID}/notes/{noteID}/assets/uploads/{uploadID}/finalize
POST /v1/spaces/{spaceID}/tasks/{taskID}/executions
PUT /operator/v1/spaces/{spaceID}/boosts/{id}
PUT /v1/me/bots/{botID}/delegations
PUT /v1/me/bots/{botID}/schedules
PUT /v1/me/workspaces
PUT /v1/spaces/{spaceID}/extension-bundle
PUT /v1/spaces/{spaceID}/notes/{noteID}/content
```

## Implementation commits

### misty-server

- `d41aa555` chore: remove host scripts targeting deleted contract tests
- `60bcb2bb` refactor: retire unused owner sync endpoints and bot schedule copies
- `d3ef8138` refactor: remove task execution tracking API
- `e812ed24` refactor: remove unused push linking and VAPID discovery routes
- `9452f2c9` refactor: remove mutual Space listing
- `e04186e6` refactor: drop personal item favorites and visit state
- `a73c6489` chore: remove obsolete workflow IP test helper
- `45ca0abb` refactor: retire boost APIs while preserving Space level enforcement
- `ef0d2c68` test: remove obsolete execution summary assertions
- `7ad72acf` refactor: remove Space add-ons and integration access to rooms
- `ffaf41aa` refactor: remove rate policies and read-only exceptions for retired routes
- `098ed775` refactor: retire Journal routes except the agent note reader
- `67e80d90` refactor: prune unreachable helpers and empty note membership hook
- `bd9367a9` refactor: remove unreachable relay sender from direct push service
- `4c8b2b0a` refactor: retire note uploads and seed legacy assets for retention tests
- `e956db8d` refactor: replace Journal mutations with legacy note test fixtures
- `21aa8418` refactor: remove unused per-thread push activity deletion

### misty-cli

- `85e41e3a` refactor: remove desktop app catalog sync
- `1a48e2fc` refactor: retire standalone SDK repository hooks
- `dbaa0a19` chore: drop check for removed background host fixtures

### misty-cloud

- `02ec774` chore: retire public artifact deployment
- `f795444` refactor: retire unused VM lookup and heartbeat endpoints
- `1070d77` refactor: prune unused metrics configuration helpers
