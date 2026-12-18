# pgadminwatcher

A lightweight Go daemon that watches Docker events and automatically registers
PostgreSQL containers as servers in [pgAdmin 4](https://www.pgadmin.org/),
including the saved password, all driven by Docker labels.

## How it works

1. On startup, and then every `RECONCILE_INTERVAL`, all running containers with
   the label `pgadmin.enabled=true` are created or updated in pgAdmin. Only
   changed settings are sent.
2. When a container **starts**, its entry is created or updated right away.
3. When a container **stops**, its entry is kept by default. Set
   `DELETE_ON_STOP=true` to delete it instead.

Managed entries are recognised by the `[pgadminwatcher]` marker at the start of
their comment. Other servers are never touched.

## Important: use the same pgAdmin account

pgAdmin servers and their saved passwords belong to one user. **Log in to
pgAdmin with the same account that pgadminwatcher uses**, otherwise you will not
see the servers. This has to be an internal account (email and password) without
two-factor authentication. An OAuth2/OIDC login is a separate pgAdmin user, even
with the same email address.

pgAdmin locks an account after a few failed logins. If pgAdmin rejects the
credentials, pgadminwatcher therefore does not try again until it is restarted.

## Quick start

```yaml
services:
  pgadminwatcher:
    image: ghcr.io/sebastianfs82/pgadminwatcher:latest
    environment:
      PGADMIN_URL: http://pgadmin:80
      PGADMIN_EMAIL: ${PGADMIN_EMAIL}
      PGADMIN_PASSWORD: ${PGADMIN_PASSWORD}
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock:ro
    restart: unless-stopped

  db:
    image: postgres:17
    environment:
      POSTGRES_PASSWORD: ${DB_PASSWORD}
    labels:
      pgadmin.enabled: "true"
      pgadmin.group: Production
      pgadmin.password: ${DB_PASSWORD}
```

pgAdmin must be able to reach the database, usually through a shared Docker
network.

## Labels

| Label | Default | Description |
| --- | --- | --- |
| `pgadmin.enabled` | | Must be `"true"` to activate |
| `pgadmin.name` | container name | Name shown in pgAdmin. Must be unique |
| `pgadmin.group` | `PGADMIN_DEFAULT_GROUP` | Server group, created if missing |
| `pgadmin.host` | container name | Hostname or IP pgAdmin connects to |
| `pgadmin.port` | `5432` | Port |
| `pgadmin.database` | `postgres` | Maintenance database. Cannot change while pgAdmin is connected to the server; retried on the next sync |
| `pgadmin.username` | `postgres` | Database user |
| `pgadmin.password` | | Password to save in pgAdmin. If not set, a password saved by hand is left alone |
| `pgadmin.ssl_mode` | `prefer` | `disable`, `allow`, `prefer`, `require`, `verify-ca` or `verify-full` |
| `pgadmin.description` | | Text for the comment field |

Docker labels can be read by anyone who can inspect the container. pgAdmin
itself stores the password encrypted.

## Environment variables

| Variable | Required | Default | Description |
| --- | --- | --- | --- |
| `PGADMIN_URL` | yes | | Base URL of pgAdmin |
| `PGADMIN_EMAIL` | yes | | Email of the internal pgAdmin account |
| `PGADMIN_PASSWORD` | yes | | Password of that account |
| `PGADMIN_DEFAULT_GROUP` | | `Servers` | Group for containers without `pgadmin.group` |
| `DELETE_ON_STOP` | | `false` | Delete the entry when its container stops |
| `RECONCILE_INTERVAL` | | `5m` | Time between full syncs, `0` to disable |
| `LOG_LEVEL` | | `info` | `debug`, `info`, `warn` or `error` |
| `DOCKER_HOST` | | default socket | Docker endpoint, for example a socket proxy |

## Compatibility

Tested with pgAdmin 9.20. pgAdmin has no public API for managing servers, so
pgadminwatcher uses the endpoints of its web interface. These can change
between pgAdmin versions.

## License

[MIT](LICENSE)
