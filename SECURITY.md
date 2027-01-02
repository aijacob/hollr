# Security

Please report vulnerabilities privately to aijacob@oldport.ae rather than in a public issue. You'll get a reply within three working days.

What Hollr does to protect your data:

- Channel credentials, AI keys, webhook secrets and 2FA secrets are encrypted at rest with AES-256-GCM. The key is `HOLLR_SECRET` or a generated `data/secret.key`.
- Stored secrets are masked everywhere in the app. When the server a secret is sent to changes, it has to be typed again.
- The first admin account needs a setup code from the server's log (or `HOLLR_SETUP_TOKEN`).
- Passwords use bcrypt (cost 12). Sign-in and 2FA are rate limited, and failed attempts are logged. `X-Forwarded-For` is only believed from loopback and the proxies in `HOLLR_TRUSTED_PROXIES`.
- Changing 2FA or creating an API key asks for the password and a current code. API keys can be limited to some permissions and can expire.
- Sessions are HttpOnly, SameSite cookies. State-changing requests are checked for same-origin.
- Inbound webhooks from Meta, Telegram and the API channel are verified (HMAC or secret token).
- An email only counts as written by the person in its From line when the receiving mail server verified it (SPF, DKIM or DMARC), or when it answers a message Hollr sent to them. Everything else gets a contact of its own.
- Outbound webhooks leave out private notes (unless turned on), original email HTML and survey tokens.
- The AI can't change anything on its own in the copilot, MCP tools are closed to customers until an admin names them, and arguments are checked against each tool's schema.
- Uploaded files are served with signed links, as downloads unless they are images, PDFs, audio or video, under a sandboxed CSP.
- Email HTML is sanitised and rendered in a sandboxed iframe with scripts disabled.
- Visitors in the chat widget are never linked to an existing contact by email unless the website vouches for them with an HMAC user hash.
