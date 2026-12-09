<div align="center">

# OurClaude

> Built on an idea by [pix](https://github.com/pix) who made the initial POC — thanks for the spark.

**From each account according to its quota, to each user according to their needs.**

<img src=".github/image.jpg" alt="OurClaude" width="100%">

*A multi-account Anthropic proxy. Pool your Claude accounts, share the capacity, let everyone work.*

[![Go](https://img.shields.io/badge/Go-1.25+-00ADD8?style=flat-square&logo=go)](https://go.dev)
[![React](https://img.shields.io/badge/React-18-61DAFB?style=flat-square&logo=react)](https://react.dev)
[![Docker](https://img.shields.io/badge/Docker-ready-2496ED?style=flat-square&logo=docker)](https://docker.com)
[![License](https://img.shields.io/badge/License-CC%20BY--NC%204.0-lightgrey?style=flat-square)](LICENSE)

</div>

---

## Credits

OurClaude is a full rewrite and expansion of an original proof-of-concept by [**pix**](https://github.com/pix), who had the idea first and built the initial working prototype.

---

## The Problem

Anthropic's rate limits are per account. Claude Pro gives you ~50 messages per 5 hours. Claude Max gives you more, but it's still capped — and it's expensive.

If you're a team of developers all using Claude through Claude Code, you burn through those limits fast. Each person needs their own account, their own subscription, and manages their own credentials. There's no sharing, no visibility, no control.

**OurClaude fixes that.**

You pool multiple Claude accounts together behind a single proxy. Your team connects through one URL with individual tokens — they get Claude Code working as usual, completely unaware of what's happening underneath. The proxy rotates across accounts automatically, refreshes OAuth tokens, enforces per-user quotas, and gives you a full admin dashboard to see who's using what.

The result: more capacity, shared across the team, at a fraction of the cost of giving everyone a Max subscription.

---

## What Is It?

You have multiple Claude accounts. Your team needs Claude. Anthropic has rate limits.

OurClaude sits between your users and Anthropic: it pools all your Claude OAuth accounts, rotates them transparently under load, refreshes tokens automatically, and exposes a single endpoint that's a drop-in replacement for the Anthropic API — no code changes needed.

When all OAuth accounts are exhausted, it automatically falls back to Anthropic API keys if configured.

```
┌─────────────────────────────────────────────────────────────┐
│                         Your team                           │
│   Alice          Bob           Carol          Dave          │
└──────┬───────────┬─────────────┬──────────────┬────────────┘
       │           │             │              │
       └───────────┴──────┬──────┴──────────────┘
                          │  sk-proxy-*
                    ┌─────▼──────┐
                    │  OurClaude │  :3000 (admin + proxy)
                    │            │
                    └─────┬──────┘
          ┌───────────────┼───────────────┐
          │               │               │
    ┌─────▼─────┐   ┌─────▼─────┐   ┌────▼──────┐
    │ Account A │   │ Account B │   │ API Key   │
    │  (active) │   │ (active)  │   │(fallback) │
    └───────────┘   └───────────┘   └───────────┘
          │               │               │
          └───────────────┴───────────────┘
                          │
                          ▼
                  api.anthropic.com
```

---

## Features

### Account Management
- **OAuth Account Pooling** — Round-robin across multiple Claude OAuth accounts per pool
- **API Key Fallback** — Automatic failover to Anthropic API keys when OAuth accounts are exhausted
- **Multi-Pool Architecture** — Accounts can belong to multiple pools simultaneously
- **Auto Token Refresh** — OAuth tokens refreshed automatically with per-account mutex (no race conditions)
- **Health Checks** — Periodic account health verification with automatic error marking
- **Subscription Levels** — Show the imported plan tier, or set it for existing accounts in Accounts → Edit. The quota view labels Ultra accounts without a reported five-hour window as having no 5h limit.

### User Management
- **Team-Based Quotas** — Organize users into teams with shared budgets
- **Per-User Quotas** — Daily/monthly token limits and USD budget caps
- **Model Access Control** — Restrict which models each pool or user can access
- **IP Whitelisting** — Restrict access by IP/CIDR range per user
- **Rate Limiting** — Per-user RPM limits (in-memory or Redis-backed)

### Admin Dashboard
- **Real-Time Stats** — SSE-powered live dashboard with instant updates
- **Cost Analytics** — Per-model cost estimation, spending forecast, cache savings
- **Activity Heatmap** — 7x24 grid showing usage patterns
- **Session Analytics** — Track user sessions with duration and message counts
- **Latency Monitoring** — P50/P95/P99 latency by model
- **Conversation Logs** — Full request/response logging with per-user export

Web admin sessions last seven days by default. Each authenticated request renews the session and cookie for another seven days; an open dashboard checks in every 15 minutes. Logging out or revoking a session invalidates its renewed cookies. Set `JWT_EXPIRY_HOURS` to change the lifetime.

Admins can enable or disable prompt logging in Settings and set a total content limit in MB. A limit of `0` keeps all conversation logs. When a positive limit is reached, the oldest conversations are deleted. Usage logs are unaffected. SQLite may retain freed pages until the database is vacuumed, so the file on disk can remain larger than the configured content limit.

Conversation capture can be switched on or off immediately in Settings. Turning it off stops saving new prompt and response content; existing conversations and request usage logs remain. The Logs page shows whether capture is active and only offers a conversation viewer for requests with stored content. The viewer displays supported image attachments and hides empty messages.

### Security
- **Multi-Admin** — Multiple admin accounts with super_admin/viewer roles
- **TOTP 2FA** — Time-based one-time passwords for admin login
- **CSRF Protection** — Token-based CSRF validation on all mutations
- **Encrypted Storage** — OAuth tokens encrypted at rest (AES-GCM)
- **Graceful Shutdown** — Clean connection draining on SIGTERM

### Proxy Features
- **System Prompt Injection** — Admin-configurable prompt prepended to all requests
- **Prompt Cache Injection** — Automatic `cache_control` on long system prompts
- **Response Caching** — Hash-based dedup for identical non-streaming requests
- **Request Deduplication** — `Idempotency-Key` header support
- **Model Aliasing** — Remap model names transparently
- **Webhook Notifications** — Slack/Discord alerts with retry (account exhaustion, quota warnings)
- **Scheduled Pool Resets** — Optional one-time reset of exhausted accounts at a chosen date and time, with a webhook reminder five hours before

To schedule a pool reset, open the pool details and choose a local date and time under **Scheduled reset**. The schedule is saved in the database and can be changed or cancelled. The reset runs within one minute of the chosen time, including after a server restart. Add a Slack, Discord, or HTTP webhook subscribed to `pool.reset.reminder` to receive the five-hour reminder. If the chosen time is less than five hours away, the reminder is sent on the next scheduler check while the reset is still pending.

### Developer Experience
- **CLI Tool (`ourclaude`)** — Login, status dashboard, credential sync, offline fallback
- **Auto-Install Script** — `curl | sh` with embedded credentials
- **MCP Server Distribution** — Central MCP config pushed to clients
- **Swagger API Docs** — Auto-generated from routes at `/docs`
- **Runtime Settings** — Edit system prompt, cache TTL, rate limits without restart

---

## Quick Start

### Docker (recommended)

```bash
cp .env.example .env
# Edit .env: set JWT_SECRET and ADMIN_PASSWORD
docker compose up -d
```

Open `http://localhost:3000` — login with your admin credentials.

### From Source

```bash
# Backend
cd src/backend && go build -o ../../ourclaude-server ./cmd/server/

# Frontend
cd src/frontend && npm ci && npm run build

# Run
./ourclaude-server
```

---

## CLI Installation

### Automatic (recommended)

Generate a setup link from the admin panel, then:

```bash
curl -sSL https://your-server/api/install/TOKEN | sudo bash
```

### Manual

```bash
wget https://your-server/dl/TOKEN -O ourclaude
chmod +x ourclaude
sudo mv ourclaude /usr/local/bin/
ourclaude login https://your-server sk-proxy-xxxxx
```

### Mythos models

In **Accounts → Edit**, enable Mythos 5.1 or 5.2 only for accounts confirmed to have access. Mythos requests are routed only to accounts enabled for the requested version. A request fails with a clear error when no eligible account is linked to the user's pools.

Run `ourclaude update` after the server is upgraded, then start a new session. On recent Claude Code versions, `ourclaude` enables gateway model discovery so `/model` lists each Mythos version available through the user's pools. You can also launch a version directly with `ourclaude mythos 5.1` or `ourclaude mythos 5.2`. The model catalog alone does not prove an account can generate with a model; verify access before enabling it.

### RTK (Recommended)

[RTK (Rust Token Killer)](https://github.com/rtk-ai/rtk) is a token optimizer that reduces Claude Code token usage by **60-90%** by filtering unnecessary context from CLI tool outputs. It's **included by default** in the automatic install script.

To install manually:

```bash
curl -fsSL https://raw.githubusercontent.com/rtk-ai/rtk/refs/heads/master/install.sh | bash
rtk init --global
```

After install, RTK hooks into Claude Code transparently. Run `rtk gain` to see savings.

---

## Configuration

All settings can be configured via environment variables. Runtime-editable settings can also be changed from the admin UI (Settings page).

### Required

| Variable | Description |
|----------|-------------|
| `JWT_SECRET` | Secret for JWT session tokens |
| `ADMIN_PASSWORD` | Initial admin password |

### Optional

| Variable | Default | Description |
|----------|---------|-------------|
| `WEB_PORT` | 3000 | Web server port |
| `ANTHROPIC_URL` | https://api.anthropic.com | Upstream API URL |
| `DB_TYPE` | sqlite | Database type (`sqlite`, `postgres`, or `mysql`) |
| `DB_PATH` | /data/claude-proxy.db | SQLite file path |
| `POSTGRES_DSN` | | PostgreSQL connection string when `DB_TYPE=postgres` |
| `MYSQL_DSN` | | Go MySQL DSN when `DB_TYPE=mysql` |
| `CORS_ORIGINS` | * | Allowed CORS origins |
| `REDIS_URL` | | Redis URL for distributed rate limiting |
| `POOL_RESET_INTERVAL_MINUTES` | 0 | Auto-reset exhausted accounts interval |
| `HEALTH_CHECK_INTERVAL_MINUTES` | 0 | Account health check interval |
| `SYSTEM_PROMPT_INJECT` | | System prompt prepended to all requests |
| `PROMPT_CACHE_INJECT` | true | Auto-inject cache_control markers |
| `RESPONSE_CACHE_TTL_SECONDS` | 0 | Response cache TTL (0=disabled) |
| `USER_MAX_RPM` | 0 | Default rate limit per user (0=unlimited) |

---

## Migrating an existing SQLite instance to MySQL

The migration is an offline cutover: stop OurClaude first so the SQLite file
cannot change while it is copied. The utility opens SQLite read-only, refuses a
non-empty MySQL destination, copies all tables in one MySQL transaction while
preserving primary keys, and verifies every table's row count before commit.
Legacy timestamps older than MySQL's minimum `DATETIME` (year 1000), including
SQLite zero times, are converted to `1000-01-01` and reported by the utility.
Optional references to deleted users are cleared, while orphaned join-table or
cached-quota rows are skipped and reported; their parent records no longer
exist, so those rows have no application-visible meaning.

Keep `JWT_SECRET` and `ENCRYPTION_KEY` unchanged during the database migration;
changing the encryption key would make stored OAuth credentials unreadable.

For the Compose-managed MySQL 8.4 service, add these values to `.env` (use
independent random passwords and escape the password as required by the Go
MySQL DSN format):

```dotenv
MYSQL_PASSWORD=replace-with-a-random-password
MYSQL_ROOT_PASSWORD=replace-with-another-random-password
MYSQL_DSN=ourclaude:replace-with-a-random-password@tcp(mysql:3306)/ourclaude?charset=utf8mb4&parseTime=true&loc=UTC
```

Then perform the cutover from the repository directory:

```bash
# 1. Stop application writes and back up the complete SQLite data directory
#    (this also captures any SQLite WAL/SHM sidecar files).
docker compose stop claude-proxy
cp -a data "data.sqlite-backup-$(date +%Y%m%d-%H%M%S)"

# 2. Start only MySQL and wait for its health check.
docker compose -f docker-compose.yml -f docker-compose.mysql.yml up -d mysql

# 3. Build the image containing the migration utility, then copy and verify.
docker compose -f docker-compose.yml -f docker-compose.mysql.yml build claude-proxy
docker compose -f docker-compose.yml -f docker-compose.mysql.yml run --rm --no-deps \
  --entrypoint ourclaude-migrate claude-proxy \
  --sqlite /data/claude-proxy.db

# 4. Only after the command reports success, start OurClaude on MySQL.
docker compose -f docker-compose.yml -f docker-compose.mysql.yml up -d claude-proxy
docker compose -f docker-compose.yml -f docker-compose.mysql.yml ps
docker compose -f docker-compose.yml -f docker-compose.mysql.yml logs --tail=100 claude-proxy
```

Do not rerun the migration against a populated destination. To retry after a
successful migration, create a fresh empty MySQL database; the utility refuses
to merge with existing data. Keep the SQLite backup until application checks
and a MySQL backup have both completed. Rollback consists of stopping the app
and starting it again with the original Compose file and SQLite database.

For an externally managed MySQL server, omit `docker-compose.mysql.yml`, create
an empty `utf8mb4` database, run `ourclaude-migrate` with its DSN, then set
`DB_TYPE=mysql` and `MYSQL_DSN` for the application.

---

## API Documentation

Interactive Swagger UI available at `/docs` when the server is running. The spec is auto-generated from routes — every endpoint is documented.

---

## License

This work is licensed under [Creative Commons Attribution-NonCommercial 4.0 International (CC BY-NC 4.0)](https://creativecommons.org/licenses/by-nc/4.0/).

You are free to share and adapt this work for non-commercial purposes, with appropriate credit.
## Serving locally compiled CLI binaries

The download and installer endpoints read CLI binaries from the directory set by
`DIST_DIR`, which is `/usr/local/share/cl` in the Docker Compose deployment.
To serve binaries compiled on the host, build them and bind-mount `dist/` into
the container:

```bash
make ourclaude-all
```

```yaml
services:
  claude-proxy:
    volumes:
      - ./dist:/usr/local/share/cl:ro
```

Recreate the service and verify that the files are visible:

```bash
docker compose up -d --force-recreate
docker compose exec claude-proxy ls -lh /usr/local/share/cl
```

The directory must contain these exact filenames:

```text
ourclaude-linux-amd64
ourclaude-linux-arm64
ourclaude-darwin-amd64
ourclaude-darwin-arm64
ourclaude-windows-amd64.exe
```

The `/dl/{token}` routes and generated install scripts will then serve the
mounted binaries automatically; no reverse-proxy change is required.
