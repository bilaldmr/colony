# Architecture

## Request flow

```text
                    +---------- Swarm (stack "colony") -------------+
 client -> Traefik -+ router per codebase: Host(a) || Host(b) || ... |
           (file    |      |                                         |
           provider)|      v                                         |
                    |  colony-cb-<codebase>  (Drupal/WordPress/.NET) |
                    |      | the drop-in: host -> site lookup         |
                    |      v                                         |
                    |  db: colony (registry) + one DB per site       |
                    +------------------------------------------------+
 colony CLI (manager) -- Docker API --> services, jobs
                      -- SQL (unix socket) --> registry, CREATE DATABASE
                      -- writes --> /srv/colony/traefik/dynamic/colony.yml
```

1. Traefik matches the host in `colony.yml` and forwards to the codebase
   service.
2. `colony.settings.php` looks the host up in `colony.domains` (read-only DB
   user, PDO `mysql` or `pgsql` per `COLONY_DB_DRIVER`, result cached in APCu
   for 30 s). Unknown host: plain 404 before
   Drupal bootstraps. `/_colony/health` answers 200 before any lookup.
3. It sets `$databases` (`site_<name>`), `hash_salt` (sha256 of a per-codebase
   secret plus the site name), public path `sites/default/files/<site>`,
   private path `/var/www/private/<site>`, temporary path
   `/var/www/tmp/<site>`, `trusted_host_patterns` from the
   site's domains, and reverse-proxy settings (private ranges only).

Drush gets the host from `--uri` (WP-CLI from `--url`), so CLI runs use the
same lookup.

A WordPress codebase works the same way: `colony-wp-config.php`, required
from `wp-config.php`, defines `DB_*` (`site_<name>`), the eight keys and
salts (sha256 of the codebase secret, the site and the key name),
`WP_HOME`/`WP_SITEURL` from the request host, `WP_TEMP_DIR`, and an
`upload_dir` filter that keeps uploads in `wp-content/uploads/<site>`.

A .NET codebase has no drop-in: the application links the Colony library
(`runtimes/dotnet`), whose `UseColony()` middleware does the same lookup
(cached 30 s in memory) and hands each request a `ColonySite`: its
connection string (`site_<name>`), files, private and temporary paths, and
a 32-byte key (sha256 of the codebase secret and the site name).

## Runtimes

What differs between Drupal, WordPress and .NET is a table in
`internal/kernel/runtime.go`: the CLI (`drush`, `wp`, `colony-app`), the
public files directory, the drop-in's path (none for .NET), the default
docroot and port, the engines it runs on, and the CLI arguments of
install, update (deploy), cache clear, maintenance mode, cron and the
cron loop's host list. The modules ask a codebase for its runtime and
build commands from it; the Swarm adapter mounts the runtime's drop-in and
files directory and labels the services `colony.runtime` (a service without
the label is Drupal). The drop-ins live in `runtimes/<name>/`, each with its
own PHPUnit and PHPStan setup; `runtimes/dotnet` is a C# library with
xUnit tests and the .NET analyzers.

## Why a file provider and a drop-in

Traefik labels on the codebase service would be a second copy of the registry,
and would tie routing to Swarm. (They would not restart anything: Swarm replaces
tasks when a container label changes, not a service label.) Instead the registry
is the single source of truth, on Swarm and Kubernetes alike: `colony` renders
`colony.yml` (written atomically, never edited by hand) which Traefik watches,
and Drupal reads the same registry at request time. Classic
`sites.php` multisite was rejected: generated `sites/<name>/` directories
duplicate the registry and drift.

## Why jobs

Every drush run and install runs as a Swarm replicated job using the codebase's
image, secrets, networks and volumes. Backup and restore dump and load the
database in a job using the image of the base stack's `db` service, with the
root password secret and `/srv/colony/backups` mounted, pinned to the manager;
the files are archived and unpacked by the CLI itself. Jobs work without
`docker exec` into a particular container. Cost: a few seconds of startup per
command. Jobs are removed afterwards; the CLI streams their logs and returns the
exit code.

## Modules and ports

The CLI is a modular monolith with hexagonal architecture.

