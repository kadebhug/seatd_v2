# Deployment Runbook

GitHub deploys the API, worker and realtime services to one Linux server over
SSH. It runs only when someone starts the `deploy` workflow. The owner and guest
web sites are not part of it.

This repository is public. Never put the server's address, user names or
passwords in it, in an issue, or in a workflow file.

## What a deployment does

1. Checks the server and refuses to start if anything is wrong.
2. Stops the three services, so Seatd is briefly unavailable.
3. Backs up the database to `/var/lib/seatd-deploy/backups`.
4. Runs all pending migrations in one transaction.
5. Starts the new API, worker and one realtime server together.
6. Waits for each to answer as the new version.

If a step fails before the database changes, the previous release starts again.
If it fails afterwards, the new release stays, because older code may not work
with the new database. Deploy a fix, or restore the backup.

## Before you start

The server needs:

- Linux with systemd, on a 64-bit x86 or ARM processor. Docker is not needed.
- An SSH port that GitHub's servers can reach.
- `curl`, `sudo`, `ss` and the Postgres client tools (`psql`, `pg_dump`). The
  client tools must be at least as new as the database server.

On Ubuntu or Debian: `sudo apt install curl sudo iproute2 postgresql-client`.

## Connect a server

### 1. Create a key, on your own computer

```sh
ssh-keygen -t ed25519 -N "" -C seatd-deploy -f seatd-deploy-key
```

`seatd-deploy-key` is private and goes only into GitHub. `seatd-deploy-key.pub`
goes on the server.

### 2. Prepare the server

Copy `seatd-deploy-key.pub` to the server, then on the server:

```sh
git clone https://github.com/kadebhug/seatd_v2.git
sudo ./seatd_v2/infra/deploy/setup-server seatd-deploy-key.pub
```

This starts nothing and leaves the running API and the database alone. The key
can only check or deploy Seatd; it cannot open a shell. It is still powerful,
because it can install a release and change the database.

If `sshd_config` has an `AllowUsers` line, add `seatd-deploy` to it.

### 3. Fill in the settings, on the server

```sh
sudo nano /etc/seatd-deploy/services.env
sudo nano /etc/seatd-deploy/database-admin.env
sudo seatd-deploy check
```

`services.env` can reuse the values from the API that already runs there. Repeat
the check until it says `Ready to deploy.`

### 4. Add the secrets, in GitHub

In **Settings > Environments**, create an environment named `production`. Under
**Deployment branches and tags**, allow only `main`. Then add these environment
secrets:

| Secret | Value |
| --- | --- |
| `SEATD_SSH_HOST` | The server's address |
| `SEATD_SSH_PORT` | Only if SSH does not use port 22 |
| `SEATD_SSH_KEY` | Everything in the file `seatd-deploy-key` |
| `SEATD_SSH_HOST_KEY` | The line that `setup-server` printed at the end |

Then delete `seatd-deploy-key` from your computer.

### 5. Check, then deploy

In **Actions > deploy > Run workflow**, run `check` first. It changes nothing.

For the first deployment only, stop the old API and worker and keep them from
starting at boot. Then run `deploy`. It refuses to start while something else
uses Seatd's ports or is connected to the database.

The services listen on ports 8080, 8081 and 8082. Point the existing HTTPS proxy
at the API and realtime ports, and block all three from the internet, because
`/metrics` needs no sign-in.

## Existing database

If the check says there is no record of which migrations have run, find the last
one that did. For example, this prints `t` if migration 17 has run:

```sql
SELECT EXISTS (SELECT 1 FROM information_schema.columns
  WHERE table_name = 'integration_discrepancies' AND column_name = 'last_seen_at');
```

Then record the number of the last migration that ran:

```sh
sudo seatd-deploy baseline 16
```

A wrong number skips or repeats migrations, so confirm it first.

## Database users

The services should use a user that cannot bypass tenant isolation:

```sql
CREATE ROLE seatd_app NOLOGIN; -- skip if it exists
CREATE ROLE seatd_service LOGIN PASSWORD 'choose-one' IN ROLE seatd_app;
```

`database-admin.env` needs a superuser, or a user with `BYPASSRLS` that owns the
tables. Only backups and migrations use it.

## Backups and restores

Each deployment keeps its own backup, and the newest 14 stay on the server. That
does not protect against losing the server, or data written between deployments.
Set up a daily copy to another machine before a live venue.

To restore, first into a new database so that nothing is overwritten:

```sh
sudo systemctl stop seatd-app@api seatd-app@worker seatd-app@realtime
sudo ls /var/lib/seatd-deploy/backups
sudo -u postgres createdb seatd_restored
sudo cat /var/lib/seatd-deploy/backups/FILE | sudo -u postgres pg_restore --exit-on-error -d seatd_restored
```

Check the data, then change the database name in both files in
`/etc/seatd-deploy` and run `deploy`. It repeats any migration that the restore
undid, so if a migration caused the problem, fix it on `main` first.

## When something fails

- The deployment log is `/var/log/seatd-deploy.log` on the server.
- Service logs: `journalctl -u seatd-app@api` (or `@worker`, `@realtime`).
- The GitHub log leaves out details on purpose, because it is public.
- After a change to `infra/deploy`, pull on the server and run `setup-server`
  again. Deployments do not update these scripts.
