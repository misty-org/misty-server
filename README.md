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
Compose stack, published through a Cloudflare Tunnel. No AI runs here: agents and every model call run on each
person's computer, so the server holds no model or search keys.

## Run your own

You need a Linux or macOS machine with Docker, a domain on Cloudflare and a Google Cloud account. Write three env
files, then start the stack. A setup container generates the server's secret and provisions the tunnel, DNS and R2
buckets on first start.

```sh
git clone https://github.com/misty-org/misty-server.git && cd misty-server
export MISTY_ENV_DIR=~/.misty/rel/1.0.0/.env/server   # holds misty.env, cloudflare.env, google.env
docker compose up -d --build
```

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
