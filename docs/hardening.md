# Hardening the host

Goal: someone who steals an SSH key, or even gets a shell, can do nothing to
colony. Root on the Swarm manager is game over for that node (root can create
a service that mounts every secret), so all of this is about two things:

1. a stolen key alone does not get anyone in, and
2. whoever gets in has no path to root or to the Docker socket.

Examples are for Ubuntu 24.04; adapt paths for other distributions. Test every
change from a second session before you close the first: a typo in
`sshd_config` or PAM locks you out.

## 1. A stolen key gets no one in

### Keys that cannot be copied

Use hardware-backed SSH keys (FIDO2: YubiKey, SoloKey, a passkey-capable
device). The private key never leaves the device; the file on disk is a
handle that is useless without the device, its PIN and a touch.

```sh
ssh-keygen -t ed25519-sk -O verify-required -O resident -C "you@laptop"
```

### Certificates instead of authorized_keys

Static keys in `authorized_keys` live until someone removes them. Short-lived
SSH certificates expire on their own. Run an SSH CA (smallstep `step-ca`,
HashiCorp Vault, Teleport) that issues certificates valid for a work day,
after single sign-on with MFA. A stolen certificate dies within hours.

Without a CA, keep `authorized_keys` short, one key per person, and restrict
each key with `from="<vpn range>"`.

### SSH only over the VPN

Do not expose port 22 to the internet. Put the host on a WireGuard or
Tailscale network (with SSO and device approval) and have `sshd` listen there
only. A stolen key is useless without a way to reach the port.

### sshd

`/etc/ssh/sshd_config.d/10-colony.conf`:

```text
ListenAddress 100.64.0.10            # the VPN address only
PermitRootLogin no
PasswordAuthentication no
KbdInteractiveAuthentication no
PubkeyAuthentication yes
# Certificates from your CA; principals per user in /etc/ssh/principals/<user>
TrustedUserCAKeys /etc/ssh/user_ca.pub
AuthorizedPrincipalsFile /etc/ssh/principals/%u
AuthorizedKeysFile none              # drop this line if you have no CA yet
# Hardware-backed keys and certificates only
PubkeyAcceptedAlgorithms sk-ssh-ed25519-cert-v01@openssh.com,sk-ssh-ed25519@openssh.com
AllowGroups ssh-users
AllowTcpForwarding no
AllowAgentForwarding no
X11Forwarding no
PermitTunnel no
MaxAuthTries 2
LoginGraceTime 20
ClientAliveInterval 300
ClientAliveCountMax 0
```

```sh
sshd -t && systemctl reload ssh
```

## 2. Whoever gets in has no path to root

### Nobody in the docker group