```text
cmd/colony/       driving adapter: cobra commands + composition root (wire.go)
internal/
  kernel/         names, Config, Runtime table, container contract, errs.Wrap, Locker port
  codebase/       module: Add, Remove, List
  site/           module: Create, Delete, List, Info, AddDomain, RemoveDomain, Exec (drush, wp, colony-app)
  deploy/         module: Deploy
  backup/         module: Backup, Restore, Copy (site copy)
  routing/        module: Sync (registry -> edge router, through the Publisher port)
  secret/         module: Set, Remove, List (application secrets)
  adapters/
    sqldb/        driven: repositories, lock, users and databases, migrations (MariaDB and PostgreSQL)
    dbdump/       driven: database dump, load and dump check per engine, run as DB jobs
    swarm/        driven: services, secrets, configs, jobs on Docker Swarm
    k8s/          driven: Deployments, Services, Secrets, ConfigMaps, Jobs on Kubernetes
    traefik/      driven: render and atomic write of colony.yml
    agecrypt/     driven: age encryption of backup archives
    localfs/      driven: site file trees, backup archives and scratch areas on the host disk
    s3store/      driven: backup archives in an S3-compatible bucket (minio-go)
    azstore/      driven: backup archives in an Azure Blob Storage container
    dockerauth/   driven: registry credentials from root's Docker config and credential helpers
    rdsauth/      driven: RDS IAM sign-in tokens for a managed PostgreSQL
stack/            embedded base stack template
deploy/helm/colony/  the Helm chart (Kubernetes): volume, RBAC, colony pod, Traefik, cluster-init job
runtimes/drupal/     embedded colony.settings.php, the Drupal drop-in
runtimes/wordpress/  embedded colony-wp-config.php, the WordPress drop-in
runtimes/dotnet/     the Colony library for ASP.NET Core (not embedded: the image links it)
```

Each module declares the interfaces it needs in its own `ports.go`, as the
consumer sees them. Modules talk to each other only through public services
(`site` gets codebase lookup and route sync from ports that `codebase.Service`
and `routing.Service` satisfy), never through another module's repository.

**Dependency rule:** dependencies point inward. Adapters import modules and
the kernel; modules import only the kernel and the standard library, never
adapters, cobra, Docker, or database driver packages. Wiring happens only in
`cmd/colony/wire.go`. CI checks the rule with `go list -deps`.

**Host rule:** modules other than the kernel do not touch the host. They do not
import `os`, `path/filepath`, `os/exec`, `syscall` or `net`; files, processes
and the network are reached through ports. Site trees and backup archives go
through a `Storage` port (`kernel.Scratch`, `TreeWriter`, `ArchiveWriter`; reads
are `io/fs.FS`), which `adapters/localfs` fills on the host disk; with
`backup_s3` or `backup_azure` set, `adapters/s3store` or `adapters/azstore`
takes the archives (scratch areas and site trees stay local). `make deps` checks
this rule too.

## Orchestrators: Swarm and Kubernetes

What a codebase's containers get is defined once, in
`internal/kernel/container.go`: the environment (`CodebaseEnv`, `DBEnv`),
the mounts by kind (`Mounts`: files, private, tmp of the codebase), the
secret and config names (`names.go`), the CA target, the health path, the
CLI user and the cron loop. Each adapter turns that into its own objects;
the CLI picks one from `config.yaml` (a `kubernetes` section means
Kubernetes, see [Kubernetes](kubernetes.md)):

| Port (module) | `adapters/swarm` | `adapters/k8s` |
| --- | --- | --- |
| `codebase.Orchestrator` | services `colony-cb-*`, `colony-cron-*` | Deployments `colony-cb-*` (+ Service) and `colony-cron-*` running `CronLoop` |
| `deploy.Images` | rolling update, start-first, rollback | rollout with `maxUnavailable: 0`; a rollout that does not finish is undone |
| `site.Runner`, `dbdump.Jobs` | replicated jobs | Jobs from the web pod template |
| `secret.Store`, codebase secrets | Swarm secrets (immutable, versioned) | Secrets projected at the same paths under `/run/secrets` |
| drop-in, CA | Swarm configs | ConfigMaps named after their content |
| `routing.Publisher` | `adapters/traefik`: colony.yml for the file provider | the same, on the shared volume |
| `Storage` (`codebase`, `site`, `backup`) | `adapters/localfs` on `/srv/colony` | the same adapter on the ReadWriteMany volume mounted in the colony pod |
| `kernel.Locker`, registry | the database | the database |
| setup | `colony init` (stack deploy, host directories) | the Helm chart and `colony cluster-init` |

