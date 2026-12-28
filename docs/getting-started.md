# Getting started

## Host requirements

Preparing the VM on a plain server, AWS, Google Cloud or Azure:
[installing](install.md).

- Linux with Docker Engine (Swarm is initialised for you if the node is not in
  one yet). Colony runs on a Swarm manager, next to the database (MariaDB or
  PostgreSQL).
- Ports 80 and 443 free (Traefik publishes them in host mode).
- Go (see `go.mod`) to build the binary, or a binary built elsewhere.
- Root for `colony init`: it creates the groups, `/srv/colony`,
  `/etc/colony` and the `colony-agent` systemd unit.

## Who may run what

`colony init` installs `colony-agent`, a root service that runs colony
commands for non-root users according to their role. Run as a normal user,
`colony` sends the command to the agent over `/run/colony/agent.sock`. The
kernel tells the agent who is asking (`SO_PEERCRED`), so no one can pretend to
be someone else.

| Role (group) | May run |
| --- | --- |
| `colony-viewer` | `site list/info`, `codebase list`, `domain list`, `secret list` |
| `colony-ops` | the above, plus `site create`, `domain add/remove`, `codebase add`, `deploy`, `backup` |
| `colony-admin` | everything: `site delete`, `site copy`, `restore`, `drush`, `wp`, `app`, `secret set/rm`, `codebase remove` |

```sh
sudo usermod -aG colony,colony-ops alice     # log out and in afterwards
```

Every command, allowed or denied, is written to `/var/log/colony/audit.log`
and to the agent's journal (`journalctl -u colony-agent`). Root runs colony
directly, also audited. No one needs the `docker` group, and no one should be
in it: it is root on the host. See [security](security.md).

If the host has several IP addresses, run `docker swarm init --advertise-addr
<ip>` yourself first: `colony init` has no `--advertise-addr` flag and would
initialise the Swarm with Docker's default choice.

## DNS

One wildcard record is enough: `*.example.com` pointing at the host. Every site
gets `<site>.example.com` as its primary domain.

## Init

```sh
age-keygen -pq -o colony-backup.key    # on your machine, NOT on the server; -pq: post-quantum
sudo colony init --base-domain example.com --acme-email you@example.com \
  --backup-recipient age1pq1...         # the public key age-keygen printed
```

Safe to re-run. It creates the Swarm networks and secrets, deploys the base
stack (Traefik v3 and the database as service `db`) as stack `colony`, creates
the registry database and writes the stack file to `/srv/colony/stack.yml` for
you to read. Flags: `--db`, `--dns-provider`, `--data-dir`, `--trusted-proxy`,
`--db-*` for a managed database (below) and `--backup-recipient` (repeatable;
required the first time, kept on re-runs).

Backups are encrypted to the `--backup-recipient` keys. The matching identity
(`colony-backup.key`) must stay off the server: a leaked `backups/` directory
is then unreadable. You bring the identity only when you restore.

`--db mariadb` (the default, MariaDB 11.8) or `--db postgres` (PostgreSQL 18)
picks the database engine; the exact tags are in `internal/kernel/images.yaml`.
The choice is stored in the config and fixed: re-running `init` with another
`--db` is refused, and backups restore only into a colony of the same engine.
Your image needs `pdo_mysql` or `pdo_pgsql` to match.

Back up `/etc/colony/db_root` (the database root password) and your age
identity somewhere safe, off the server
(see [things that bite](things-that-bite.md)).

### Managed database (RDS, Cloud SQL, Azure Database)

With `--db-host`, Colony uses a database server you run elsewhere instead of
the `db` service; the stack then has no database, volume or root secret.
PostgreSQL is the tested choice; MariaDB servers (RDS for MariaDB) work too.

```sh
sudo install -m 0400 /dev/stdin /etc/colony/db_root <<<"$ADMIN_PASSWORD"
sudo colony init --base-domain example.com --acme-email you@example.com \
  --backup-recipient age1pq1... --db postgres \
  --db-host colony.abc123.eu-central-1.rds.amazonaws.com \
  --db-user colony_admin --db-ca-file /etc/colony/rds-ca.pem
```

- `--db-port` defaults to the engine's (5432/3306), `--db-user` to
  `postgres`/`root`. `db_root` holds that user's password; you write it,
  Colony never sets it.
- The user needs `CREATEDB` and `CREATEROLE` (PostgreSQL), or `CREATE`,
  `DROP`, `CREATE USER` and `GRANT OPTION` on `*.*` (MariaDB). No superuser:
  the RDS master user, or an Azure/Cloud SQL admin, is enough.
