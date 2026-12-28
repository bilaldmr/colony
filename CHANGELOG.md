# Changelog

Every release has a section here before its tag is pushed: the release
workflow takes its notes from it. Versions follow semantic versioning; until
1.0.0 a minor version may change the configuration or the CLI.

## [0.1.0]

First release.

- One codebase, many sites: Drupal, WordPress and .NET (ASP.NET Core)
  runtimes, on MariaDB or PostgreSQL.
- Docker Swarm (`colony init`) or Kubernetes (Helm chart,
  `colony cluster-init`).
- Sites: `site create`, `delete`, `copy`, `info`; domains with Let's Encrypt
  (HTTP-01 or DNS-01); file URLs without the site name.
- Deploys with health checks and automatic rollback; cron per codebase.
- Backups sealed with age (post-quantum recipients) on the host, S3 or Azure
  Blob Storage; `restore`, `backup --all`.
- Managed databases, RDS PostgreSQL with IAM tokens; private registries.
- Application secrets (`colony secret`), per-site database users, roles
  through `colony-agent` and an audit log.