Membership of `docker` is root: `docker run -v /:/host` is all it takes.
Operators run colony through `colony-agent` with a role group
(`colony-viewer`, `colony-ops`, `colony-admin`; see
[getting started](getting-started.md#who-may-run-what)), so nobody needs
`docker` or `sudo` for daily work.

```sh
getent group docker                  # must list no users
ls -l /var/run/docker.sock           # srw-rw---- root docker
```

### sudo is for break-glass only, with the hardware key

Daily work goes through the agent, so ordinary accounts need no `sudo` at
all. Give `sudo` to one or two admins, and with `pam_u2f` make every `sudo`
ask for a touch on their key, so a stolen session or password is not enough.

```sh
apt install libpam-u2f
mkdir -p /etc/colony-u2f
pamu2fcfg -u alice > /etc/colony-u2f/alice      # on the host, with alice's key plugged in
```

`/etc/pam.d/sudo`, before `@include common-auth`:

```text
auth required pam_u2f.so authfile=/etc/colony-u2f/%u cue
```

Record what they do. `/etc/sudoers.d/colony`:

```text
Defaults log_output, iolog_dir=/var/log/sudo-io/%{user}
```

Keep one break-glass account with full sudo, its key in a safe, and alert on
every use of it.

### Give the smallest role

`colony-admin` can run `drush`, which runs PHP in a site, and `restore`,
which runs SQL as the database root: treat it like root. Most people need
`colony-ops` or `colony-viewer`. A stolen `colony-viewer` account reads the
site list and the secret inventory (names, never values), nothing more.

### Less to work with

- `/tmp`, `/var/tmp`, `/dev/shm` mounted `nodev,nosuid,noexec`.
- `/proc` mounted `hidepid=invisible`, so users see only their own processes.
- AppArmor enabled (default on Ubuntu); Docker applies `docker-default`
  to containers.
- No compilers or debugging tools on the server.
- `unattended-upgrades` for security updates; reboot windows for the kernel.

### Swarm autolock

```sh
docker swarm update --autolock=true      # prints an unlock key: store it off the host
```

The Raft log (where Swarm secrets live) is encrypted with a key that is no
longer on disk. A stolen disk or snapshot does not give the secrets away. The
cost: after every Docker restart someone must run `docker swarm unlock`, so
plan for it in reboots.

### Firewall

Only the web ports from the internet, SSH from the VPN, Swarm ports from
other nodes only. `/etc/nftables.conf`:

```text
table inet filter {
  chain input {
    type filter hook input priority 0; policy drop;
    ct state established,related accept
    iif lo accept
    tcp dport { 80, 443 } accept
    iifname "tailscale0" tcp dport 22 accept
    # Multi-node Swarm: 2377/tcp, 7946/tcp+udp, 4789/udp from the other nodes only
    icmp type echo-request limit rate 5/second accept
    icmpv6 type { echo-request, nd-neighbor-solicit, nd-router-advert, nd-neighbor-advert } accept
  }
}
```

Docker manages its own chains for published ports; check with
`nft list ruleset` after Docker starts.

## 3. Nothing happens unseen

### auditd

`/etc/audit/rules.d/colony.rules`:

```text
-w /var/run/docker.sock -p rwxa -k docker-socket
-w /run/colony/agent.sock -p wa -k colony-agent
-w /usr/bin/docker -p x -k docker-cli
-w /etc/colony/ -p rwa -k colony-config
-w /srv/colony/backups/ -p r -k colony-backups
-w /etc/ssh/ -p wa -k ssh-config
-w /etc/sudoers -p wa -k sudoers
-w /etc/sudoers.d/ -p wa -k sudoers
-w /etc/pam.d/ -p wa -k pam
-a always,exit -F arch=b64 -S execve -F euid=0 -F auid>=1000 -F auid!=unset -k root-cmd
```

```sh
augenrules --load
```

### Logs leave the host immediately

An attacker with root can edit local logs. Ship journald and the audit log to
another system as they happen: `systemd-journal-upload`, Vector, Fluent Bit
or your SIEM agent. Alert on:

- every SSH login, and logins from new addresses,
- every `sudo` (and any use of the break-glass account),
- `docker-socket` audit events not from `colony`,
- changes under `/etc/ssh`, `/etc/sudoers*`, `/etc/pam.d`, `/etc/colony`.

### Login alerts

`/etc/pam.d/sshd`, at the end:

```text
session optional pam_exec.so /usr/local/sbin/login-alert
```

`/usr/local/sbin/login-alert` (0755, root) posts `$PAM_USER`, `$PAM_RHOST`
and the host name to your chat or paging webhook when `$PAM_TYPE` is
`open_session`.

### Canary tokens

Plant credentials that alert when anyone uses them, such as a fake
`~/.aws/credentials` in operator home directories and a fake API key in a
file under `/srv/colony/private`. canarytokens.org and Thinkst Canary make
these. Real users never touch them, so any use is an intruder.

## Checklist

- [ ] SSH: FIDO2 keys, certificates or `from=` restrictions, VPN only, the
  `sshd` file above.
- [ ] `docker` group empty; operators use role groups through the agent.
- [ ] `sudo` only for one or two admins, with `pam_u2f`; break-glass account in
  a safe.
- [ ] `/etc/colony/db_root` and the age identity backed up **off** the host.
- [ ] Swarm autolock on, unlock key off the host.
- [ ] nftables: 80/443 public, 22 on the VPN only.
- [ ] auditd rules loaded; journald and audit shipped off the host; alerts set.
- [ ] Login alert and canary tokens in place.
- [ ] Sensitive sites in their own codebase ([security](security.md)).
