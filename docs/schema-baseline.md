# Fresh database baseline

The baseline is for empty databases. It has no upgrade or destructive rollback path. The old chain at `a577f2df` contained 296 migrations. The new chain starts at `20281031000000`.

## Comparison

Goose applied each chain to its own empty PostgreSQL 16 database. A third copy of the old database received the intentional removals and constraint changes. The comparison used `pg_dump -sO -T goose_db_version` and grouped objects by name and type. The resulting schema has 94 tables and 772 columns, down from 142 and 1,315. The counts exclude Goose bookkeeping and include the old unlogged relay.

All application tables were empty on both sides except for one installation row. Both produced a fresh server ID with the `srv_` prefix and 32 hexadecimal digits. Excluding the version-zero row, Goose recorded 296 applied migrations in the old database and one in the new database. New Spaces get their default role from Go. The old final schema already had an empty permission array default.

PostgreSQL flattened redundant parentheses in the artifact filename check and account deletion notification condition when restoring SQL. After applying the conversation projection change below and round-tripping the expected schema through PostgreSQL, the two dumps matched byte for byte after excluding the random dump guard lines.

## Removed tables

Each row groups tables by the retired behavior they served. Checks covered SQL literals, assembled queries, account purge lists, triggers, policies, and client references. Purge-only entries went away with their tables. The old library export blob guard had no remaining producer.

- Journal, item state, add-ons and integration tokens — `space_extension_bundles`, `space_integrations`, `space_note_assets`, `space_note_links`, `space_notes`, `space_personal_item_state`
- Old owner run and delegation APIs — `owner_bot_delegations`, `owner_run_events`, `owner_run_requests`
- Retired workflows, schedules, task executions and webhook delivery — `owner_workflow_runs`, `owner_workflows`, `space_schedule_attempts`, `space_schedules`, `space_task_executions`, `space_webhooks`, `space_workflow_runs`, `webhook_receipts`
- Shared agents, chat hosting, Core and voice agents — `agent_realtime_relay`, `project_agent_messages`, `space_agent_environments`, `space_agent_messages`, `space_agent_pins`, `space_agent_requests`, `space_agents`, `space_channel_hosts`, `space_core_memories`, `space_core_messages`, `space_orchestrators`, `space_voice_usage`, `voice_agent_consents`, `voice_agent_rosters`
- Outside OAuth and guest browser sessions — `guest_browser_sessions`, `oauth_auth_codes`, `oauth_clients`, `oauth_connections`, `oauth_refresh_tokens`
- Global messages, public artifacts and personal library — `global_attachments`, `global_reactions`, `personal_artifact_versions`, `personal_artifacts`, `personal_library_grants`, `published_artifacts`
- Retired copy, export and recovery records without writers — `library_copy_operations`, `library_exports`, `library_recovery_tombstones`
- Obsolete account steps, verification tokens and instance identity — `account_deletion_steps`, `email_verification_tokens`, `misty_instance`

## Removed columns on surviving tables

The workspace roster is gone. Session and thread checks still read the three workspace identifiers. Retired agent, social, guest, integration and Journal columns have no remaining writers. Library job counts still use job kind and state. Unused queue scheduling, discovery metadata and timestamps had no remaining consumer. The audit retained timestamps selected by shared role and task-label SQL fragments.

