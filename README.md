<p align="center">
  <img src="branding/logo.png" alt="BranchAsk — Ultra-lightweight Feedback Platform" width="480">
</p>

# BranchAsk (`branchask`)

An ultra-lightweight, self-hosted survey and conditional feedback platform built with **Go**, pure-Go **SQLite** (`modernc.org/sqlite` with zero CGO), and embedded **Alpine.js** + **Lucide SVG** icons. Designed to run cleanly in a single static binary or minimal Alpine container (~20 MB idle RAM) with zero external database dependencies or CDN requests.

---

## 1. Overview & Key Highlights

BranchAsk gives small teams, agencies, and product builders a fast, privacy-friendly alternative to heavy survey platforms—with conversational forms, conditional section routing, real-time analytics, and multi-user access control packaged into one self-contained deployment.

- **Minimal Footprint & Zero External Dependencies:** Built on Go 1.23 (`net/http`), pure-Go SQLite (`modernc.org/sqlite`, WAL mode enabled, single-writer pool), bcrypt password hashing, and embedded templates/static assets (`internal/web/embed.go`).
- **Conversational Public Form Player (`/s/{slug}`):** Crisp one-question-at-a-time card experience supporting **Short Text**, **Long Text**, **Single Choice**, **Multiple Choice**, **Dropdown**, and **Rating Scales** (`1–5` Stars and `1–10` NPS), with keyboard navigation and mobile-friendly touch targets.
- **Sections & Conditional Branching:** Group questions into sections and route Single Choice answers to targeted branch sections using a clean **linear merge flow**. On submission, **orphaned answers** from skipped branch sections are automatically pruned so stored responses and analytics stay accurate.
- **Split-Screen Live Survey Builder (`/surveys/new`, `/surveys/{id}/edit`):** Edit sections, questions, and branching rules side-by-side with an interactive live preview, survey active/closed toggles, and public slug sharing.
- **Analytics Dashboard & CSV Export (`/surveys/{id}/responses`, `/surveys/{id}/export.csv`):** Pure-CSS option distribution bars, star/NPS averages, **decision-path filtering** across routing questions, paginated response inspection, and streaming CSV export.
- **Multi-Admin Roles & Per-Survey Sharing:** Support for `admin` and `member` roles with optional user display names (clean email fallback), a searchable/paginated team directory (`/admin/users`), per-survey collaboration (`Responses Only` or `Co-Editor`), admin ownership transfer, and self-service account deletion (`/account`) with per-survey keep-or-delete disposition.
- **Optional Resend Email + Copyable Link Fallback:** Configure **Resend** in the UI via Go's standard `net/http` client (zero third-party email SDKs) for 7-day single-use magic invite emails and 1-hour self-service password resets (`/forgot-password`)—or run completely without an email provider using copyable invite and admin-generated reset links.

---

## 2. How to Customize BranchAsk

Every visual brand token, team limit, and email integration option can be configured without modifying source code or rebuilding assets.

### White-Label Branding (No Rebuild Required)

