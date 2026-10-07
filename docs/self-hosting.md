# self-hosting sofar

sofar is one person's budget. It runs as one container next to Postgres, behind a TLS reverse proxy you control. This page is how to install it, keep it safe, back it up, upgrade it and get back in when something goes wrong.

## install

You need Docker Compose, a domain that points at the host, and a reverse proxy that terminates TLS (examples below).

1. Copy `.env.example` to `.env` and keep it private.
2. Make **independent** random secrets, one command per secret:
   - `SOFAR_ENCRYPTION_KEY`: 32 random bytes in base64 (`node -e "console.log(require('crypto').randomBytes(32).toString('base64'))"`).
   - `SOFAR_SETUP_KEY`: at least 24 random characters (the same command with `'base64url'`).
   - `POSTGRES_PASSWORD`: URL-safe random characters (the same `'base64url'` command), because Compose puts it in `DATABASE_URL`.
3. Set `SOFAR_ORIGIN` to the exact public https address with no trailing slash, and `TZ` (or `SOFAR_HOME_TZ`) to the time zone you budget in. Dates from banks are calendar dates and every calculation uses this zone.
4. Make Web Push keys: `docker compose run --rm --no-deps app vapid`. Put both keys in `.env` and set `VAPID_SUBJECT` to a `mailto:` address. Keep the private key stable.
5. `docker compose up -d --build`. Migrations run on start. `GET /readyz` answers once the database is reachable and migrated.
6. Open your https address. Create the owner login with `SOFAR_SETUP_KEY` (a password of at least 12 characters). The setup route cannot create a second user. You can remove the setup key from the environment afterwards.
7. Settings, security: add a passkey or an authenticator app, and save the recovery codes it shows once.
8. Accounts: paste a SimpleFIN setup token (from [SimpleFIN Bridge](https://bridge.simplefin.org)). sofar claims it and keeps the resulting access URL sealed in the database. Do not put SimpleFIN credentials in `.env`.

Plain http is refused in production. For local trials set `SOFAR_ENV=development`, `SOFAR_ORIGIN=http://localhost:8080` and `TRUST_PROXY=false`.

## tls and reverse proxy

The backend listens on `127.0.0.1:8080` by default (`SOFAR_BIND` in Compose). The proxy must be the outermost hop, must overwrite `X-Forwarded-Proto` and `X-Forwarded-For`, and the sofar port must not be reachable from the internet. Set `TRUST_PROXY=true` only when traffic really comes through your proxy.

**Caddy** (`Caddyfile.example`):

```
money.example.com {
  reverse_proxy 127.0.0.1:8080
}
```

**nginx**:

```nginx
server {
  listen 443 ssl http2;
  server_name money.example.com;
  # ssl_certificate / ssl_certificate_key from your certificate tool

  client_max_body_size 450m;          # restoring a large backup posts the whole file
  location / {
    proxy_pass http://127.0.0.1:8080;
    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_set_header X-Forwarded-For $remote_addr;   # overwrite, never append a client's value
    proxy_http_version 1.1;
    proxy_set_header Connection "";
    proxy_buffering off;              # the live event stream
  }
}
```

**A proxy on another machine** (for example over Tailscale or NetBird): set `SOFAR_BIND` to an address the proxy can reach (the VPN address, or `0.0.0.0`) **and** set `TRUSTED_PROXIES` to the proxy's address or range (`100.100.63.10`, or a CIDR). Only those addresses can then vouch for https or supply the caller's address; anyone else who reaches the port is treated as a plain http client and refused. Docker's own rules bypass `ufw` for published ports, so never publish on `0.0.0.0` without `TRUSTED_PROXIES`, and check from outside your network that the port is closed.

## what to keep safe

- **The database.** Back it up two ways: sofar's own encrypted backup (below) and a Postgres dump on your schedule.
- **`SOFAR_ENCRYPTION_KEY`.** It seals the bank access URL, authenticator secrets, webhook and storage secrets, the saved backup passphrase and, if you turn it on, receipt files. A restore without it keeps your numbers but not those secrets. Store it somewhere other than the server, for example a password manager.
- **The backup passphrase.** There is no way to open a backup without it.

## backup and restore

**sofar's backup** is one file: every table you own, in one consistent snapshot, encrypted with AES-256-GCM under a key derived from your passphrase with argon2id. Settings, backup, download needs a fresh password confirmation. Or set a schedule (daily or weekly at 03:30 home time) to a folder, a WebDAV share or an S3-compatible bucket. The archive is encrypted before it leaves the server, and the schedule keeps the newest N.

Not in it, by design: the login, sessions, tokens, passkeys, the job queue, the audit logs and the exchange-rate cache. They belong to one installation or are fetched again.

**Restore** goes into an empty instance of the same version:

1. Start a fresh instance (migrations run on start) and create the owner login.
2. Settings, backup, restore. Choose the file, give the passphrase, confirm your password.
3. sofar refuses if the instance already has accounts, transactions or events. Wipe first if that is what you want.
4. It checks the restored data against the fingerprint stored in the archive and keeps nothing if they differ, then rebuilds every month.

Then add your passkeys and tokens again and reconnect SimpleFIN if the access URL could not be opened (a different `SOFAR_ENCRYPTION_KEY`).

**A Postgres dump** works the usual way (`pg_dump -Fc` and `pg_restore` into an empty database of the same schema version). Take one before every upgrade.

Try a restore into a scratch instance once a quarter. A backup you have not restored is a guess.

## encryption at rest

sofar seals its secrets itself. Everything else sits in Postgres as plain data, so protect the disk:

1. **Encrypt the volume.** Put the Postgres data directory on an encrypted volume: LUKS or dm-crypt on Linux, FileVault or encrypted APFS on a Mac, BitLocker on Windows, or your cloud provider's encrypted disks. This covers the whole database, the logs and any backups written to the same disk.
2. **Keep backups off the server.** Use the scheduled backup to another machine or bucket.
3. **Seal receipt files (optional).** `SOFAR_ENCRYPT_FILES=true` seals new receipt photos and PDFs with `SOFAR_ENCRYPTION_KEY` before they are stored. Files stored before it was on still read. Lose the key and sealed files cannot be opened.

Raw bank responses are not kept, so there is no payload to seal.

## upgrade

1. Take a backup (sofar's, and a `pg_dump`).
2. `git pull` (or pull the new image), then `docker compose up -d --build`. Migrations run on start and are applied once each, in order.
3. If the release notes say the budget engine changed (`engine_version` goes up), run `docker compose run --rm app recompute --all`. It prints which months changed and why; the numbers change only through documented causes, and the explain screen shows each.
4. Check `GET /readyz` and the home screen.

## rollback

Migrations go forward only. To go back, restore the pre-upgrade `pg_dump` into a fresh database and start the previous version against it, or restore sofar's backup into a fresh instance of the previous version (a backup restores only into the same schema version). Do not run an older binary against a newer schema.

## lost authenticator or passkey

- **You have a recovery code:** sign in with your password and one code (each works once). Then add a new passkey or authenticator and make new codes.
- **You have no recovery code:** this is a server-owner procedure, not a public bypass. With database access, clear the second factor and drop the sessions, then sign in with the password and enroll again:

```sql
UPDATE users SET totp_secret = NULL, totp_pending = NULL, totp_last_step = 0;
DELETE FROM passkeys;
DELETE FROM sessions;
```

- **You lost the password:** there is no reset. Restore from a backup into a fresh instance and create a new login.
- **A device was lost or stolen:** Settings, security, sessions, revoke it, or use the panic lock to revoke every session at once. Revoke any API token that device could have held.

## api tokens and the command line

Make a token in settings (it needs your password). Then:

```bash
export SOFAR_URL=http://127.0.0.1:8080
export SOFAR_TOKEN_FILE=~/.sofar-token
sofar api GET /api/v1/glance
```

Tokens never reach the export, backup, wipe, token, session, passkey or sign-in routes; those need a browser session and your password.

## checking on it

- `/healthz` (alive) and `/readyz` (database reachable and migrated) for your uptime checker.
- Settings, diagnostics downloads a redacted bundle (versions, counts, job health, short error classes; no amounts, descriptions or credentials) to attach to a bug report.
- `/metrics` (Prometheus) is served to callers on the same machine (a scraper on loopback) and to signed-in users, never to the internet.
