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
Compose stack, published through a Cloudflare Tunnel. No AI runs here: agents and their engines run on each
person's computer. The one exception is Core, a relay for hosted models: with `OPENROUTER_API_KEY` and
`ELEVENLABS_API_KEY` in the optional `core.env`, signed-in people reach OpenRouter and ElevenLabs through the server's
keys, metered per account. Without them Core answers that it is unavailable; the server holds no other model keys.

## Run your own

You need a Linux or macOS machine with Docker (Compose 2.26 or later), a domain on Cloudflare and a Google
Cloud account. Every setting is required, and the stack reads them itself: a `settings` service mounts `~/.misty`
read-only, checks everything and tells each service only what it needs. What Misty decides goes in the `[server]`
section of `~/.misty/misty.conf` (`MISTY_URL`, `MISTY_OWNER_EMAIL`, `MISTY_EMAIL` and `MISTY_MIN_APP_VERSION`).
Everything about a provider goes in its file in the root's `.env/server`: `oauth.env` (the Google client's ID and
secret), `cloudflare.env`, `database.env` (`DB_NAME`, `DB_USER`, `DB_MIGRATION_USER`), `mailjet.env` while
`MISTY_EMAIL` is on, and optionally `core.env` (`OPENROUTER_API_KEY`, `ELEVENLABS_API_KEY`). Anyone who can reach the server's address can sign up. A setup container generates the server's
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

## Develop

You need Go (the version in `go.mod`) and Docker.

```sh
make build       # compile every package
make test-unit   # Go tests; database tests need PostgreSQL on 127.0.0.1:5435
make help        # every other target
```

## License

[AGPL-3.0-or-later](LICENSE). Report security issues as [SECURITY.md](SECURITY.md) describes.
