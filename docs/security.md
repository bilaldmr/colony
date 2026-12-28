# Security

Colony assumes the host will one day be breached, or its disk, backups or an
operator's account will leak, and keeps what that gives away small.

## The boundary is the codebase

Every site of a codebase runs in the same containers and the same PHP
processes, so those containers hold every secret of every site in the
codebase. Code execution in one site reaches the others in the same codebase.
That is what multisite is, and no setting changes it. Different codebases are
walled off from each other: their own database user, their own file
directories, their own secrets.

**Put a site with sensitive data, or one you trust less, in its own codebase.**

## What a leak gives away

| What leaks | What it gives |
| --- | --- |
| `/srv/colony` (disk, snapshot, volume copy) | Public and private files. **Not** backups (age-encrypted, the identity is off the host), **not** secrets (Swarm secrets are in the encrypted Raft log and reach containers on tmpfs only), **not** database passwords. |
| `/etc/colony/config.yaml` | Base domain, ACME email, engine, backup public keys. Nothing secret. |
| A non-root account on the host | What that user's role allows through the agent, every step audited. Without a role group: nothing. `db_root`, the Docker socket, `private/` and `backups/` are closed to them. Keep operators out of the `docker` group; it is root. |
| One site (code execution) | That codebase: its sites' databases, files and secrets. Not the other codebases, not the registry beyond its read-only tables, not backups. |
| Root on the host | Everything on that host. [Hardening](hardening.md) is about not getting there. |

## What Colony does

- **No secrets on disk in the clear.** The database root password is
  `/etc/colony/db_root` (0400, root). Codebase database passwords, hash salts
  and application secrets are Swarm secrets.
- **Encrypted backups.** Archives are sealed with
  [age](https://age-encryption.org) to the `--backup-recipient` public keys,
  post-quantum ones (`age-keygen -pq`): a copy stolen today stays sealed later.
  Restore needs `--identity`, which you bring for the restore and do not leave
  on the host. With `backup_s3` or `backup_azure` the archives leave the host;
  give the host write-and-read access only, and turn on versioning or
  immutability.
- **Pinned images, verified database TLS.** Deploys pin the image digest; with
  a managed database and `--db-ca-file`, every connection checks the server's
  certificate.
- **Roles instead of root.** Operators run colony through `colony-agent`
  as `colony-viewer`, `colony-ops` or `colony-admin`; the agent checks the
  role per command and writes every request to `/var/log/colony/audit.log`
  and its journal. Commands nobody classified need admin.
- **Root-only host files.** `backups/` (0700), `traefik/dynamic/` (routing,
  0755 root), `dbsock/` and `private/` (2770, `www-data`) are closed to other
  accounts.
- **Application secrets in one place.** `colony secret set|list|rm` keeps
  third-party credentials as Swarm secrets, scoped to a site or a codebase.
  `colony secret list` is the inventory you need when a provider asks you to
  rotate everything: where each secret belongs and when it was last set.
  `set` on an existing name rotates it without downtime.
- **Least privilege in the database.** One user per codebase, granted only its
  sites' databases; the drop-in reads the registry with a read-only user.
- **No database port.** The database listens on its unix socket and the
  `colony-db` overlay only.

## After a provider or host incident

1. `colony secret list`: every third-party credential, where it is used.
   Rotate each at the provider, then `colony secret set` the new value.
2. Rotate the backup identity if it might have leaked: `colony init
   --backup-recipient <new key>` (re-run; on Kubernetes, `backupRecipients`
   in the values and `helm upgrade`), and re-encrypt or retire old archives.
3. Codebase database passwords and hash salts: re-create the codebase's
   secrets (rotation commands are planned).

See [hardening](hardening.md) for the host itself: SSH, sudo, the Docker
socket, logging.
