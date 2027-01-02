<p align="center">
  <img src="docs/banner.svg" alt="Hollr: every customer, every channel, one calm inbox" width="100%">
</p>

<p align="center">
  <a href="https://github.com/aijacob/hollr/actions/workflows/ci.yml"><img alt="CI" src="https://github.com/aijacob/hollr/actions/workflows/ci.yml/badge.svg"></a>
  <a href="https://github.com/aijacob/hollr/releases"><img alt="Release" src="https://img.shields.io/github/v/release/aijacob/hollr?color=1B1F3B&label=release"></a>
  <a href="LICENSE"><img alt="MIT licence" src="https://img.shields.io/badge/licence-MIT-FFC83D"></a>
  <img alt="Go 1.26" src="https://img.shields.io/badge/go-1.26-1B1F3B">
  <img alt="Single binary" src="https://img.shields.io/badge/install-single%20binary-1B1F3B">
  <img alt="English and Arabic" src="https://img.shields.io/badge/languages-English%20%7C%20Arabic%20RTL-FFC83D">
</p>

<p align="center">
  <b>Hollr</b> is an open-source, self-hosted customer support desk.<br>
  Live chat, email, WhatsApp, Instagram, Messenger and Telegram in one shared inbox,<br>
  with an AI assistant that takes real actions and full Arabic support. One binary, no Redis.
</p>

<p align="center">
  <a href="#quick-start">Quick start</a> ·
  <a href="#features">Features</a> ·
  <a href="#ai">AI</a> ·
  <a href="#setting-up-channels">Channels</a> ·
  <a href="#api">API</a> ·
  <a href="#بالعربية">بالعربية</a>
</p>

<br>

![The Hollr inbox](docs/screenshots/inbox.png)

## Why Hollr

Most open-source helpdesks stop at email and live chat, need three services to run, and treat languages other than English as an afterthought. Hollr is built for teams whose customers are on WhatsApp and Instagram, who write in Arabic and English, and who want AI that does work rather than just talks.

| | **Hollr** | Typical open-source helpdesk |
|---|---|---|
| Install | One binary with embedded SQLite. Postgres optional. No Redis. | App, Postgres and Redis |
| Channels | Live chat, email, WhatsApp, Instagram, Messenger, Telegram, API | Live chat and email |
| AI | Calls your HTTP actions and MCP tools, hands off to people, runs on local models | Answers from articles |
| Languages | Full Arabic right-to-left interface and live two-way translation | English interface |
| Customer portal | Magic-link portal covering every channel | Rare |
| Contact merging and 2FA | Built in | Often on the roadmap |
| Licence | MIT | Often AGPL or open core |

## Quick start

