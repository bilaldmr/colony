# Kubernetes

Colony runs on a Kubernetes cluster as well as on a Swarm host: the same CLI,
the same registry, the same drop-ins and images. `deploy/helm/colony` installs
it into one namespace; `internal/adapters/k8s` turns codebases into
Deployments, Services, Secrets, ConfigMaps and Jobs.

| | Swarm host | Kubernetes |
| --- | --- | --- |
| Set up by | `colony init` | `helm install` (its job runs `colony cluster-init`) |
| A codebase | services `colony-cb-*`, `colony-cron-*` | Deployments `colony-cb-*` (+ Service), `colony-cron-*` |
| `drush`, `wp`, `app`, dumps | one-shot Swarm jobs | Jobs |
| Secrets, drop-in, CA | Swarm secrets and configs | Secrets and ConfigMaps, at the same paths |
| Data directory | `/srv/colony` on the host | a ReadWriteMany volume (EFS, Filestore, Azure Files, NFS) |
| Edge | Traefik reading `colony.yml` | the same Traefik, reading it from the volume |
| Database | the stack's, or managed | managed only (RDS, Cloud SQL, Azure Database) |
| Who may run what | `colony-agent` and the role groups | Kubernetes RBAC on `pods/exec` of the colony pod |

Routing stays Traefik's file provider on purpose: it keeps the per-site
rewrite of `/sites/default/files/...`, so file URLs do not carry the site name.

## Before you install

- A storage class with **ReadWriteMany** volumes. Every codebase pod mounts
  its directories from it, and so do the colony pod and Traefik.
- A managed database, and its admin user. With RDS PostgreSQL you can use IAM
  tokens (`db.auth: aws-iam`, plus `db.caBundle`): no password anywhere.
- A `LoadBalancer` Service (or set `traefik.service.type`), and a wildcard DNS
  record `*.<baseDomain>` pointing at it.
- The colony image: every release publishes `ghcr.io/bilaldmr/colony:<version>`
  (amd64 and arm64), which the chart pulls by default. For your own build,
  `make image VERSION=1.0.0`, push it, and set `image.repository` and
  `image.tag`.
- Codebase images: the [image contract](architecture.md#image-contract) is
  the same. Pull credentials for a private registry go on the namespace's
  `default` ServiceAccount (`imagePullSecrets`), which the codebase pods use.

## Install

```sh
age-keygen -pq -o backup.key        # keep backup.key off the cluster
cat > colony-values.yaml <<'EOF'
baseDomain: example.com
acmeEmail: you@example.com
backupRecipients: ["age1pq1..."]
db: {engine: postgres, host: colony.abc123.eu-central-1.rds.amazonaws.com, user: colony_admin, password: "..."}
persistence: {storageClass: efs-sc, size: 200Gi}
EOF
helm install colony oci://ghcr.io/bilaldmr/charts/colony --version 0.1.0 -n colony --create-namespace -f colony-values.yaml --wait --wait-for-jobs
```

Keep the database password out of the values file if you can: leave
`db.password` empty and create Secret `colony-db-root` (key `value`) yourself,
with External Secrets or Sealed Secrets. `backupS3`/`backupAzure` take the same
keys as `backup_s3`/`backup_azure` in
[config.yaml](getting-started.md#deploy-backup-restore); their credentials come
from workload identity (`serviceAccount.annotations`), or from the Secret named
in `backupCredentialsSecret`.

## Using it

Every command runs in the colony pod:

```sh
alias colony='kubectl -n colony exec -i deploy/colony -- colony'
colony codebase add default --image registry.example.com/my-drupal:1
colony site create blog
colony deploy default --image registry.example.com/my-drupal:2
```

Who may do this is Kubernetes RBAC: `pods/exec` on the colony pod is admin.
Every command is still audited, to `audit/audit.log` on the volume.

From a checkout, `deploy/helm/colony` takes the place of the OCI chart.
`helm upgrade` re-runs `colony cluster-init`, which is idempotent; a new
colony image brings its drop-in along at the next `colony deploy`.

## Limits

- One Traefik replica: its ACME store is a file on the volume.
- Secret files are mode 0444, not 0400 for www-data as on Swarm: projected
  volumes belong to root, and an `fsGroup` would chown the whole volume. Only
  the codebase's own processes run in its pods.
- The chart's NetworkPolicy lets only Traefik connect to the other pods of
  the namespace. It needs a CNI that enforces NetworkPolicy (Calico, Cilium,
  the clouds' own; flannel alone does not); `networkPolicy.enabled: false`
  drops it. Egress is not restricted.
- A failed rollout waits out its progress deadline (5 minutes) before it is
  rolled back; the old pods serve meanwhile.
