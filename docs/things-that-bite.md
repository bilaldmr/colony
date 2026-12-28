# Things that bite

## The deploy window

`colony deploy` updates the service image first (start-first, with rollback if
the new task is unhealthy), then runs `drush deploy` per site. Until a site's
`drush deploy` finishes, it runs new code on its old schema. Pass
`--maintenance` to put each site in maintenance mode while it deploys. Whether
the window is acceptable is your call per release.

The sites of one batch (`--batch`, default 4) deploy concurrently: their drush
jobs run at the same time and share the node's CPU and memory.

## `drush deploy` needs committed config

`drush deploy` runs the update hooks and then imports configuration. That only
works if the image contains the exported config (`config_sync_directory`,
`../config/sync` by default) and the sites were installed from it with
`site create --existing-config`. Otherwise the import fails, or replaces the
site's configuration. Use `colony deploy --skip-config` (`drush updatedb` and
`cache:rebuild` only) for images without committed config.

## WordPress

- **MariaDB only.** WordPress does not run on PostgreSQL; `codebase add
  --runtime wordpress` is refused on a `--db postgres` colony.
- **No maintenance mode from Colony.** `wp maintenance-mode` writes
  `.maintenance` into the job's own container, not the web service's, so
  `deploy --maintenance` refuses a WordPress codebase.
- **Content holds absolute URLs.** WordPress writes
  `https://<host>/wp-content/uploads/...` into posts. The path is the same
  on every site, but a clone (`restore --as`) or a moved domain still links
  the old host until you `colony wp <site> -- search-replace`.
- **A managed database's certificate is not verified.** `wpdb` takes no CA
  bundle: with `--db-ca-file` the sites connect over TLS
  (`MYSQL_CLIENT_FLAGS`) without checking the server's certificate; the
  registry connection does check it. A `wp-content/db.php` with
  `mysqli_ssl_set` closes the gap.
- **Plugins and themes come with the image.** The drop-in sets
  `DISALLOW_FILE_MODS`: no installs or updates from the admin, no automatic
  updates. Update the image and `colony deploy`.
- **`wp-config.php` constants win.** The drop-in defines only what is not
  defined yet; a `DB_NAME` set before the `require` points every site at
  one database.

## .NET

- **Your application keeps the sites apart.** The library tells each
  request which site it serves; anything process-wide (a static cache, a
  singleton `DbContext` options, one data protection key ring) is shared
  by every site unless you key it by `ColonySite.Name` or `Key`.
- **The data protection key ring is per container.** ASP.NET Core keeps it
  in the container by default: cookies and antiforgery tokens stop working
  when the task restarts or a deploy replaces it. Persist it per site
  (under `ColonySite.PrivatePath`, for example).
- **No maintenance mode from Colony.** `deploy --maintenance` refuses a
  .NET codebase; make `migrate` safe to run while sites serve requests.

## Apache keep-alive stalls behind Traefik

Browsers fetch a page's assets over HTTP/2 at once, and Traefik opens a
connection to the container for each. An Apache prefork with few workers
(`MaxRequestWorkers 8`, say) then keeps every worker idle on a keep-alive
connection Traefik will not reuse, until `KeepAliveTimeout` (5 s) frees it:
pages with many CSS/JS files take tens of seconds while `curl` is fast. Set
`KeepAlive Off` in the image (Traefik is the only client), turn on CSS/JS
aggregation, or give Apache more workers.

## Code rollback is not database rollback

If the image update fails, Swarm rolls the image back. Sites whose
`drush deploy` already ran keep their migrated database. Take
`colony backup` first when the release has update hooks you cannot undo.
`deploy` reports failed sites and exits non-zero.

## Lost `db_root` means lost root password

`/etc/colony/db_root` (root only, 0400) holds the database root password.
The Swarm secret cannot be read back. Lose the file and `colony init` refuses
to continue; you must restore it, or delete the secret and the
`colony_mariadb` (or `colony_postgres`) volume and start over. Back it up off
the host. `config.yaml` holds no secrets.

## Lost age identity means lost backups

Archives are encrypted to the `--backup-recipient` public keys. Without one of
the matching identities no one, you included, can restore them. Keep at least
two identities (for example two people, or one in a safe), both off the host.
Archives from before encryption (`.tar.gz`) still restore without `--identity`.

