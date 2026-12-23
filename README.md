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

## Files between a person's devices

The server passes files from one of a person's devices to another and stores none of it.

- `POST /v1/me/computers/{deviceID}/requests` asks one computer for something and waits for its answer, up to 60
  seconds. It works on any server process. Everything in Files needs two-factor sign-in. The code `timeout` means that
  the computer may have done it all the same.
- `POST /v1/me/files/transfers` opens a transfer. One device sends parts of up to 8 MiB with
  `PUT /v1/me/files/transfers/{id}/parts/{n}` while the other reads them with `GET` on the same address. `DELETE
  /v1/me/files/transfers/{id}` stops it.

**Both ends of a transfer must reach the same server process.** A part goes straight from one request into the other,
in memory. On another process the answer is `404 unknown_transfer`. The Compose stack runs one API process, so this
holds there. If you run more, send each transfer's address to one of them.

The reader leads: it asks for parts in order, one at a time, and asking for a part says the one before it arrived. So
the sender's request for a part ends when the reader asks for the next one. **A reader that has the last part ends the
transfer** with `DELETE`. That tells the sender it arrived, and the sender gets `204`. Until then the reader can ask for
the last part again. If the reader never ends the transfer, the sender gets `408 waiting`.

After `408 waiting` or `409 retry`, a device sends or asks for the same part again. `408 too_slow` means the part was
still moving when its time was up, so the sender should send that part again with fewer bytes. A part has 90 seconds,
so 8 MiB needs about 100 KB a second.

No request takes longer than about 100 seconds. A proxy in front must not collect whole requests or answers before it
passes them on, or cut them off sooner than that.

A person can have 16 transfers open, counting those whose reader hasn't ended them yet. One that nobody touches for 10
minutes ends, and so do all of them when the server restarts.

## Develop

You need Go (the version in `go.mod`) and Docker.

```sh
make build       # compile every package
make test-unit   # Go tests; database tests need PostgreSQL, set with TEST_DB_HOST, TEST_DB_PORT, TEST_DB_USER, TEST_DB_PASSWORD and TEST_DB_NAME
make help        # every other target
```

## License

[AGPL-3.0-or-later](LICENSE). Report security issues as [SECURITY.md](SECURITY.md) describes.