Modules do not change. On Kubernetes the CLI runs in the colony pod, where
the volume is mounted; `colony-agent` stays a driving adapter for hosts.

`colony-agent` (`colony agent`, a systemd unit) is a second driving adapter:
it serves the same command tree to non-root users over
`/run/colony/agent.sock`, checks each command against the caller's role
(`cmd/colony/roles.go`, unclassified commands need admin) and audits it. A
REST API or web panel would be another driving adapter on the same services
and the same roles.

## Registry

Database `colony` in the same database server, created by embedded
migrations (`internal/adapters/sqldb/migrations/<engine>`; on PostgreSQL the
tables are in schema `public`).

- `codebases(name PK, image, port, docroot, created_at)`
- `sites(name PK, codebase FK, status installing|active|failed|deleting, created_at)`
- `domains(host PK, site FK, is_primary)`

Names: `^[a-z][a-z0-9-]{1,30}$`. Site database: `site_<name, - to _>`. One
database user per codebase (`cb_<codebase>`) and one read-only registry user
(`colony_ro`). Passwords and salts are Swarm secrets. These names are defined
once in `internal/kernel/names.go`.

Isolation per engine:

- **MariaDB:** `cb_<codebase>` is granted only its codebase's site databases
  (the grant escapes `_`, so `site_a_b` does not match `site_axb`;
  `site delete` revokes it, then drops the database). `colony_ro` has SELECT
  on `colony.sites` and `colony.domains`.
- **PostgreSQL:** `cb_<codebase>` is a login role that owns its codebase's
  site databases (`CREATE DATABASE site_<x> OWNER cb_<codebase>`), so it owns
  everything Drupal creates there, including the `pg_trgm` extension Drupal
  installs. `REVOKE ALL ... FROM PUBLIC` on every site database and on
  `colony` keeps other roles out: they are refused at connect. `colony_ro`
  has CONNECT on `colony`, USAGE on `public` and SELECT on `sites` and
  `domains`. `site delete` runs `DROP DATABASE ... WITH (FORCE)`.

The global lock is `GET_LOCK('colony')` on MariaDB and a polled
`pg_try_advisory_lock` on PostgreSQL, held on one connection for the whole
command.

The database publishes no port. `colony` reaches it as root (`postgres`)
through its unix socket in `/srv/colony/dbsock/`, which is why the CLI runs on
the manager. Both engines ask for the password on the socket.

## Backup format

`<ts>.tar.gz` holds `site.json` (name, codebase, domains, `db` engine),
`db.sql`, `files/` and `private/`. `db.sql` is plain SQL from the engine's
own tool:

- **MariaDB:** `mariadb-dump --single-transaction`, loaded with `mariadb` as
  root; it must end with `-- Dump completed on`.
- **PostgreSQL:** `pg_dump --no-owner --no-privileges`, loaded with `psql -v
  ON_ERROR_STOP=1` as `postgres` with `role=cb_<codebase>`, so every object
  is owned by the codebase role; `-- PostgreSQL database dump complete` must
  be in its last 1 KiB.

Restore refuses an archive whose `db` differs from the colony's engine
(archives without `db` are MariaDB).

## Host layout

```text
/etc/colony/config.yaml        base domain, ACME email, engine, backup recipients; no secrets (0640, group colony)
/etc/colony/db_root            database root password (0400, root)
/etc/systemd/system/colony-agent.service
/run/colony/agent.sock         agent socket (0660, group colony)
/var/log/colony/audit.log      every command: who, what, exit code (0600, root)
/srv/colony/
  stack.yml                    rendered base stack
  traefik/dynamic/colony.yml   generated routes
  files/<codebase>/            -> sites/default/files (mounted in that codebase only)
    <site>/                    -> sites/default/files/<site>
  private/<codebase>/          -> /var/www/private (mounted in that codebase only)
    <site>/                    -> /var/www/private/<site>
  tmp/<codebase>/              -> /var/www/tmp (mounted in that codebase only; not backed up)
    <site>/                    -> /var/www/tmp/<site>, Drupal's temporary files; cron drops those over a day old
  backups/<site>/<ts>.tar.gz.age  age-encrypted: db.sql, files/, private/, site.json
  dbsock/                      database socket (owner mysql 999 or postgres 70, root only)
```

