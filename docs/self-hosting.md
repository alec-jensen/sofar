# self-hosting sofar

sofar is one person's budget. It runs as one container next to Postgres. This page is what to keep safe and how.

## what to back up

- **The database.** Either a Postgres dump on your own schedule, or sofar's own backup (settings, backup). sofar's backup is one encrypted file; restore it into an empty instance of the same version.
- **`SOFAR_ENCRYPTION_KEY`.** It seals the bank access URL, the totp secret, webhook and storage secrets and, if you turn it on, receipt files. Without it a restore keeps your numbers but not those secrets. Store it somewhere other than the server, for example a password manager.
- **The backup passphrase.** There is no way to recover a backup without it.

## encryption at rest

sofar seals its secrets itself. Everything else sits in Postgres as plain data, so protect the disk:

1. **Encrypt the volume.** Put the Postgres data directory on an encrypted volume: LUKS or dm-crypt on Linux, FileVault or an encrypted APFS volume on a Mac, BitLocker on Windows, or your cloud provider's encrypted disks. This covers the whole database, the logs and any backups written to the same disk.
2. **Keep backups off the server.** Use the scheduled backup to another machine, a WebDAV share or an S3-compatible bucket. The archive is encrypted before it leaves the server.
3. **Turn on file sealing (optional).** `SOFAR_ENCRYPT_FILES=true` seals receipt photos and PDFs with `SOFAR_ENCRYPTION_KEY` before they are stored. Files stored before it was on still read. Lose the key and sealed files cannot be opened.

Raw bank responses are not kept, so there is no payload to seal.

## restore

1. Start a fresh instance at the same version (migrations run on start) and create the owner login.
2. Settings, backup, restore. Choose the file, give the passphrase, confirm your password.
3. sofar refuses if the instance already has transactions, accounts or events. Wipe first if that is what you want.
4. It checks the restored data against the archive's fingerprint, then rebuilds every month from it.

## api tokens and the command line

Make a token in settings (it needs your password). Then:

```bash
export SOFAR_URL=http://127.0.0.1:8080
export SOFAR_TOKEN_FILE=~/.sofar-token
sofar api GET /api/v1/glance
```

Tokens never reach the export, backup, wipe, token, session, passkey or sign-in routes; those need a browser session and your password.