Set the branding environment variables at runtime (in `docker-compose.yml`, a `.env` file, systemd environment config, or your cloud host's dashboard):

- **`APP_NAME`:** Sets your workspace/product name in the top header, `<title>` tags, and transactional emails (defaults to `BranchAsk`).
- **`THEME_COLOR`:** Accepts any 3- or 6-digit hex code (`#RGB` / `#RRGGBB`) or standard CSS named color (defaults to `#2563eb`; configured to `#25eba9` in `docker-compose.yml`). BranchAsk injects `--primary` into `<head>` after `app.css` and automatically derives `--primary-hover`, `--primary-active`, `--primary-light`, `--primary-subtle`, `--primary-border`, and `--primary-ring` via CSS `color-mix()`. It also computes WCAG relative luminance in `internal/config/config.go` (`ComputeThemeContrast`) so button text (`--primary-fg`) and tinted links (`--primary-text`) stay legible on light or bright brand colors (such as `#25eba9`).
- **`BRAND_ICON`:** Accepts either:
  1. A public `http://` or `https://` image URL, **or**
  2. A local `.svg`, `.png`, `.jpg`, or `.jpeg` file path inside the container/filesystem (for example, `/branding/icon.png` mounted read-only from `./branding`). BranchAsk serves local brand icons safely at `/brand-icon` for both the navbar logo and browser `<link rel="icon">`, falling back gracefully if the file is missing or unreadable.

### Team & Capacity Limits

- **`MAX_USERS`:** Controls the maximum workspace capacity across **active user accounts + pending unexpired invite tokens** (defaults to `10`). Values are clamped cleanly between **`1` and `100`** (`MinMaxUsers = 1`, `MaxMaxUsers = 100` in `internal/config/config.go`).

### Email & Authentication Setup (In-App Admin UI)

After signing in as an administrator, open **Settings** (`/admin/settings`) to optionally connect **Resend** without touching environment variables or restarting the container:

1. Enter **`App Base URL`** (e.g., `https://surveys.example.com`) so invite and password-reset links point to your public domain.
2. Enter your **`Resend API Key`** and **`From Email`** (e.g., `BranchAsk <noreply@example.com>`).
3. Click **Save**, then use **Send Test Email** to verify delivery. You can clear Resend credentials at any time using **Clear Email Settings**.

> **Running Without Email:** If Resend is not configured, BranchAsk works out of the box with zero SMTP/API setup: admins can create 7-day invite links and 1-hour password-reset links directly in `/admin/users` and copy them with one click, while `/login` automatically replaces the self-service reset link with an admin contact notice.

### Environment Variables Reference

Verified directly against `internal/config/config.go`:

| Variable | Default | Valid Values / Notes | Description |
| :--- | :--- | :--- | :--- |
| `APP_NAME` | `BranchAsk` | Non-empty string | Application title shown in the navbar, page `<title>`, and emails. |
| `THEME_COLOR` | `#2563eb` | `#RGB`, `#RRGGBB`, or CSS color name | Primary accent color (`--primary`); auto-derives shades and accessible contrast text. |
| `BRAND_ICON` | *(empty)* | `http(s)://...` URL or local image file path | Optional logo rendered in the navbar and favicon (local files served via `/brand-icon`). |
| `MAX_USERS` | `10` | Integer `1`–`100` (clamped) | Total cap across active users and pending unused invites. |
| `PORT` | `8080` | TCP port number | HTTP listen port bound by the Go server (`:PORT`). |
| `DB_PATH` | `/data/app.db` | File path (parent dirs auto-created) | SQLite database file path (WAL sidecar files `-wal` / `-shm` live beside it). |

---

## 3. How to Deploy on Different Platforms

BranchAsk runs as a single binary backed by one SQLite file (`/data/app.db`). Any platform that can run a Dockerfile or Linux static binary and attach a persistent directory to `/data` works seamlessly.

### Option A: Docker & Docker Compose (Local / Home Server)

The repository includes both `Dockerfile` and `docker-compose.yml` ready to run out of the box.

1. **Clone the repository:**

   ```sh
   git clone https://github.com/mainul99m/branchask.git
   cd branchask
   ```

2. **Customize settings & branding:**
   - Open the existing `docker-compose.yml` in your editor to adjust `APP_NAME`, `THEME_COLOR`, `BRAND_ICON`, `MAX_USERS`, `PORT`, or `DB_PATH`, or replace `branding/icon.png` (which `docker-compose.yml` mounts read-only to `/branding` alongside a named `branchask_data` volume at `/data`).
   - Alternatively, you can run directly with `docker run` using environment flags and volume mounts:

   ```sh
   docker build -t branchask .
   docker run -d \
     --name branchask \
     --restart unless-stopped \
     -p 8080:8080 \
     -e APP_NAME="BranchAsk" \
     -e THEME_COLOR="#25eba9" \
     -e BRAND_ICON="/branding/icon.png" \
     -e MAX_USERS="25" \
     -e PORT="8080" \
     -e DB_PATH="/data/app.db" \
     -v branchask_data:/data \
     -v "$(pwd)/branding:/branding:ro" \
     branchask
   ```

3. **Build and start with Docker Compose:**

   ```sh
   docker compose up -d --build
   ```

4. Open `http://localhost:8080` in your browser (check logs anytime with `docker compose logs -f`).

---

### Option B: Linux VPS (Ubuntu/Debian with Reverse Proxy)

You can deploy on any Ubuntu/Debian server either with Docker Compose (using the steps above behind a reverse proxy) or as a **standalone zero-dependency static Go binary** managed by `systemd`.

#### Standalone Binary + `systemd`

1. **Build the static binary** (on the server or cross-compile from any machine with Go 1.23+):

   ```sh
   CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o branchask ./cmd/server
   ```

2. **Install the binary, create a dedicated user, and prepare `/var/lib/branchask`:**

   ```sh
   sudo useradd --system --home /var/lib/branchask --shell /usr/sbin/nologin branchask
   sudo mkdir -p /var/lib/branchask /etc/branchask
   sudo install -m 0755 branchask /usr/local/bin/branchask
   sudo cp -r branding /etc/branchask/branding
   sudo chown -R branchask:branchask /var/lib/branchask
   ```

3. **Create an environment file** at `/etc/branchask/branchask.env`:

   ```ini
   APP_NAME=BranchAsk
   THEME_COLOR=#25eba9
   BRAND_ICON=/etc/branchask/branding/icon.png
   MAX_USERS=25
   PORT=8080
   DB_PATH=/var/lib/branchask/app.db
   ```

4. **Create a `systemd` unit** at `/etc/systemd/system/branchask.service`:

   ```ini
   [Unit]
   Description=BranchAsk Survey Server
   After=network.target

   [Service]
   Type=simple
   User=branchask
   Group=branchask
   EnvironmentFile=/etc/branchask/branchask.env
   ExecStart=/usr/local/bin/branchask
   Restart=always
   RestartSec=3

   [Install]
   WantedBy=multi-user.target
   ```

5. **Enable and start the service:**

   ```sh
   sudo systemctl daemon-reload
   sudo systemctl enable --now branchask
   sudo systemctl status branchask
   ```

#### Reverse Proxy for Automatic HTTPS

Place **Caddy** or **Nginx** in front of `127.0.0.1:8080` so TLS terminates cleanly (required for secure cookies and `https://` `App Base URL` links).

**Caddy (`/etc/caddy/Caddyfile`):**

```caddyfile
surveys.example.com {
    reverse_proxy 127.0.0.1:8080
}
```

**Nginx (`/etc/nginx/sites-available/branchask`):**

```nginx
server {
    listen 80;
    server_name surveys.example.com;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
    }
}
```

Pair Nginx with Certbot (`sudo certbot --nginx -d surveys.example.com`) to enable HTTPS.

---

### Option C: PaaS & Cloud Platforms (Railway, Render, Fly.io, Coolify, Dokploy)

Because BranchAsk includes a self-contained multi-stage `Dockerfile` (`golang:1.23-alpine` builder -> non-root `alpine:3.20` runtime listening on `8080` with `VOLUME ["/data"]`), it deploys cleanly from GitHub on container-friendly PaaS platforms:

1. **Connect your GitHub repository** in Railway, Render, Fly.io, Coolify, or Dokploy and choose **Dockerfile** as the build method.
2. **Attach a persistent volume / disk mounted at `/data`:**
   - **Why this matters:** SQLite stores all users, surveys, settings, and responses in `/data/app.db` (plus `-wal` and `-shm` files). Container restarts or redeployments on ephemeral storage will wipe your database unless a persistent disk is mounted at `/data`.
   - Keep **replica count = 1** (single instance), as SQLite uses a local file lock and single-writer connection pool.
3. **Configure environment variables** in your platform dashboard:
   - Set `APP_NAME`, `THEME_COLOR`, `BRAND_ICON` (either an `https://` URL or a path inside your mounted assets), `MAX_USERS`, and `DB_PATH=/data/app.db`.
   - Note that platforms like Render or Railway may inject `PORT`; BranchAsk automatically binds to `PORT` (`8080` by default). Ensure your platform's HTTP service / health check targets that matching port.
4. **Deploy**, visit your assigned HTTPS URL, and complete `/setup`. After first login, set **`App Base URL`** under `/admin/settings` to your HTTPS domain.

---

## 4. First-Time Setup & Architecture Overview

### Initial Admin Onboarding (`/setup`)

On a fresh database (`0` rows in `users`), every authenticated route automatically redirects to `/setup`:

1. Open `http://localhost:8080` (or your deployed domain).
2. Enter your **Full name**, **Admin email**, and **Password** (minimum 8 characters) to create the initial `admin` account.
3. Once created, `/setup` locks permanently and you are signed in and redirected to the dashboard (`/`). Subsequent teammates join via 7-day invite links generated in **Users** (`/admin/users`).

### Directory Layout

```text
.
├── branding/               # BranchAsk banner (logo.png) and transparent app/favicon icon (icon.png)
├── cmd/
│   └── server/
│       └── main.go         # Application entrypoint, DB startup, HTTP server & graceful shutdown
├── internal/
│   ├── config/             # Env loading (APP_NAME, THEME_COLOR, BRAND_ICON, MAX_USERS, PORT, DB_PATH) + contrast math
│   ├── db/                 # Pure-Go SQLite store, WAL setup, migrations, users, surveys, shares, tokens & responses
│   ├── handler/            # Go 1.22 ServeMux routing, CSRF/session middleware, HTTP handlers & integration tests
│   ├── mail/               # Zero-SDK net/http Resend API client & HTML/text email templates
│   ├── model/              # Core structs, section/branch validation, linear merge & orphan-answer pruning
│   └── web/                # Embedded HTML templates (html/template), Alpine.js scripts, CSS & Lucide SVG sprite
├── Dockerfile              # Multi-stage static Go build -> minimal non-root Alpine image
├── docker-compose.yml      # Local/server Compose definition with /data volume & /branding mount
├── go.mod / go.sum         # Minimal Go dependencies (modernc.org/sqlite + golang.org/x/crypto)
└── LICENSE                 # MIT License
```

### `.gitignore` & SQLite Data Backups

- **Git Hygiene:** Keep local databases, WAL sidecars, `.env` secrets, and macOS metadata out of version control (already configured in `.gitignore` for `*.db`, `*.db-wal`, `*.db-shm`, `/data/`, `.env`, `.env.*`, compiled binaries, and `.DS_Store`).
- **Backing Up `/data/app.db`:** Because BranchAsk opens SQLite in `WAL` mode, avoid copying `/data/app.db` alone while writes are happening. Instead, either:
  - Run an online WAL-safe snapshot using SQLite's `.backup` command:

    ```sh
    sqlite3 /path/to/data/app.db ".backup '/backups/branchask-$(date +%F).db'"
    ```

  - Or stop the container/service briefly (`docker compose stop`) and archive the `/data` volume directory (`app.db`, `app.db-wal`, `app.db-shm`).

---

## 5. Open-Source License (MIT)

BranchAsk is open-source software licensed under the **[MIT License](LICENSE)**.

Anyone is free to use, copy, modify, merge, self-host, publish, distribute, or fork this project for personal or commercial use—provided that the original copyright notice and permission notice in [LICENSE](LICENSE) are retained and credit/attribution is given to this repository when redistributing or publishing forks.