Application secrets are Swarm secrets `colony_app_<random>`, labelled with
codebase, site and name (the labels are the inventory), mounted read-only at
`/run/secrets/colony_app.<site|_>.<NAME>` in the codebase's services.

Database data (`colony_mariadb` or `colony_postgres`) and ACME storage
(`colony_acme`) are named volumes.

## Image contract

What your Drupal image must provide:

- HTTP on one port inside a single container (default 80; `--port`).
- `drush` on `PATH`; `curl` (the healthcheck is `curl /_colony/health`);
  `find` (the cron loop clears old temporary files).
- The web server runs as uid/gid 33 (`www-data`), matching the file directories.
  drush jobs and the cron loop run as 33:33 too, so files they create
  (twig cache, image styles) stay writable for the web server.
- Docroot `/var/www/html/web` (`--docroot`).
- PDO for the colony's engine: `pdo_mysql` (MariaDB) or `pdo_pgsql`
  (PostgreSQL). APCu is optional but avoids a registry query per request.
- `settings.php` ends with the drop-in, guarded so the same image still runs
  elsewhere (a laptop, CI):

  ```php
  if (getenv('COLONY_CODEBASE')) {
    require '/etc/colony/colony.settings.php';
  }
  ```

  Colony mounts the drop-in there as a Swarm config named after the hash of its
  content. `codebase add` and `deploy` point the services at the config of
  the CLI that runs them, so the drop-in matches the CLI that last ran one of
  those commands.
- Nothing in `settings.php` before that line may fail without the
  environment of another platform: a `settings.php` that throws when, say, a
  salt or database variable is missing never reaches the drop-in, and the
  healthcheck fails. Give such variables a placeholder in the image (the
  drop-in replaces the database, salt, file paths and trusted hosts) or skip
  that code when `COLONY_CODEBASE` is set.
- No composer at start: `composer install` happens at image build.

What a WordPress image (`codebase add --runtime wordpress`) must provide:

- HTTP on one port, `curl`, `find`, uid/gid 33, as above; docroot
  `/var/www/html` (`--docroot`).
