# Installing on a server or a cloud

One Linux VM runs everything: Docker Swarm, Traefik, the sites and, unless you
use a managed one, the database. This page gets that VM ready on a plain Linux
server, AWS, Google Cloud or Azure; [getting started](getting-started.md)
takes it from `colony init` on.

| | Plain Linux | AWS | Google Cloud | Azure |
| --- | --- | --- | --- | --- |
| VM | any | EC2 | Compute Engine | Virtual Machines |
| Fixed IP | the server's | Elastic IP | static external IP | static public IP |
| Wildcard DNS | your DNS host | Route 53 | Cloud DNS | Azure DNS |
| Images | registry + `docker login` | ECR | Artifact Registry | ACR |
| Managed DB | | RDS PostgreSQL (IAM, no password) | Cloud SQL PostgreSQL | Azure Database for PostgreSQL |
| Backups | host or any S3 | S3 | Cloud Storage (S3 endpoint) | Blob Storage |
| Credentials | key files | instance role | service account | managed identity |

Everything in the managed columns is optional: the stack's own database and
backups on the host work everywhere.

## Every host

- Debian 13 or Ubuntu 24.04 (other distributions work; the commands below
  are for these), 2 vCPU and 4 GB RAM for a handful of sites.
- `/srv/colony` on its own disk if you can: it holds site files, the
  database volume (stack database) and local backups.
- Docker Engine from Docker's repository, not the distribution's older
  package: <https://docs.docker.com/engine/install/>.
- The `colony` binary for the VM's architecture, from a
  [release](https://github.com/bilaldmr/colony/releases) (check it against
  `SHA256SUMS`):

  ```sh
  v=0.1.0 arch=amd64   # arm64 for Graviton, Ampere, Cobalt
  curl -fsSLO https://github.com/bilaldmr/colony/releases/download/v$v/colony-linux-$arch
  curl -fsSL https://github.com/bilaldmr/colony/releases/download/v$v/SHA256SUMS | sha256sum -c --ignore-missing
  sudo install -m 0755 colony-linux-$arch /usr/local/bin/colony
  ```

  Or build it from a checkout: `make linux ARCH=amd64`, then copy
  `bin/colony-linux-amd64`.

  An arm64 VM needs arm64 application images too.
- The age key pair, made on your machine (age 1.3 or newer: `brew install
  age`, or `go install filippo.io/age/cmd/...@v1.4.0`). The server never
  needs age:

  ```sh
  age-keygen -pq -o colony-backup.key   # keep it off the server
  ```

- Inbound: 80 and 443 from anywhere, SSH from your VPN or the provider's
  tunnel only, nothing else. On more than one node, 2377/tcp, 7946/tcp+udp
  and 4789/udp between the nodes.

Then [harden the host](hardening.md).

## Plain Linux server

```sh
sudo apt install -y nftables          # firewall: see hardening.md
# Docker from docs.docker.com, then:
sudo colony init --base-domain example.com --acme-email you@example.com \
  --backup-recipient age1pq1...
```