## The database engine is fixed after init

`--db` is chosen at the first `colony init` and stored in the config.
`init` refuses a different `--db` later, and `restore` refuses an archive of
the other engine. Moving a colony between MariaDB and PostgreSQL is not
supported; there is no conversion of dumps.

## Exported config is tied to the engine

Drupal's exported config lists the database driver module (`mysql` or
`pgsql`) in `core.extension`. `site create --existing-config` with config
exported on the other engine fails ("Unable to uninstall the PostgreSQL
module"). Export the config from a site on the colony's engine.

## A managed database

- The admin user becomes a member of each codebase's role on PostgreSQL
  (PostgreSQL 16 and later require it to create objects for a role). Codebase roles,
  and that membership, stay after `codebase remove`; drop them by hand if
  you will not add the codebase again.
- The CA file is read at `codebase add` and `deploy`: after the provider
  rotates its CA, replace the file and run `colony deploy` on each codebase.
  Each new CA becomes a Swarm config `colony_db_ca_<hash>`; old ones stay
  until you `docker config rm` them.
- MySQL servers (Cloud SQL for MySQL, Azure Database for MySQL) are untested:
  the jobs use `mariadb-dump`. Use PostgreSQL there.
- `db_root` is the managed admin's password: when you rotate it at the
  provider, write the new one to `/etc/colony/db_root` too (or use
  `--db-auth aws-iam` on RDS: no password).
- With `--db-auth aws-iam`, each backup or restore leaves one Swarm secret
  `colony_db_token_<random>` holding its token; the next DB job removes it.
  It has expired by then (15 minutes). A job that connects more than 15
  minutes after it started fails: the token is checked at connect only.

## Post-quantum backup keys

`init` takes only `age-keygen -pq` keys (`age1pq1...`). A colony set up with
older `age1...` keys keeps backing up to them, but a re-run of `init` refuses
them: pass `--backup-recipient age1pq1...` once. Restores of archives sealed
to old keys work with the old identity.

## Swarm secrets and configs are immutable

They cannot be updated in place. The settings drop-in config is named
`colony_settings_<hash of content>`; a changed drop-in becomes a new config. Do
not try to edit one by hand. `codebase add` and `deploy` move the services to
the config of the CLI that runs them. Old configs are never removed: clean them
up yourself with `docker config ls --filter name=colony_settings_` and
`docker config rm` (Docker refuses to remove one that is still in use).

## Each codebase sees only its own files

`/srv/colony/files/<codebase>` and `/srv/colony/private/<codebase>` are the
only directories a codebase's services mount; its sites' directories are
`<site>` inside them. `codebase add` creates both, `codebase remove` removes
them only if they are empty.

## Files on local disk mean single node

Sites' files are bind mounts under `/srv/colony`, and the registry's database is
pinned to the manager. A second node would not see them. Public files can live
in a bucket ([getting started](getting-started.md#site-files-in-a-bucket)),
mounted on every node; `private/`, `tmp/` and the database stay on the manager.
For more than one node, put `private/` and `tmp/` on NFS too; never `tmp/` in
the bucket (rclone's write-back would lose a file a second request reads).

## Temporary files are on the host

Drupal's temporary directory is `/srv/colony/tmp/<codebase>/<site>`, not the
container's `/tmp`: an upload and the request that uses it (a config import,
a locale import) may land on different tasks, and drush jobs see it too. The
cron loop deletes files older than a day; nothing is backed up. A colony from
before this needs `colony init` once (creates `tmp/`) and `colony codebase add`
per codebase (mounts it and creates each site's directory); until then its
sites keep using `/tmp`.

## A bucket mount must not cache reads

Mount the files bucket with `--vfs-cache-mode writes`, not `full`. With `full`,
a file read once (by a backup) and then deleted by Drupal stays listed, and
reading it fails with an I/O error: the next backup or restore stops. Seen on
rclone 1.75. Writes reach the bucket a few seconds after Drupal closes the
file (`--vfs-write-back`, 5s): a host that dies in that window loses them.

## `colony.yml` is generated

`/srv/colony/traefik/dynamic/colony.yml` is rewritten from the registry on
every site or domain change. Edits are lost. Put other Traefik config in
other files in that directory.

## Mutating commands share one lock

They take one global lock (`GET_LOCK('colony')` on MariaDB, an advisory lock on
PostgreSQL), so a CI run and a person cannot interleave. The second waits, then
fails with a timeout. A CI job killed mid-command releases the lock when its
connection drops, but may leave a site in `installing` or `failed`; re-run the
command to finish it.

## Leaked `colony-job-*` services

Every drush, backup and restore run is a `colony-job-<random>` service,
removed when the command ends. If `colony` is killed hard (`kill -9`, a lost
SSH session without a signal), the job can be left behind. List them with
`docker service ls --filter name=colony-job-` and remove them with
`docker service rm`.

## The admin password of `site create` is in the job spec

`site create` passes the new admin password to `drush site:install` on the
command line of its job. While the job runs, `docker service inspect` shows
it. Only root and `docker` group members can run that, and they control the
host anyway; change the password afterwards if that matters to you.

## Migrations must be idempotent

MariaDB DDL auto-commits, so a migration that fails halfway cannot be rolled
back and will run again from the start. Write every migration, for both
engines (`migrations/mariadb` and `migrations/postgres`), with
`IF NOT EXISTS` and similar guards. Every command runs the pending
migrations when it starts, so a new binary upgrades the registry by itself.

## Backups

Archives are encrypted with age to the backup recipients; the host has no key
that opens them. While a backup runs, the plain dump exists for a moment in
`/srv/colony/backups/.tmp-*` (mode 0770). Backups are local files unless
`backup_s3` sends them to a bucket; otherwise copy them off the host yourself.
In a bucket, an old archive's key is never reused, but colony never deletes
either: expire old archives with a lifecycle rule on the bucket. Application
secrets are not in archives. `colony restore` over an active site first takes a
backup of the current state and prints its path if the restore fails. Restoring
a site that was deleted re-creates it from `site.json` in the archive.

Archives are trusted input. `restore` runs the archive's `db.sql` as the
database root user (on PostgreSQL the session starts as the codebase role, but a
dump can `RESET ROLE`), so a crafted dump can do anything root can (other sites'
databases, the registry, users). Decompression is not size-limited either: a
crafted archive can fill the disk. Restore only archives you made, or inspect
them first.

## DNS-01 is Cloudflare only (v1)

`--dns-provider cloudflare` is the only supported provider, and the token
secret must be named `colony_dns_token`.

## First `colony init` can fail once

On a fresh volume, the database image initialises the database, then restarts
the server. `init` can connect in between and fail. Re-run it: it is safe to
re-run and continues where it stopped.

## `colony init` and multiple IPs

`init` calls Swarm init with defaults and has no `--advertise-addr`. If the
host has more than one address, run `docker swarm init --advertise-addr <ip>`
yourself before `colony init`.

## One file URL for every site

A site's public files are in `files/<codebase>/<site>/`, but their URL is
`/sites/default/files/...` on every site: a Traefik router per site rewrites
it to the site's directory, and the drop-in sets `file_public_base_url` to
match. A clone (`restore --as`) serves its own copy at the same URLs, and
`https://blog.example.com/sites/default/files/shop/logo.png` is a 404.

- URLs with the site name in them (`/sites/default/files/blog/x.png`, from
  before this change or typed into content) no longer work.
- Code still shares a container: PHP of one site can read another site's
  files of the same codebase. The codebase stays the trust boundary (see
  [Security](security.md)); put sites that must not see each other's files in
  different codebases.

## `domain move` takes up to 30 seconds for pages

`colony domain move` switches files at once (Traefik), but the drop-in caches
host-to-site lookups in APCu for 30 seconds. Between two sites of the same
codebase, pages can come from the old site for that long.

## Old drop-in configs pile up

Each Colony version whose drop-in differs creates a new Swarm config
`colony_settings_<hash>`; old ones stay, so a manual `docker service
rollback` can still find them. They are a few kilobytes each. Remove unused
ones with `docker config rm` (Swarm refuses configs still in use).

## A failed deploy rolls back by itself

When the new image's tasks do not become healthy, Swarm rolls the web
service back and the previous image keeps serving; `colony deploy` exits
non-zero saying so. `docker service ps --no-trunc colony-cb-<name>` shows why
the new tasks failed (often `settings.php` throwing before the drop-in).