**Binary.** Download a [release](https://github.com/aijacob/hollr/releases) for your platform, then:

```sh
./hollr
```

Hollr prints an address with a one-time setup code, like `http://localhost:9000/#setup=…`. Open it to create the first admin account. The code keeps strangers from claiming a new server before you do. To choose it yourself, set `HOLLR_SETUP_TOKEN`.

**Docker.**

```sh
docker compose up -d
docker compose logs hollr   # shows the setup address
```

Images for amd64 and arm64 are published to `ghcr.io/aijacob/hollr` with every release, along with their digests. The compose file only listens on `127.0.0.1`: put a reverse proxy with HTTPS in front of it, or change the port line to open it to your network.

**From source** (Go 1.26 or newer, no frontend build step):

```sh
git clone https://github.com/aijacob/hollr && cd hollr
go build -o hollr ./cmd/hollr && ./hollr
```

## Features

### A calm, fast inbox

- Views for mine, unassigned, all, SLA missed, teams, channels and tags
- **Wait meter:** the bar under each row grows and warms as a customer waits
- Private notes with @mentions, and warnings when a teammate is viewing or typing
- Snooze, priorities, custom statuses, tags, custom attributes and macros
- Bulk actions, keyboard shortcuts (J, K, R, N, E, A, S) and a Ctrl+K command bar that finds any conversation, contact or setting

![Command bar](docs/screenshots/cmdk.png)

### Arabic, properly

- The whole agent app mirrors to right to left, not just the text
- Customers write in their language and agents read a translation in theirs
- Replies are translated before sending, and the agent still sees what they wrote
- Search understands Arabic spelling: it matches every form of alef, taa marbuta with haa, alef maqsura with yaa, and ignores diacritics, in the inbox, contacts and help center alike
- Error messages are translated too, and a test keeps the Arabic complete
- Bilingual widget greeting, help center and portal

![The inbox in Arabic](docs/screenshots/arabic.png)

### Every channel in one place

- **Website chat** with verified identity (HMAC), allowed sites and article search
- **Email** over IMAP and SMTP with threading, Cc, quote stripping, loop protection, sender verification and OAuth 2.0
- **WhatsApp** Cloud API with media, read receipts and approved templates
- **Instagram** and **Messenger**, as many accounts as you like on one Meta app. Replies your team writes in Meta's own inbox show up too.
- **Telegram** bots, by webhook or polling
- An **API channel** for your own apps
- Step-by-step setup guides inside each channel form, a **Check setup** button for Meta channels, and the last error on each inbox
- Messages are stored before they are acknowledged and sent once. If a channel never confirms one, Hollr says so and lets you decide.

![WhatsApp channel setup](docs/screenshots/channels.png)

### Workflow that runs itself

- **Automations:** when something happens, if conditions match, then act
- **Auto-assignment** by least busy or round robin, respecting availability and caps
- **SLA policies** with business hours, holidays and early warnings
- **CSAT** surveys after resolution, inline in chat or as a link
- **Help center** with collections and articles in several languages
- **Customer portal** where customers sign in by email link

![Automation rule](docs/screenshots/automations.png)

### Reports that answer real questions

Volume, first reply and resolution times, SLA performance, CSAT with comments, conversations the AI resolved alone, busiest hours and per-agent numbers.

![Reports](docs/screenshots/reports.png)

### On your website and in your pocket

<p>
  <img src="docs/screenshots/widget.png" alt="Chat widget on a website" width="66%">
  <img src="docs/screenshots/mobile-list.png" alt="Inbox on a phone" width="16%">
  <img src="docs/screenshots/mobile-thread.png" alt="Conversation on a phone" width="16%">
</p>

## AI

AI is optional and off until you switch it on. Bring any model: OpenAI, Anthropic, or anything OpenAI-compatible, including **Ollama** and LM Studio for fully local setups.

- **Assistant.** Answers customers first on the inboxes you choose, grounded in your help center. It can tag conversations, save contact details, resolve, and hand off to a person when unsure or when asked.
- **AI actions.** Describe your own HTTPS endpoints in JSON Schema (look up an order, check stock, book a call) and the assistant calls them. New actions start out for agents only.
- **MCP servers.** Connect any Model Context Protocol server over Streamable HTTP. Agents use its tools through the copilot. The customer-facing assistant only gets the ones you name.
- **Copilot.** Agents get drafts, summaries and rewrites in the composer. It may look things up while drafting, but anything that changes something waits for the agent's click.
- **Accountable.** Every tool call is checked against its schema, runs at most once per customer message and is logged in the conversation. A reply limit forces a handoff.

![AI settings](docs/screenshots/ai.png)

Fully local in two steps:

```sh
ollama pull llama3.1
# Settings → AI and translation → Local model (Ollama) → Save and test
```

## Configuration

Every option is a flag or an environment variable.

| Flag | Env | Default | |
|---|---|---|---|
| `-addr` | `HOLLR_ADDR` | `:9000` | Listen address |
| `-data` | `HOLLR_DATA` | `data` | Data folder |
| `-db` | `HOLLR_DATABASE_URL` | `<data>/hollr.db` | SQLite path or `postgres://` URL |
| `-url` | `HOLLR_URL` | | Public URL, needed for webhooks and links |
| `-secret` | `HOLLR_SECRET` | generated | Key that encrypts stored credentials. Keep it stable. |
| `-setup-token` | `HOLLR_SETUP_TOKEN` | generated | Code the first-run setup asks for |
| `-trusted-proxies` | `HOLLR_TRUSTED_PROXIES` | | Reverse proxies whose `X-Forwarded-For` is believed: addresses, ranges such as `10.0.0.0/8`, or `private`. Loopback always is. |
| `-log-requests` | `HOLLR_LOG_REQUESTS` | off | Write one log line per request |
| `-allow-private-urls` | `HOLLR_ALLOW_PRIVATE_URLS` | off | Let API callbacks, webhooks and AI actions reach LAN or localhost addresses over http. Cloud metadata addresses stay blocked. |

Run Hollr behind Caddy, Nginx or Traefik for HTTPS, and forward WebSocket upgrades for `/api/ws` and `/api/widget/*/ws`. If the proxy runs on another machine or in another container, set `HOLLR_TRUSTED_PROXIES`, or every visitor seems to come from the proxy and shares one rate limit.

If you forget the admin password or lose your authenticator:

```sh
HOLLR_NEW_PASSWORD='a-long-new-password' ./hollr reset-password you@example.com
./hollr reset-2fa you@example.com
```

Run one Hollr per database. Live updates, rate limits and mailbox polling live in the process, so several instances sharing a Postgres database would get in each other's way.

### Backup and restore

```sh
./hollr backup hollr.tar.gz                     # while it is running
./hollr restore -data ./new-data hollr.tar.gz   # into an empty folder
docker compose exec hollr hollr backup /data/hollr.tar.gz
```

The file holds a consistent copy of the database, the uploads and the key that decrypts your stored credentials, so keep it somewhere safe. Pass the same `-data`, `-db` and `-secret` you run Hollr with. Postgres needs `pg_dump` and `pg_restore` on the machine; the Docker image has them. Copying the data folder by hand is only safe while Hollr is stopped.

### Updating from 1.0

Your data is upgraded on first start. Take a backup before, and check these:

- **MCP tools** are for agents only until you name the ones the assistant may use with customers.
- **Webhooks** leave out private notes unless you turn them on, and no longer carry the original email HTML or survey tokens.
- **Email senders** that your mail server didn't verify get a contact and a conversation of their own. If yours isn't a large provider, enter its name under **Sender verification** in the inbox.
- **Forwarded addresses** are only believed from loopback. Behind a proxy elsewhere, set `HOLLR_TRUSTED_PROXIES`.
- **The compose file** listens on `127.0.0.1` only.
- **Meta channels:** existing callback URLs keep working. The new shared address, `/webhooks/meta`, serves every inbox of an app.

## Setting up channels

Open **Settings → Inboxes and channels** and pick a channel. Each form walks you through the steps.

```html
<!-- Website chat: paste before </body> -->
<script>window.HollrSettings = { inbox: "INBOX_ID" };</script>
<script src="https://support.example.com/widget.js" async></script>
```

For signed-in users, add `user: { id, name, email, hash }`, where `hash` is `HMAC-SHA256(identity_secret, id)` computed on your server. Without it, a visitor is never matched to an existing contact by email.

- **Email:** IMAP and SMTP details. Gmail, Zoho and Fastmail work with app passwords. Microsoft 365 needs OAuth 2.0: register an app in Entra ID with the `IMAP.AccessAsApp` and `SMTP.SendAsApp` permissions, give it access to the mailbox in Exchange Online, then enter its token address, client ID and secret.
- **WhatsApp, Instagram and Messenger:** Meta allows one callback URL per app, so all of these inboxes share `https://your-hollr/webhooks/meta`. The form shows it with the verify token before you save. Hollr subscribes the account to your app, and **Check setup** tells you what is still missing.
  - **WhatsApp:** phone number ID, WhatsApp Business Account ID, a permanent token from a system user and the app secret.
  - **Messenger:** Page ID, a Page token from a system user and the app secret. Tokens from the Graph API Explorer expire after about an hour.
  - **Instagram:** either through the linked Page (Page token and app secret), or with Instagram Login (an `IGA…` token and the *Instagram* app secret, which is a different value). If messages are refused, the wrong one of the two secrets is the usual reason.
- **Telegram:** a token from @BotFather. Use polling until you have a public HTTPS address.

## API

Create a key in **Settings → Profile and security** and send it as `Authorization: Bearer hk_…`. A key can do what its owner can, or only the permissions you pick, and can expire.

| Endpoint | |
|---|---|
| `GET /api/conversations?view=all&status=open&q=` | List and search conversations |
| `GET /api/conversations/{id or number}` | A conversation with its contact and history |
| `PATCH /api/conversations/{id}` | Status, priority, assignee, team, tags, attributes |
| `GET` and `POST /api/conversations/{id}/messages` | Read the thread, reply, or add a private note |
| `/api/contacts` | Contacts, including `POST /api/contacts/{id}/merge` |
| `POST /api/uploads` | Upload an attachment (multipart field `file`) |
| `GET /api/reports?from=&to=` | Reporting data |

**Webhooks** (Settings → Webhooks) go to public https:// addresses only, without following redirects (see `-allow-private-urls` to reach your own network). They send `conversation.created`, `conversation.updated`, `message.created` and `csat.submitted`, signed with `X-Hollr-Signature: sha256=<HMAC of the body>`. `X-Hollr-Delivery` stays the same when a delivery is repeated. Private notes are left out unless the webhook has **Include private notes** on, and then arrive in `message.created` with `"kind": "note"`.

## Security

Credentials and AI keys are encrypted at rest with AES-256-GCM. Hollr also includes:

- bcrypt passwords
- TOTP two-step verification, with the password and a code asked again before sign-in settings or API keys change
- Stored secrets are never shown again, and must be typed again when the server they belong to changes
- Email sender verification (SPF, DKIM and DMARC results of your mail server)
- OpenID Connect single sign-on: Google, Microsoft Entra ID, Okta and Keycloak (accounts match on verified emails only; only administrators can change it)
- Role-based permissions
- An activity log
- CSRF checks and a strict Content Security Policy
- Signed attachment links
- Rate limiting
- Verified inbound webhooks

See [SECURITY.md](SECURITY.md) to report a vulnerability. If GitHub is ever unavailable, you can reach the project at aijacob@oldport.ae.

## Development

```sh
go test ./...
go run ./cmd/hollr -data ./dev-data
```

| Folder | Contents |
|---|---|
| `internal/core` | Domain logic: conversations, channels, AI, automations, SLA and reports |
| `internal/server` | HTTP, WebSockets and server-rendered pages |
| `web/` | The agent app, chat widget and portal, as plain ES modules |

Contributions are welcome. Read [CONTRIBUTING.md](CONTRIBUTING.md) first.

## بالعربية

<div dir="rtl">

هولر (**Hollr**) نظام دعم عملاء مفتوح المصدر تستضيفه بنفسك. يجمع الدردشة المباشرة والبريد الإلكتروني وواتساب وإنستغرام وماسنجر وتيليجرام في صندوق واحد مشترك لفريقك.

- واجهة عربية كاملة من اليمين إلى اليسار، وليست ترجمة للنصوص فقط
- ترجمة فورية بالاتجاهين: يكتب العميل بلغته ويقرأ الموظف ويرد بلغته
- مساعد ذكي يرد أولاً وينفّذ إجراءات حقيقية، ويحوّل المحادثة لموظف عند الحاجة
- يعمل كملف تشغيل واحد بقاعدة بيانات مدمجة، بدون أي خدمات إضافية
- مرخّص برخصة MIT ومجاني بالكامل

</div>

## Licence

[MIT](LICENSE). Built by [Athul Iyju Jacob](https://github.com/aijacob) at Old Port.
