# Security model

CF-R2Manager is designed for one administrator behind a trusted HTTPS reverse
proxy. The admin and metrics listeners should remain on loopback.

- Cloudflare tokens and R2 S3 keys are encrypted with AES-256-GCM.
- The installer creates `data/master.key` with mode 0600. A systemd
  `master-key` credential, if supplied, takes precedence. Back up the key separately.
- The administrator password is stored with Argon2id.
- Admin sessions, S3 keys, WebDAV users, and AI keys are independent and can be
  scoped, rotated, and revoked independently.
- Management writes require a session CSRF token.
- Prompt and response bodies are not written to request logs.
- Temporary upload files use mode `0600` and are removed after use.

Grant each Cloudflare account token only the products that account will use.
R2 S3 credentials are optional but required before a physical bucket can serve
data. Treat a managed physical bucket as exclusively owned by this application;
out-of-band writes are visible only after adoption or index rebuild.

The supplied systemd unit removes Linux capabilities, limits address families,
uses a private temporary directory, and makes the host filesystem read-only
except for the install directory (`/opt/CloudFlareManager` by default). The
service user needs write access there for in-place binary updates.

New configurations use loopback. Only configure trusted proxy addresses you
control. Set the proxy to overwrite `X-Forwarded-Proto` and use HTTPS for
remote access. The login limiter counts attempts by immediate network peer.
A successful login clears the counter. Eight attempts in a minute trigger
HTTP 429 on further attempts in that window. Clients behind the same proxy
share this limit. Management API responses use `Cache-Control: no-store`.

The read-only S3 and WebDAV template grants `r2:read` only. A new WebDAV
identity has its own mount. Existing credentials retain their scopes.