| Table | Removed columns |
|---|---|
| `abuse_blocks` | `created_at` |
| `account_controls` | `integrations_per_space` |
| `account_sign_in_keys` | `first_seen_at` |
| `cloud_connections` | `last_error_code`, `status` |
| `collab_rooms` | `created_at` |
| `device_presence` | `ready_engines` |
| `invite_codes` | `created_at` |
| `library_derivatives` | `created_at`, `metadata`, `updated_at` |
| `library_files` | `intrinsic_capture_at`, `intrinsic_location` |
| `library_processing_jobs` | `attempt_count`, `available_at`, `created_at`, `error_code`, `lease_expires_at`, `lease_owner`, `lease_token`, `max_attempts`, `payload`, `priority`, `updated_at` |
| `licenses` | `created_at`, `updated_at` |
| `owner_storage_usage` | `over_quota_since` |
| `owner_workspaces` | `archived_at`, `created_at`, `device_id`, `metadata_json`, `name`, `revision`, `updated_at` |
| `realtime_tickets` | `created_at` |
| `security_domains` | `created_at`, `policy` |
| `server_installation_state` | `created_at` |
| `space_artifact_versions` | `saved_by_agent_id`, `saved_by_thread_id` |
| `space_artifacts` | `agent_id`, `thread_id` |
| `space_boosts` | `created_at`, `updated_at` |
| `space_conversations` | `agent_id`, `agent_removed_at`, `archived_at`, `default_device_id`, `default_device_user_id`, `is_orchestrator`, `repository_default_branch`, `repository_url` |
| `space_creation_requests` | `created_at` |
| `space_item_aliases` | `created_at`, `updated_at`, `version` |
| `space_library_audit_events` | `actor_kind` |
| `space_library_uploads` | `note_id` |
| `space_messages` | `agent_author`, `sender_agent_id`, `sender_kind`, `social_delivery_state`, `social_direction`, `social_external_conversation_id`, `social_external_id` |
| `space_project_columns` | `created_at` |
| `space_project_fields` | `created_at` |
| `space_provider_credentials` | `created_at`, `last_refreshed_at` |
| `space_task_activity` | `actor_agent_id` |
| `space_task_comments` | `author_agent_id` |
| `space_task_links` | `created_by_agent_id` |
| `space_task_relations` | `created_by_agent_id` |
| `space_task_templates` | `created_at` |
| `space_tasks` | `agent_thread_id`, `assignee_agent_id`, `created_by_agent_id` |
| `spaces` | `guest_links_enabled` |

## Constraints, functions and dependent objects

- Conversation checks allow text and voice for Spaces and require text for direct and group messages. The single-agent audience, repository and device checks are gone. The membership departure trigger no longer cleans up single-agent channels. The read function selects just the Space and audience it uses.
- Upload and storage checks no longer accept note attachments, note assets, Journal content or agent threads. The note foreign key, purpose pairing check and index disappeared with the upload column. Agent references and their checks disappeared from messages, tasks, conversations and artifacts.
- Removing the tables and columns removed their inline checks and defaults, 96 foreign keys, 61 separate key constraints, 39 policies, 38 row security entries, one comment, two sequence ownership entries and two sequence defaults. The three removed sequences belonged to project messages, shared agent messages and obsolete smart library results. No surviving table lost row security.
- Of 74 removed indexes, those on retired tables disappeared with their tables. On surviving tables, the removed indexes covered retired fields, library discovery, job claiming and single-agent ownership. One duplicate membership index had exactly the same keys as `space_conversation_members_user_idx`.
- Eight triggers disappeared with their tables. Three more sent notifications to the retired library AI queue. The ten functions below implemented retired agent, item visibility and audience rules or notifications with no remaining callers.

`misty_agent_initial_private_viewer`, `misty_agent_result_origin`, `misty_can_access_space_audience`, `misty_item_default_visibility`, `misty_item_visibility_guard`, `misty_notify_account_change`, `misty_notify_library_worker`, `misty_release_agent_thread_storage`, `misty_retire_agent_requests`, `misty_space_is_solo`.

## Retained dependencies

- `owner_workspaces.id`, `server_id` and `owner_user_id` support thread and session ownership checks. The immutable owner trigger remains. No creation endpoint was added.
- `space_boosts` still feeds Space limits. Owner storage totals are maintained by triggers. Legal holds and derivatives protect live blobs from deletion.
- Account export and deletion still use cloud connection and provider credential records. Audit records, credential fields, and indexes that may serve foreign keys or query plans remain where use could not be ruled out.
- Collaboration history still uses Space history limits. Canvas and Tasks require no Journal storage.

## Verification record

Both worktrees passed `go build ./...` and `go vet ./...` with exit code 0 and no output. The server passed `.misty/bin/goose -dir internal/platform/db/migrations validate`. All database tests used disposable PostgreSQL 16 instances. The following commands assume the runner's isolated database variables. Do not run them against development data.

### Server

