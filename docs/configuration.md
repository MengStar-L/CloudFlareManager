# Configuration

The server reads one YAML file. Production defaults live in
`packaging/config.yaml`; `config.example.yaml` uses workspace-relative paths for
local development.

## Paths and listeners

| Key | Production default | Purpose |
| --- | --- | --- |
| `data_dir` | `/opt/CloudFlareManager/data` | Persistent application state |
| `database_path` | `/opt/CloudFlareManager/data/manager.db` | SQLite WAL database |
| `master_key_file` | `/opt/CloudFlareManager/data/master.key` | Fallback key source when no systemd credential is injected |
| `listeners.http` | `127.0.0.1:14325` | Unified admin, S3, WebDAV, and OpenAI-compatible endpoint |
| `listeners.metrics` | `127.0.0.1:14329` | Prometheus metrics; loopback is enforced |

New installations bind to loopback. The installer flag `--remote` opts in to
`0.0.0.0` for a newly generated configuration. It leaves existing files intact.
If neither `listeners.http` nor the legacy `listeners.admin` is set, the new
default applies. Set an explicit address before upgrading such an instance.

The unified listener keeps every protocol on one origin. The admin console,
S3 endpoint, and WebDAV endpoint use the listener root; the AI base URL uses
`/v1`. S3 requests are identified by SigV4, WebDAV by Basic authentication or
DAV methods, and AI by its supported `/v1` routes.

For upgrades, `listeners.admin` is accepted as a fallback when `listeners.http`
is absent. Legacy `listeners.s3`, `listeners.webdav`, and `listeners.ai` values
are ignored and logged; their ports are not opened.

The `master-key` file in `$CREDENTIALS_DIRECTORY` takes precedence over
`master_key_file`. It must contain exactly 32 raw bytes or their base64
encoding.

## R2 limits

`r2.logical_bucket` is the only bucket exposed to S3 clients. Physical buckets
are never exposed. Configured limits are the actual thresholds; no additional
90% discount is applied:

- `storage_soft_limit_bytes`: per physical bucket, default 9 GB;
- `account_storage_soft_limit_bytes`: managed plus unmanaged storage for one
  Cloudflare account; defaults to `storage_soft_limit_bytes` when omitted;
- `class_a_soft_limit`: local monthly Class A operations per account, default
  900,000;
- `class_b_soft_limit`: local monthly Class B operations per account, default
  9,000,000.

Class A/B counters cover requests issued by CF-R2Manager and reset by UTC
calendar month. They are protective local limits, not Cloudflare billing data.
Account storage is synchronized hourly from Cloudflare and includes buckets
that are not managed by this service. A temporary overflow window bypasses the
bucket and its account storage limit for that bucket only; usage is still
recorded.

`r2.upload_chunk_bytes` (default 64 MiB, minimum 5 MiB) controls server-side
forced chunking: any single PUT larger than one chunk (or with unknown length)
is relayed to R2 through a multipart upload, so local disk usage peaks at one
chunk per concurrent transfer instead of the whole object. Lower it on hosts
with small disks; note each part consumes one Class A operation.

Client multipart uploads have their own limit. `r2.max_part_bytes` defaults
to 5 GiB and caps one client part. `r2.staging_budget_bytes` defaults to
8 GiB shared by active staged uploads. Zero selects the default for either
setting. `r2.min_free_bytes` reserves 256 MiB on the staging volume. Setting
it to zero disables that free-space check. Use a dedicated `r2.temp_dir`.
On startup the server removes abandoned `.r2-upload-*` files from that directory.

Unknown-length uploads reserve capacity one part at a time and never span
physical buckets. If the selected bucket or account runs out of room, the
multipart upload is aborted and the client receives a quota error.

## R2 credential checks and recovery

Cloudflare API Tokens and R2 S3 Access Key ID / Secret Access Key pairs are
independent credentials. Account verification now includes a separate `r2_s3`
check of signed object-list requests. It uses registered active buckets, or
default-jurisdiction buckets from the management API when none are registered.
The check does not create or delete objects and does not certify write access.
Changing only the R2 key pair also schedules verification; obsolete results
from replaced keys are discarded.

Newly registered buckets stay unverified until their S3 scan succeeds. Failed
scans mark the bucket unavailable for new writes; capacity synchronization does
not clear that failure. Run an adoption or orphan scan after correcting access.

An explicit S3 authentication rejection is returned with a credential diagnostic
and does not retain a write reservation. Requests that may have reached R2 retain
their write intent until the remote state can be confirmed. WebDAV reports these
pending recoveries as HTTP 503 with a DAV error description, distinct from HTTP
423 for an active mutation or WebDAV lock. Clients must display the response body
to show the detailed explanation.

Unresolved transactional writes remain fenced during startup; the management
console remains accessible and other recoverable writes continue. Correct the
R2 credentials or network, run **R2 storage -> Maintenance -> Recover state**, then
rescan the bucket. Do not remove write-intent rows manually: a timed-out request
may already have created an object remotely.

## Workers AI

`ai.neuron_soft_limit` defaults to 9,000 estimated Neurons per account per UTC
day. The estimate is derived locally and must not be interpreted as the
Cloudflare invoice. `ai.max_retry_accounts` controls how many accounts may be
attempted before response streaming starts; a streaming request is never
replayed after bytes have been sent.