- `--db-ca-file` is the provider's CA bundle (RDS `global-bundle.pem`, Cloud
  SQL `server-ca.pem`, Azure `DigiCertGlobalRootG2`). With it, the CLI, the
  sites and the dump jobs verify the server's certificate and name; without
  it, TLS is used when the server offers it, unverified.
- `--db-image` is the client image of backup and restore jobs (default: the
  stack's, from `internal/kernel/images.yaml`). Match the server's major version
  or newer: `pg_dump` refuses a newer server.
- The settings are kept on re-runs. Moving between the stack database and a
  managed one is refused, like changing `--db`.

**No password at all: RDS IAM (PostgreSQL).** With `--db-auth aws-iam` the
admin signs in with tokens signed by the instance role, valid 15 minutes,
made per connection and per backup job. There is no `db_root`; a stolen token
expires, and taking the role away in IAM cuts access.

```sh
# once, as the master user: the admin may sign in with IAM
psql "host=$RDS_HOST user=postgres sslmode=verify-full sslrootcert=rds-ca.pem" \
  -c 'CREATE ROLE colony_admin LOGIN CREATEDB CREATEROLE' -c 'GRANT rds_iam TO colony_admin'
sudo colony init ... --db postgres --db-host $RDS_HOST --db-user colony_admin \
  --db-ca-file /etc/colony/rds-ca.pem --db-auth aws-iam
```

The instance role needs `rds-db:connect` on
`arn:aws:rds-db:<region>:<account>:dbuser:<DbiResourceId>/colony_admin`, and
the instance must turn on IAM database authentication. The region comes from
the RDS host name (or `AWS_REGION`); credentials from the usual AWS chain
(instance role first on EC2). `--db-ca-file` is required: a token must not
cross unverified TLS. Re-running `init` with `--db-auth aws-iam` on a colony
that had a password removes the `colony_db_root` secret; remove `db_root` and
change the password at RDS yourself. The sites keep their own database
passwords (Swarm secrets).

## First codebase and site

Bring a Drupal image (WordPress: [below](#wordpress)) that meets the
[image contract](architecture.md#image-contract), here `my-drupal:1`:

```sh
colony codebase add default --image my-drupal:1
colony site create blog
colony site list
colony drush blog -- status
```

`codebase add` takes `--port` (80), `--docroot` (`/var/www/html/web`) and
`--cron-interval` (15m). A codebase gets a web service, `colony-cb-<name>`,
and a cron service, `colony-cron-<name>`. The image must be available on the
node (local build, or pushed to a registry the node can pull from).

**Private registry.** Colony pulls with root's Docker credentials
(`/root/.docker/config.json`): `sudo docker login registry.example.com`, or a
credential helper that renews tokens by itself:

| Registry | Helper (`credHelpers` in config.json) |
| --- | --- |
| Amazon ECR | `docker-credential-ecr-login` (instance role) |
| Google Artifact Registry | `docker-credential-gcr` (VM service account) |
| Azure Container Registry | `docker-credential-acr-env` (managed identity) |

```json
{ "credHelpers": { "123456789012.dkr.ecr.eu-central-1.amazonaws.com": "ecr-login" } }
```

Each `codebase add`, `deploy` and job sends the registry's credentials with
the service, so every node can pull, and pins the image to its digest.

`site create` takes `--codebase`, `--profile`, `--existing-config`. If it is
interrupted, run it again: it resumes. Admin password is printed once; use
`colony drush blog -- uli` afterwards.

### WordPress

A codebase runs Drupal, WordPress or .NET, chosen at its first `codebase add`
and fixed afterwards. Bring an image that meets the
[WordPress image contract](architecture.md#image-contract):

```sh
colony codebase add press --runtime wordpress --image my-wordpress:1
colony site create blog --codebase press    # wp core install; admin password printed once
colony wp blog -- plugin list               # colony drush refuses a WordPress site, and the other way round
colony deploy press --image my-wordpress:2  # wp core update-db and cache flush on every site
```

Domains, backups, restore (`--as` too), secrets and roles work as for
Drupal. Uploads have the same URL on every site
(`/wp-content/uploads/...`). WordPress needs MariaDB (not `--db postgres`),
and `deploy --maintenance` is Drupal only; see
[things that bite](things-that-bite.md#wordpress).

### .NET

An ASP.NET Core application that links the Colony library runs many sites
the same way; see the [.NET image contract](architecture.md#image-contract):

```sh
colony codebase add shop --runtime dotnet --image my-app:1
colony site create store --codebase shop    # colony-app install
colony app store -- migrate                 # any verb the application defines
colony deploy shop --image my-app:2         # colony-app migrate on every site
```

Public files are `/files/...` on every site. MariaDB and PostgreSQL both
work; `deploy --maintenance` is Drupal only.

## Custom domains

```sh
colony domain add blog www.blog.example.org
colony domain list blog
colony domain remove www.blog.example.org   # primary domains cannot be removed
```

Point the DNS record at the host first (HTTP-01 needs it to reach Traefik).
No service restarts: Colony rewrites `colony.yml`, Traefik picks it up, and the
Drupal side reads the registry (cached up to 30 seconds).

## Deploy, backup, restore

```sh
colony deploy default --image my-drupal:2 --skip-config [--batch 4] [--maintenance]
colony backup blog                  # prints /srv/colony/backups/blog/<ts>.tar.gz.age
colony backup --all                 # every active site; for a timer
colony restore blog <archive> --identity colony-backup.key [--as blog2]
colony site delete blog [--yes] [--no-backup]
```

Without `--skip-config`, `deploy` runs `drush deploy` per site, which imports
configuration: that needs the config committed in the image (in
`../config/sync` from the docroot unless your `settings.php` sets
`config_sync_directory`) and sites installed with `site create
--existing-config`. For an image without committed config, use
`--skip-config`, which runs `drush updatedb -y` and `drush cache:rebuild`
instead.

Read [things that bite](things-that-bite.md) before your first `deploy`.

### Staging

A staging environment is a second codebase on the same colony, running
the image under test, with copies of the live sites:

```sh
colony codebase add stage --image my-drupal:2
colony site copy blog blog-stage --codebase stage   # https://blog-stage.<base-domain>
# test; refresh from live whenever needed:
colony site copy blog blog-stage
# good: roll the image to live
colony deploy default --image my-drupal:2
```

`site copy` copies the database, files and private files straight from the
live site (no archive, so no age key on the host). A new target gets only
its primary domain; a live target keeps its domains and is backed up first,
so copying content back (`colony site copy blog-stage blog`) is safe to
undo with `restore`. Both codebases must run the same runtime. The copy
shares the live site's content and users, private data included: treat the
staging domains as production, or put them behind access control.

### Clone, then switch

```sh
colony restore blog <archive> --as blog-next --identity colony-backup.key
colony deploy ...                              # or work on blog-next
colony domain move www.blog.example.com blog-next
```

Content links files as `/sites/default/files/...` on every site, so the clone
needs no URL rewriting. `domain move` works on non-primary domains; give a
site its public domain with `domain add` and keep the primary for admin.

### Site files in a bucket

Public files can live in an S3-compatible bucket, mounted with
[rclone](https://rclone.org) on `/srv/colony/files`. Colony needs no setting:
it only sees a directory. `/etc/colony/rclone.conf` (root, 0400):

```ini
[colony]
type = s3
provider = AWS            # or Cloudflare, Hetzner, Other...
endpoint = https://s3.eu-central-1.amazonaws.com
access_key_id = ...
secret_access_key = ...
```

`/etc/systemd/system/colony-files.service`, started before Docker:

```ini
[Unit]
Description=Colony site files in a bucket
Wants=network-online.target
After=network-online.target
Before=docker.service

[Service]
Type=notify
ExecStartPre=/bin/mkdir -p /srv/colony/files
ExecStart=/usr/bin/rclone mount colony:my-colony-files /srv/colony/files \
  --config /etc/colony/rclone.conf --allow-other --uid 33 --gid 33 --umask 002 \
  --dir-perms 2775 --file-perms 0664 --vfs-cache-mode writes \
  --cache-dir /var/cache/colony-files
ExecStop=/bin/fusermount3 -u /srv/colony/files
Restart=on-failure

[Install]
WantedBy=multi-user.target
```

To move existing files: stop the codebases
(`docker service scale colony-cb-<cb>=0 colony-cron-<cb>=0`),
`rclone copy /srv/colony/files colony:my-colony-files`, move the old directory
away, start the unit, scale back up. Read
[things that bite](things-that-bite.md#a-bucket-mount-must-not-cache-reads)
first. Private files stay on the host.

### Backups in a bucket

Archives can go to an S3-compatible bucket (AWS S3, Cloudflare R2, Hetzner,
Backblaze B2...) instead of the host. Add to `/etc/colony/config.yaml`:

```yaml
backup_s3:
  endpoint: https://s3.eu-central-1.amazonaws.com
  region: eu-central-1   # optional for most providers
  bucket: my-colony-backups
  prefix: prod           # optional key prefix
```

and the keys to `/etc/colony/s3_credentials` (root, mode 0400; without it
`AWS_ACCESS_KEY_ID`/`AWS_SECRET_ACCESS_KEY` or the instance role are used):

```ini
[default]
aws_access_key_id = ...
aws_secret_access_key = ...
```

`colony backup` then prints `s3://<bucket>/<prefix>/<site>/<ts>.tar.gz.age`,
and `colony restore` takes that reference (or a downloaded local file).
Give the keys `s3:PutObject` and `s3:GetObject` on the objects and
`s3:ListBucket` on the bucket (to see that a name is free; it cannot
delete) only, and turn on versioning
or object lock: whoever takes the host can then not destroy the backups, and
cannot open them either (the age key is not on the host). Google Cloud
Storage works through its S3 endpoint (`https://storage.googleapis.com`, HMAC
keys).

For Azure Blob Storage, use `backup_azure` instead (one of the two):

```yaml
backup_azure:
  account: mycolonybackups
  container: backups
  prefix: prod           # optional
```

The VM's managed identity is used; give it "Storage Blob Data Contributor" on
the container only. Or put the account key in `/etc/colony/azure_key` (root,
mode 0400) or `AZURE_STORAGE_KEY`. References are
`azblob://<container>/<prefix>/<site>/<ts>.tar.gz.age`. Turn on soft delete
or an immutability policy for the same reason as above.

### Nightly backups

`/etc/systemd/system/colony-backup.service` and `.timer`, then
`systemctl enable --now colony-backup.timer`:

```ini
[Unit]
Description=Colony backups
After=docker.service

[Service]
Type=oneshot
ExecStart=/usr/local/bin/colony backup --all
```

```ini
[Unit]
Description=Colony backups, nightly

[Timer]
OnCalendar=*-*-* 03:00
RandomizedDelaySec=30m
Persistent=true

[Install]
WantedBy=timers.target
```

`--all` goes on past a failed site, names it on stderr and exits 1:
`systemctl --failed` and the journal show it; wire `OnFailure=` to your
alerting. Colony deletes no archives. In a bucket, expire them with a lifecycle
rule (S3: expiration on the prefix, plus noncurrent-version expiration with
versioning on; Azure: a lifecycle management policy). On the host,
`ExecStartPost=/usr/bin/find /srv/colony/backups -name '*.age' -mtime +14 -delete`.

## Application secrets

Third-party credentials (payment, SMTP, OAuth, search) belong in
`colony secret`, not in files, the database or exported config:

```sh
printf '%s' "$STRIPE_KEY" | colony secret set STRIPE_KEY --site shop
printf '%s' "$SMTP_PASS"  | colony secret set SMTP_PASS --codebase default
colony secret list                  # where each secret belongs and when it was set; never values
colony secret rm STRIPE_KEY --site shop
```

Read them in `settings.php`, after the drop-in:

```php
$config['smtp.settings']['smtp_password'] = colony_app_secret('SMTP_PASS');
```

A site's secret wins over the codebase's secret of the same name. `set` on an
existing name rotates it: the services roll onto the new value without
downtime and the old version is removed. Secrets are not in backups, and
`site delete` removes a site's secrets.

## DNS-01 (hosts behind a proxy)

If a proxy such as Cloudflare terminates TLS in front of the host, HTTP-01
cannot validate. v1 supports DNS-01 with **Cloudflare only**:

```sh
printf '%s' "$CF_API_TOKEN" | docker secret create colony_dns_token -
colony init --base-domain example.com --acme-email you@example.com --dns-provider cloudflare
```

The token needs `Zone:DNS:Edit`. Certificates are still issued per host.

## A CDN in front (CloudFront, Cloudflare)

Traefik replaces `X-Forwarded-For` from unknown senders, so behind a CDN
every request seems to come from the CDN: flood control locks out
everyone at once, and logs show edge addresses. Name the CDN's ranges, and
Traefik keeps the header from them and the drop-in believes them:

```sh
# CloudFront's origin-facing ranges
ranges=$(curl -fsS https://ip-ranges.amazonaws.com/ip-ranges.json \
  | jq -r '.prefixes[], .ipv6_prefixes[] | select(.service == "CLOUDFRONT_ORIGIN_FACING") | .ip_prefix // .ipv6_prefix' \
  | paste -sd, -)
sudo colony init ... --trusted-proxy "$ranges"
```

Then `colony codebase add` once per codebase (with its flags) so the services
get the list. Re-runs of init keep it; `--trusted-proxy ''` clears it. The
ranges change now and then: refresh them with the same commands. Drupal uses
the visitor's address from then on; WordPress core and the .NET library do
not read `X-Forwarded-For` (plugins and `UseForwardedHeaders` can).
