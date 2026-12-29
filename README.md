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
Compose stack, published through a Cloudflare Tunnel. It runs no agents: those run on their owner's computer, and the
server holds no model keys.

## Run your own

You need a Linux or macOS machine with Docker (Compose 2.26 or later) and a domain on Cloudflare. The stack reads
its settings itself: a `settings` service mounts `~/.misty` read-only, checks everything and tells each service only
what it needs. What Misty decides goes in the `[server]` section of `~/.misty/misty.conf`: `MISTY_URL`, `MISTY_EMAIL`,
`MISTY_MIN_APP_VERSION`, and `MISTY_OWNER_EMAIL`, which you can leave out to claim the server with a one-time code.
Everything about a provider goes in its file in the root's `.env/server`: `cloudflare.env`, `database.env` (`DB_NAME`,
`DB_USER`, `DB_MIGRATION_USER`) and `mailjet.env` while `MISTY_EMAIL` is on. Two files are optional: `oauth.env` (the
Google client's ID and secret) for signing in with Google, and `apns.env` for notifications on phones. Anyone who can
reach the server's address can sign up. A setup container generates the server's secret on the first start, and
provisions the tunnel, DNS and R2 buckets on every start.

```sh
git clone https://github.com/misty-org/misty-server.git && cd misty-server
MISTY_API_IMAGE=ghcr.io/misty-org/misty-server-api:<commit> MISTY_TOOLS_IMAGE=ghcr.io/misty-org/misty-server-tools:<commit> docker compose up -d
```

LiveKit carries calls on fixed ports. In the VPS provider's firewall (Docker-published ports bypass ufw), open SSH
and LiveKit's TCP 7881 and UDP 7882 and 3478.

[Set up a server](https://mistysys.com/docs/self-hosting/set-up-a-server) walks through every value. The docs
also cover [updates and backups](https://mistysys.com/docs/self-hosting/updates-and-backups) and
[advanced options](https://mistysys.com/docs/self-hosting/advanced).

## Requests to a person's computers

`POST /v1/me/computers/{deviceID}/requests` asks one of the person's computers for something and waits for its answer, up
to 60 seconds. It works on any server process, and the server stores neither the request nor the answer. Work in
workspaces and projects needs two-factor sign-in. The code `timeout` means that the computer may have done it all the same.

A proxy in front must not cut a request off sooner than that.

## Develop

You need Go (the version in `go.mod`) and Docker.

```sh
make build       # compile every package
make test-unit   # Go tests; database tests need PostgreSQL, set with TEST_DB_HOST, TEST_DB_PORT, TEST_DB_USER, TEST_DB_PASSWORD and TEST_DB_NAME
make help        # every other target
```

## License

[AGPL-3.0-or-later](LICENSE). Report security issues as [SECURITY.md](SECURITY.md) describes.