- WordPress itself in the docroot, in the image: not copied there at
  start (the official image's entrypoint does that, so replace it), because
  WP-CLI jobs and cron run the image without the web server.
- `wp` (WP-CLI) on `PATH`, `mysqli` and `pdo_mysql` (the drop-in reads the
  registry with PDO). MariaDB only: Colony refuses `--runtime wordpress` on
  a PostgreSQL colony.
- `wp-config.php` requires `/etc/colony/colony-wp-config.php` before
  `wp-settings.php`; constants it defines first win. Plugins and themes are
  in the image: the drop-in sets `DISALLOW_FILE_MODS`.

```dockerfile
FROM wordpress:php8.4-apache
RUN docker-php-ext-install pdo_mysql \
 && curl -fsSLo /usr/local/bin/wp https://raw.githubusercontent.com/wp-cli/builds/gh-pages/phar/wp-cli.phar \
 && chmod +x /usr/local/bin/wp \
 && cp -a /usr/src/wordpress/. /var/www/html/ && chown -R www-data:www-data /var/www/html
COPY wp-config.php /var/www/html/wp-config.php
ENTRYPOINT ["docker-php-entrypoint"]
CMD ["apache2-foreground"]
```

```php
<?php // wp-config.php
if (getenv('COLONY_CODEBASE')) {
  require '/etc/colony/colony-wp-config.php';
}
if (!defined('ABSPATH')) {
  define('ABSPATH', __DIR__ . '/');
}
require_once ABSPATH . 'wp-settings.php';
```

The drop-in reads `COLONY_CODEBASE`, `COLONY_TRUSTED_PROXIES`
(`init --trusted-proxy`), `COLONY_DB_HOST` (`db`, or the `--db-host`),
`COLONY_DB_PORT`, `COLONY_TEMP_DIR` (`/var/www/tmp`), `COLONY_DB_DRIVER`
(`mysql` or `pgsql`), `COLONY_DB_CA` (with `--db-ca-file`: the CA at
`/etc/colony/db-ca.pem`, which also sets `PGSSLMODE=verify-full` and
`PGSSLROOTCERT` for libpq) and the Swarm secrets under `/run/secrets`, all set
by Colony. Besides the database, salt, file paths, trusted hosts and reverse
proxy, it keeps interface translations per site (`locale.settings` translation
path under the site's files) and sets `file_public_base_url` to
`https://<host>/sites/default/files`, the same path on every site: Traefik
rewrites it to the site's directory (see
[things that bite](things-that-bite.md#one-file-url-for-every-site)).

What a .NET image (`codebase add --runtime dotnet`) must provide:

- An ASP.NET Core application that links the Colony library and calls
  `AddColony()` and `UseColony()` (first, before static files and
  routing); HTTP on 8080 (the aspnet images' default; `--port`).
- `colony-app` on `PATH`: the same application, run with the arguments it
  is given. Its `Main` hands them to `ColonyCli.MainAsync` when
  `ColonyCli.IsCommand(args)`. Colony calls `colony-app hosts` and
  `colony-app --url=https://HOST VERB`, with the verbs `install
  --title=SITE --admin-password=PW`, `migrate` (deploy), `cache-clear`
  (restore) and `cron`; the application implements them.
- `curl` (healthcheck) and `find` (the cron loop), uid/gid 33 (`USER
  33:33`), working directory `/app` with the web root `/app/wwwroot`
  (`--docroot`); public files are `/app/wwwroot/files/<site>`
  (`ColonySite.FilesPath`), served at `/files/...` on every site.
- MariaDB or PostgreSQL: the library has both drivers (MySqlConnector,
  Npgsql) and `ColonySite.Postgres` says which.

```dockerfile
FROM mcr.microsoft.com/dotnet/sdk:11.0.101 AS build
WORKDIR /src
COPY . .
RUN dotnet publish app/App.csproj -c Release -o /out

FROM mcr.microsoft.com/dotnet/aspnet:11.0.1
RUN apt-get update && apt-get install -y --no-install-recommends curl && rm -rf /var/lib/apt/lists/* \
 && printf '#!/bin/sh\nexec dotnet /app/App.dll "$@"\n' > /usr/local/bin/colony-app && chmod +x /usr/local/bin/colony-app
WORKDIR /app
COPY --from=build /out .
USER 33:33
ENTRYPOINT ["dotnet", "/app/App.dll"]
```

```csharp
// Program.cs
using Colony;

var verbs = new Dictionary<string, ColonyVerb>
{
    ["install"] = async (site, args, ct) => { /* create the schema in site.ConnectionString */ return 0; },
    ["migrate"] = async (site, args, ct) => { /* apply migrations */ return 0; },
    ["cache-clear"] = (site, args, ct) => Task.FromResult(0),
    ["cron"] = async (site, args, ct) => { /* due jobs */ return 0; },
};
if (ColonyCli.IsCommand(args))
{
    return await ColonyCli.MainAsync(args, verbs);
}

var builder = WebApplication.CreateBuilder(args);
builder.Services.AddColony();
var app = builder.Build();
app.UseColony();
app.UseStaticFiles();
app.MapGet("/", (HttpContext ctx) => "Hello from " + ctx.GetColonySite().Name);
app.Run();
return 0;
```

The library is not on NuGet yet: reference
`runtimes/dotnet/src/Colony/Colony.csproj` from your build (a git
submodule or a copy), or `dotnet pack` it into a local feed.

## Cron

`colony-cron-<codebase>` runs a loop that lists the codebase's active sites from
the registry and runs `drush cron` (WordPress: `wp cron event run --due-now`;
WP-Cron on page views is off; .NET: `colony-app cron`) on each every
`--cron-interval`.

## Scope

Single node by default on Swarm. Nothing blocks multi-node (no `docker exec`,
no host-only request-time state besides the files directories); NFS on
`/srv/colony` is the documented way, and Kubernetes with a ReadWriteMany
volume is the other. Staging is a second codebase plus
`site copy`; scheduled backups are `backup --all` on a timer. No user
management, web panel or API yet.
