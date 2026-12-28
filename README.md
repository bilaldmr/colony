# Colony

One codebase, many sites, on Docker Swarm or Kubernetes, managed by a single
Go binary, `colony`. Runtimes: Drupal, WordPress and .NET (ASP.NET Core).

Colony is a reference for self-hosted multisite: small enough to read in an
afternoon, honest about its sharp edges. It is **not** a managed platform.
There is no user management, no web panel and no API. If you need those, buy
them or build them on top.

What you get:

- `colony site create`, `site copy` (staging), `domain add`, `deploy`,
  `backup [--all]`, `restore`, `drush`, `wp`, `app`.
- Several codebases (one Drupal, WordPress or .NET image each); every site
  belongs to one.
- Site and domain changes never touch a running service: routes are generated
  from a registry database.
- TLS from Let's Encrypt (HTTP-01 per host, or DNS-01 with Cloudflare).
- MariaDB or PostgreSQL, chosen once at `colony init --db`.
- Built for a breach: age-encrypted backups, no secrets on disk in the clear,
  `colony secret` for third-party credentials ([security](docs/security.md)).

## Quick start

On a Linux host with Docker, ports 80/443 free, and a wildcard DNS record
`*.example.com` pointing at it (as root; see
[getting started](docs/getting-started.md)). Bring a Drupal image that meets the
[image contract](docs/architecture.md#image-contract), here `my-drupal:1`:

```sh
# the binary from a release (docs/install.md), or from a checkout: make linux ARCH=amd64 && sudo install bin/colony-linux-amd64 /usr/local/bin/colony
age-keygen -pq -o backup.key   # keep backup.key off the server; pass its public key below
colony init --base-domain example.com --acme-email you@example.com --backup-recipient age1pq1...   # --db postgres for PostgreSQL
colony codebase add default --image my-drupal:1
colony site create blog        # prints the admin password once
```

`https://blog.example.com` now answers.

## Docs

- [Getting started](docs/getting-started.md): host, DNS, first site, custom
  domains.
- [Installing](docs/install.md): plain Linux server, AWS, Google Cloud, Azure.
- [Kubernetes](docs/kubernetes.md): the Helm chart, a ReadWriteMany volume and a
  managed database.
- [Changelog](CHANGELOG.md) and [reporting a vulnerability](SECURITY.md).
- [Architecture](docs/architecture.md): request flow, modules, registry, image
  contract.
- [Security](docs/security.md): what a leak gives away, encrypted backups,
  application secrets.
- [Hardening](docs/hardening.md): SSH, sudo, the Docker socket, firewall, audit
  logs.
- [Things that bite](docs/things-that-bite.md): read this before production.

## Development

```sh
make help          # every target
make testdb-up     # throwaway MariaDB, PostgreSQL, S3 (versitygw) and Azure Blob (Azurite) for the adapter tests
make check         # every gate CI runs (needs make testdb-up and Docker)
make testdb-down
```

The gates:

- Go (`cmd/...`, `internal/...`, `stack/...`) at 100% statement coverage
  with the race detector; golangci-lint (staticcheck, gosec, errorlint,
  revive, gocritic and more, `.golangci.yml`); govulncheck; the hexagonal
  dependency rule (`make deps`).
- The PHP drop-ins (`runtimes/drupal`, `runtimes/wordpress`): PHPStan at level
  max with strict rules, Drupal's coding standard (phpcs), PHPUnit at 100%
  coverage in random order, against real MariaDB (and PostgreSQL for Drupal;
  WordPress runs on MariaDB only).
- The .NET library (`runtimes/dotnet`): every analyzer as an error, dotnet
  format and CSharpier, 100% line and branch coverage against real MariaDB
  and PostgreSQL.
- The rest: markdownlint, editorconfig-checker, sqlfluff on the migrations,
  hadolint, shellcheck on the scripts colony runs in containers, actionlint,
  Helm lint.

Every tool image and version is pinned (`internal/kernel/images.yaml`, the
lock files) and Dependabot bumps them.

## Licence

GPL-2.0-or-later. See [LICENSE](LICENSE).
