# Security

Please report vulnerabilities privately to aijacob@oldport.ae rather than in a public issue. You'll get a reply within three working days.

What Hollr does to protect your data:

- Channel credentials, AI keys, webhook secrets and 2FA secrets are encrypted at rest with AES-256-GCM. The key is `HOLLR_SECRET` or a generated `data/secret.key`.
- Passwords use bcrypt (cost 12). Sign-in and 2FA are rate limited, and failed attempts are logged.
- Sessions are HttpOnly, SameSite cookies. State-changing requests are checked for same-origin.
- Inbound webhooks from Meta, Telegram and the API channel are verified (HMAC or secret token).
- Uploaded files are served with signed links, as downloads unless they are images, PDFs, audio or video, under a sandboxed CSP.
- Email HTML is sanitised and rendered in a sandboxed iframe with scripts disabled.
- Visitors in the chat widget are never linked to an existing contact by email unless the website vouches for them with an HMAC user hash.
