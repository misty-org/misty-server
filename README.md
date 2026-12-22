<p align="center">
  <img src=".github/logo.png" alt="" width="128" />
</p>

<h1 align="center">misty-server</h1>

<p align="center">
  <a href="https://mistysys.com">Website</a> ·
  <a href="https://mistysys.com/docs/self-hosting/set-up-a-server">Docs</a> ·
  <a href="https://discord.gg/B5WgSw6uX">Discord</a> ·
  <a href="https://github.com/misty-org/misty">Misty app</a>
</p>

The server behind [Misty](https://github.com/misty-org/misty): accounts, Spaces and their chat, projects and
files, live co-editing rooms, and calls through LiveKit. It's written in Go on PostgreSQL and runs as one Docker
Compose stack, published through a Cloudflare Tunnel. Execution stays on authorized hosts. The server holds no model keys of its own.
See the [Misty architecture decision](https://github.com/misty-org/misty/blob/main/docs/architecture.md)
for the target storage and execution boundaries. A Space may store its own ElevenLabs key for
voice, encrypted, which the server uses only to mint single-use tokens.

## Run your own

You need a Linux or macOS machine with Docker (Compose 2.26 or later), a domain on Cloudflare and a Google
Cloud account. Every setting is required, and the stack reads them itself: a `settings` service mounts `~/.misty`
read-only, checks everything and tells each service only what it needs. What Misty decides goes in the `[server]`
section of `~/.misty/misty.conf` (`MISTY_URL`, `MISTY_OWNER_EMAIL`, `MISTY_EMAIL` and `MISTY_MIN_APP_VERSION`).
Everything about a provider goes in its file in the root's `.env/server`: `oauth.env` (the Google client's ID and
secret), `cloudflare.env`, `database.env` (`DB_NAME`, `DB_USER`, `DB_MIGRATION_USER`), `mailjet.env` while
`MISTY_EMAIL` is on. Anyone who can reach the server's address can sign up. A setup container generates the server's
secret and provisions the tunnel, DNS and R2 buckets on first start.

```sh
git clone https://github.com/misty-org/misty-server.git && cd misty-server
MISTY_API_IMAGE=ghcr.io/misty-org/misty-server-api:<commit> MISTY_TOOLS_IMAGE=ghcr.io/misty-org/misty-server-tools:<commit> docker compose up -d
```

LiveKit carries calls on fixed ports. In the VPS provider's firewall (Docker-published ports bypass ufw), open SSH
and LiveKit's TCP 7881 and UDP 7882 and 3478.

[Set up a server](https://mistysys.com/docs/self-hosting/set-up-a-server) walks through every value. The docs
also cover [updates and backups](https://mistysys.com/docs/self-hosting/updates-and-backups) and
[advanced options](https://mistysys.com/docs/self-hosting/advanced).

### Deploying local queue steering

Apply [migration 20281010000000](internal/platform/db/migrations/20281010000000_queue_local_steering.sql)
before starting the updated API. An explicit local device pin can steer only the active private
reply that the same desktop owned when it queued the prompt. Earlier pins keep normal queue behavior.
Confirming a steer saves the prompt as a private comment before the desktop asks its local CLI.
If delivery is uncertain, check the queue and comments before resending.

### Deploying workflow timeouts

Use matching tools and API images. Apply [migration 20281009000000](internal/platform/db/migrations/20281009000000_workflow_timeouts.sql)
before starting the updated API. For a rolling deployment, hold new timed submissions until every older API
replica has drained. An older replica rejects the new request fields but cannot enforce a deadline when
approving or claiming a step created on a newer replica.

The final step in each private workflow branch can request a timeout from 1,000 to 86,400,000 milliseconds.
Execution stays on the owner's selected computer. An older host leaves a timed step queued. Update that
host and reconnect it to pick up the step. The timer starts when the local agent runs, excluding time spent
waiting for approval or a host.

Before rolling back the API or schema, pause new timed submissions. Finish or cancel pending timed approvals,
let queued steps finish or have their owner withdraw them, and wait for active turns to finish. The down
migration refuses to remove the queue marker while timed entries or approvals remain. Keep the updated
API running until those have been resolved.

## Develop

You need Go (the version in `go.mod`) and Docker.

```sh
make build       # compile every package
make test-unit   # Go tests; database tests need PostgreSQL on 127.0.0.1:5435
make help        # every other target
```

## License

[AGPL-3.0-or-later](LICENSE). Report security issues as [SECURITY.md](SECURITY.md) describes.