DNS: an `A` record `*.example.com` (and `AAAA` if the host has IPv6) at the
server's address. Behind a proxy that terminates TLS (Cloudflare orange
cloud), use [DNS-01](getting-started.md#dns-01-hosts-behind-a-proxy).

Off-host backups: any S3-compatible bucket (Hetzner, Backblaze B2,
Cloudflare R2, MinIO) with `backup_s3` and `/etc/colony/s3_credentials`, see
[backups in a bucket](getting-started.md#backups-in-a-bucket).

## AWS

**Network.** An EC2 instance in a public subnet with an Elastic IP. Security
group: 80 and 443 from `0.0.0.0/0` and `::/0`; no SSH rule: reach the host
with Session Manager (the instance role needs
`AmazonSSMManagedInstanceCore`), or SSH only from your VPN's range. Require
IMDSv2; a hop limit of 1 is enough, since colony calls AWS from the host,
not from containers.

**DNS.** Route 53: an `A` record `*.example.com` at the Elastic IP.

**Instance role.** Colony and the helpers use the instance role, so no keys
live on the host. Attach `AmazonEC2ContainerRegistryReadOnly` for ECR and
this policy (fill in names, region, account and the RDS `DbiResourceId`):

```json
{
  "Version": "2012-10-17",
  "Statement": [
    { "Sid": "Backups", "Effect": "Allow",
      "Action": ["s3:PutObject", "s3:GetObject"],
      "Resource": "arn:aws:s3:::my-colony-backups/*" },
    { "Sid": "BackupNames", "Effect": "Allow",
      "Action": "s3:ListBucket",
      "Resource": "arn:aws:s3:::my-colony-backups" },
    { "Sid": "Database", "Effect": "Allow",
      "Action": "rds-db:connect",
      "Resource": "arn:aws:rds-db:eu-central-1:123456789012:dbuser:db-ABCDEFGHIJKLMNOP/colony_admin" }
  ]
}
```

`s3:ListBucket` lets colony see that a backup name is free (without it S3
answers 403, not 404); it cannot delete. Leave out `s3:DeleteObject`, and
turn on versioning or Object Lock on the bucket.

**Images.** `sudo apt install amazon-ecr-credential-helper` and, in
`/root/.docker/config.json`:

```json
{ "credHelpers": { "123456789012.dkr.ecr.eu-central-1.amazonaws.com": "ecr-login" } }
```

**Database (optional).** RDS for PostgreSQL in private subnets, its security
group open on 5432 to the instance's security group only, IAM database
authentication on. Create the admin role once, as the master user, then init
without a password:

```sh
sudo mkdir -p /etc/colony
sudo curl -fsSo /etc/colony/rds-ca.pem https://truststore.pki.rds.amazonaws.com/global/global-bundle.pem
psql "host=$RDS_HOST user=postgres sslmode=verify-full sslrootcert=/etc/colony/rds-ca.pem" \
  -c 'CREATE ROLE colony_admin LOGIN CREATEDB CREATEROLE' -c 'GRANT rds_iam TO colony_admin'
```

**Backups.** `/etc/colony/config.yaml`, after the first init (no
`s3_credentials` file: the role is used):

```yaml
backup_s3:
  endpoint: https://s3.eu-central-1.amazonaws.com
  region: eu-central-1
  bucket: my-colony-backups
```

**Init.**

```sh
sudo colony init --base-domain example.com --acme-email you@example.com \
  --backup-recipient age1pq1... --db postgres \
  --db-host colony.abc123.eu-central-1.rds.amazonaws.com --db-user colony_admin \
  --db-ca-file /etc/colony/rds-ca.pem --db-auth aws-iam
```

**CloudFront (optional).** Set `--trusted-proxy` to its origin-facing ranges,
see [a CDN in front](getting-started.md#a-cdn-in-front-cloudfront-cloudflare);
without it Drupal sees CloudFront's addresses, not the visitors'.

**Site files on S3 (optional).** The
[rclone mount](getting-started.md#site-files-in-a-bucket) with `env_auth = true`
instead of keys, and `s3:ListBucket`, `s3:GetObject`, `s3:PutObject`,
`s3:DeleteObject` on a second bucket in the role.

## Google Cloud

**Network.** A Compute Engine VM with a static external IP and the network
tag `colony-web`. Firewall rules: allow 80 and 443 from `0.0.0.0/0` to that
tag; allow 22 only from `35.235.240.0/20` (IAP) and connect with `gcloud
compute ssh --tunnel-through-iap`. Remove the default `default-allow-ssh`
rule.

**DNS.** Cloud DNS: an `A` record `*.example.com` at the static IP.

**Service account.** A dedicated one for the VM (not the default compute
account), with these roles only:

| Role | On |
| --- | --- |
| Artifact Registry Reader | the repository |
| Storage Object Creator + Storage Object Viewer | the backup bucket |
| Cloud SQL Client | the project (only with a managed database) |

**Images.** Install `docker-credential-gcr` (a static binary from its GitHub
releases) and run `sudo docker-credential-gcr configure-docker
--registries=europe-west3-docker.pkg.dev`. It uses the VM's service account.

**Database (optional).** Cloud SQL for PostgreSQL with a private IP only, on the
VM's VPC (private services access set up on it). Colony signs in with a password
(there is no Cloud SQL IAM sign-in yet):

```sh
gcloud sql instances create colony --database-version=POSTGRES_18 \
  --region=europe-west3 --network=default --no-assign-ip \
  --server-ca-mode=GOOGLE_MANAGED_CAS_CA --ssl-mode=ENCRYPTED_ONLY
gcloud sql users create colony_admin --instance=colony --password="$ADMIN_PASSWORD"
gcloud sql instances describe colony --format='value(dnsName)'      # the name to connect to
sudo mkdir -p /etc/colony
gcloud sql ssl server-ca-certs list --instance=colony --format='value(cert)' | sudo tee /etc/colony/sql-ca.pem
```

Colony verifies the server's name: connect to the instance's `dnsName`, not
its IP, and add that name as an `A` record of the private IP in a Cloud DNS
private zone on the VPC (a per-instance CA, the old default, has no name in
its certificate). `cloudsqlsuperuser` members can create databases and roles;
the user created above is one.

**Backups.** Cloud Storage through its S3 endpoint, with an HMAC key of the
service account (Cloud Storage → Settings → Interoperability):

```yaml
backup_s3:
  endpoint: https://storage.googleapis.com
  bucket: my-colony-backups
```

and the HMAC key in `/etc/colony/s3_credentials`. Set a retention policy or
object versioning on the bucket.

**Init.**

```sh
printf '%s' "$ADMIN_PASSWORD" | sudo install -D -m 0400 /dev/stdin /etc/colony/db_root
sudo colony init --base-domain example.com --acme-email you@example.com \
  --backup-recipient age1pq1... --db postgres \
  --db-host "$SQL_DNS_NAME" --db-user colony_admin --db-ca-file /etc/colony/sql-ca.pem
```

**Site files on Cloud Storage (optional).** The
[rclone mount](getting-started.md#site-files-in-a-bucket) with a native remote,
which uses the service account (give it Storage Object Admin on that bucket):

```ini
[colony]
type = google cloud storage
env_auth = true
bucket_policy_only = true
```

## Azure

**Network.** A Linux VM with a static public IP. Network security group:
allow 80 and 443 from `Internet`; no inbound SSH: use Azure Bastion, or SSH
only from your VPN's range.

**DNS.** Azure DNS: an `A` record `*.example.com` at the public IP.

**Managed identity.** Turn on the VM's system-assigned identity and give it:

| Role | On |
| --- | --- |
| AcrPull | the container registry |
| Storage Blob Data Contributor | the backup container (not the account) |

**Images.** Install `docker-credential-acr-env` (from its GitHub releases) and
add `{ "credHelpers": { "myregistry.azurecr.io": "acr-env" } }` to
`/root/.docker/config.json`. It uses the managed identity.

**Database (optional).** Azure Database for PostgreSQL flexible server with
private access (VNet integration) on the VM's VNet, password sign-in (there
is no Entra sign-in yet). The admin made with the server is a member of
`azure_pg_admin`, which can create databases and roles. Its certificate
chains to DigiCert Global Root G2 or Microsoft RSA Root CA 2017; put both in
one file:

```sh
sudo mkdir -p /etc/colony
{ curl -fsS https://cacerts.digicert.com/DigiCertGlobalRootG2.crt.pem
  curl -fsS 'https://www.microsoft.com/pkiops/certs/Microsoft%20RSA%20Root%20Certificate%20Authority%202017.crt' \
    | openssl x509 -inform der; } | sudo tee /etc/colony/azure-pg-ca.pem
```

**Backups.** `/etc/colony/config.yaml`, after the first init (no key file:
the managed identity is used):

```yaml
backup_azure:
  account: mycolonybackups
  container: backups
```

Turn on soft delete and versioning, or an immutability policy, on the
container.

**Init.**

```sh
printf '%s' "$ADMIN_PASSWORD" | sudo install -D -m 0400 /dev/stdin /etc/colony/db_root
sudo colony init --base-domain example.com --acme-email you@example.com \
  --backup-recipient age1pq1... --db postgres \
  --db-host colony-pg.postgres.database.azure.com --db-user colony_admin \
  --db-ca-file /etc/colony/azure-pg-ca.pem
```

**Site files on Blob Storage (optional).** The
[rclone mount](getting-started.md#site-files-in-a-bucket) with a native remote
and the managed identity (Storage Blob Data Contributor on that container):

```ini
[colony]
type = azureblob
account = mycolonyfiles
use_msi = true
```

## After init

Continue with
[first codebase and site](getting-started.md#first-codebase-and-site), and read
[things that bite](things-that-bite.md) before production.
