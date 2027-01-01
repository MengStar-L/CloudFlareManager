# Operations and recovery

## Health and logs

Use `/healthz` for process liveness and `/readyz` for database readiness. The
systemd service writes structured JSON logs to the journal:

```sh
journalctl -u cf-r2-manager -f
curl --fail http://127.0.0.1:14325/readyz
curl --fail http://127.0.0.1:14329/metrics
```

## Backup and restore

Database backups use SQLite `VACUUM INTO` and refuse to overwrite an existing
file:

```sh
sudo -u cf-r2-manager cf-r2-manager backup \
  --config /opt/CloudFlareManager/config.yaml \
  --output /opt/CloudFlareManager/data/backups/manager-$(date +%F).db
```

Stop the service before restore. `--force` preserves the current database next
to it before activating the validated backup.

```sh
sudo systemctl stop cf-r2-manager
sudo -u cf-r2-manager cf-r2-manager restore \
  --config /opt/CloudFlareManager/config.yaml --input /path/to/manager.db --force
sudo systemctl start cf-r2-manager
```

Back up the master key separately. A database backup without its matching key
cannot decrypt Cloudflare or protocol credentials.

A restore preflights a temporary copy, including migrations, required columns,
the administrator record and any encrypted secrets. It clears restored
sessions. If either database has a WAL, SHM or journal sidecar, check for
running processes and complete SQLite recovery and checkpointing first.
Never remove these files by hand. Use a standalone backup made by `backup`.
After restore, run `cf-r2-manager doctor` as the service user, check `/readyz`
and log in again. The prior file has a `.before-restore-*` suffix.

## Upgrade checks

Keep a pre-upgrade database backup, master key and configuration. For online
updates the server drains requests and jobs for up to 90 seconds after verifying
the binary. The console verifies both the expected version and readiness. A
reported startup error triggers an attempt to restart the previous binary.
This cannot handle every crash or roll back database migrations. If needed,
stop the service, preserve the failed version and its logs, and restore a
compatible binary and database together. Confirm the configured listener
before enabling remote clients.

## R2 recovery

Startup runs an initial recovery pass with a 30-second deadline before serving
requests. The scheduler queues retries every five minutes. Recovery checks interrupted
single-part writes and deletes by comparing the internal write ID with upstream
metadata, resolves multipart uploads that reached the completing state, and
retries old-copy cleanup. Manual recovery is also available from the admin API.

Client-created multipart uploads expire after 24 hours without activity. An
hourly job aborts them upstream before releasing their reserved capacity. When
the upstream abort or object state cannot be confirmed, the write intent and
reservation remain in place and the job is retried. This deliberately favors
capacity safety over optimistic reuse.

Use adoption only for a bucket that CF-R2Manager will own exclusively. Orphan
scans record unindexed remote keys in `r2_scan_findings`; they never delete them.
Index rebuilds add missing keys and preserve every existing logical mapping.

Cross-bucket replacements commit the new mapping first and persist an ETag-
guarded cleanup record for the old copy. The source bucket's usage is reduced
only after deletion is confirmed. A cleanup record also fences that physical
bucket/key pair so a later version cannot be deleted by a stale cleanup.

Directory moves and deletes persist the original object IDs. When a retry
reports a conflict or an older task has no safe snapshot, inspect both
locations before submitting another job. To inspect historical duplicate
mappings, use a read-only database connection and keep the result for review.

```sql
SELECT physical_bucket_id, physical_key, COUNT(*) AS mappings, GROUP_CONCAT(object_key)
FROM r2_objects
GROUP BY physical_bucket_id, physical_key
HAVING COUNT(*) > 1;
```

Do not delete aliases individually. Preserve the database and the remote
objects while reconciling them. Adoption skips existing physical mappings.

Before upgrading to a release with transactional R2 placement, create a database
backup. The migration is additive, but an older binary does not understand the
reservation ledger. Rolling back therefore requires restoring the pre-upgrade
database rather than starting the old binary against the migrated database.

CI or an operator can run the opt-in two-account R2 smoke test with
`CF_R2_SMOKE=1`. Provide `CF_R2_SMOKE_ACCOUNT_1_ID`,
`CF_R2_SMOKE_ACCOUNT_1_ACCESS_KEY_ID`,
`CF_R2_SMOKE_ACCOUNT_1_SECRET_ACCESS_KEY`, and
`CF_R2_SMOKE_ACCOUNT_1_BUCKET`, plus the corresponding `_2_` variables. The
test uses a unique `cf-r2-manager-smoke/` prefix and removes objects and
multipart uploads before returning.