The worktree's pre-commit hook selected every package because the staged changes included migrations. The CLI uses the same isolated runner as `misty server test --isolated`, with separate database clones, `-race -tags misty_fast_tests -p 1 -timeout 30m -count=1` and sharded Postgres tests. The full run ended with two failing packages. The portrait fixture had omitted the initial slots, and the architecture walk scanned a temporary baseline checkout. After the fixture fix and removal of that checkout, both complete packages passed on a fresh clone of the new database.

The baseline tests passed with the old role timestamp, the old conversation projection and the old portrait fixture. The architecture check passed on a clean baseline and reproduced the failure with a nested source copy. The focused runs below include the corrected results.

```text
UPDATE_ROUTE_GOLDEN=1 go test ./test/contract/http/app/
ok  	github.com/misty-org/misty-server/test/contract/http/app	21.362s
```

```text
go test -p 1 ./internal/app ./internal/platform/httpapi ./test/contract/http/{spacechat,storage,api} ./test/contract/postgres -run 'Search|ReplayStops|AccountExport|PortableExport|ObjectReconciliation|OperatorExport|Retention|EverySpaceRoute|EveryWritingSpace'
ok  	github.com/misty-org/misty-server/internal/app	0.442s
ok  	github.com/misty-org/misty-server/internal/platform/httpapi	1.895s
ok  	github.com/misty-org/misty-server/test/contract/http/spacechat	3.381s
ok  	github.com/misty-org/misty-server/test/contract/http/storage	1.877s
ok  	github.com/misty-org/misty-server/test/contract/http/api	1.895s
ok  	github.com/misty-org/misty-server/test/contract/postgres	6.388s
```

```text
go test ./internal/spaces
ok  	github.com/misty-org/misty-server/internal/spaces	0.232s
```

```text
go test -p 1 ./test/contract/postgres -run 'SchemaVersion|LatestMigrationVersion|AdminDeletingABigSpace|AccountPurge|ClosedAccount|Storage|RLS|EveryoneRole|SearchAcross|SpaceLevel|PendingLibrary|TaskLabel|TablesHaveRowLevel|CanReadSpaceConversation'
ok  	github.com/misty-org/misty-server/test/contract/postgres	11.743s
```

```text
go test -p 1 ./test/contract/postgres -run 'Blob|Retire|Reconciliation|ClosedAccount'
ok  	github.com/misty-org/misty-server/test/contract/postgres	3.622s
```

```text
go test -race -tags misty_fast_tests -p 1 -timeout 30m -count=1 ./test/contract/postgres -run 'SpacePortraitSlotsLegacyOverflow|AdminDeletingABigSpace'
ok  	github.com/misty-org/misty-server/test/contract/postgres	2.044s
```

```text
GOMAXPROCS=2 go test -race -tags misty_fast_tests -p 1 -timeout 30m -count=1 ./test/contract/architecture ./test/contract/postgres
ok  	github.com/misty-org/misty-server/test/contract/architecture	8.580s
ok  	github.com/misty-org/misty-server/test/contract/postgres	56.020s
```

### Cloud

The three packages that gate integration tests on `MISTY_BILLING_PAYMENTS_TEST_DSN` also ran uncached with that variable set to a dedicated disposable database. Its store migration test recorded all 28 remaining billing migrations and the VM table was absent.

```text
go test ./...
ok  	github.com/misty-org/misty-cloud/cmd/misty-cloud	0.973s
ok  	github.com/misty-org/misty-cloud/cmd/misty-metrics	0.351s
ok  	github.com/misty-org/misty-cloud/internal/accountapi	0.545s
ok  	github.com/misty-org/misty-cloud/internal/metrics	9.219s
ok  	github.com/misty-org/misty-cloud/internal/payments	1.448s
ok  	github.com/misty-org/misty-cloud/internal/store	(cached)
```

```text
go test -count=1 -p 1 ./internal/store ./internal/payments ./cmd/misty-cloud
ok  	github.com/misty-org/misty-cloud/internal/store	0.705s
ok  	github.com/misty-org/misty-cloud/internal/payments	1.716s
ok  	github.com/misty-org/misty-cloud/cmd/misty-cloud	0.694s
```
