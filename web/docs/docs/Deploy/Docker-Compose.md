---
sidebar_position: 0
title: Docker Compose
description: Run Marmot and PostgreSQL together with Docker Compose, with stored credentials encrypted.
---

# Docker Compose

Run Marmot and PostgreSQL together with Docker Compose. The [quick start](../quick-start.md) is the same setup with a fixed database password, for trying Marmot out.

import { Steps, Step } from '@site/src/components/Steps';

<Steps>
<Step title="Create your Compose file">

Save this as `docker-compose.yaml`:

```yaml
services:
  marmot:
    image: ghcr.io/marmotdata/marmot:latest
    ports:
      - "8080:8080"
    extra_hosts:
      - "host.docker.internal:host-gateway"
    volumes:
      - marmot_files:/var/lib/marmot
    environment:
      MARMOT_DATABASE_HOST: postgres
      MARMOT_DATABASE_PORT: 5432
      MARMOT_DATABASE_USER: marmot
      MARMOT_DATABASE_PASSWORD: ${POSTGRES_PASSWORD}
      MARMOT_DATABASE_NAME: marmot
      MARMOT_DATABASE_SSLMODE: disable
      MARMOT_SERVER_ENCRYPTION_KEY_FILE: /var/lib/marmot/encryption.key
      MARMOT_AUTH_ADMIN_PASSWORD: ${MARMOT_ADMIN_PASSWORD}
    depends_on:
      postgres:
        condition: service_healthy

  postgres:
    image: postgres:16-alpine
    environment:
      POSTGRES_USER: marmot
      POSTGRES_PASSWORD: ${POSTGRES_PASSWORD}
      POSTGRES_DB: marmot
    volumes:
      - marmot_data:/var/lib/postgresql/data
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U marmot"]
      interval: 5s
      timeout: 5s
      retries: 5

volumes:
  marmot_data:
  marmot_files:
```

Marmot downloads each plugin the first time it's needed and keeps it in `/var/lib/marmot/plugins`. The `marmot_files` volume keeps them when the container is recreated, so they aren't downloaded again. The same mount works for the Alpine and distroless images, as their default user or as root. If you upgrade from a release that kept plugins under the home directory, Marmot downloads your plugins again once. Plugins you installed manually under the home directory belong in `/var/lib/marmot/plugins` now. A host folder bind-mounted at `/var/lib/marmot` must be owned by the container's user, and a volume first used as root needs a `chown` (or a fresh volume) before the image's default user can write to it.

</Step>
<Step title="Create your environment file">

Save this as `.env` in the same directory:

```bash
POSTGRES_PASSWORD=<database-password>
MARMOT_ADMIN_PASSWORD='<admin-password>'
```

The second is the password you sign in with, of at least 8 characters. Marmot reads it only when its database is empty, so changing it here later doesn't change your password.

</Step>
<Step title="Start Marmot">

```bash
docker compose up -d
```

</Step>
<Step title="Sign in">

Open [http://localhost:8080](http://localhost:8080) and sign in as `admin` with the password from `.env`.

If you left that password out, [choose it in the browser](../Configure/access-control.md#the-first-password) instead.

</Step>
</Steps>

## Back up the encryption key

Marmot makes an encryption key the first time it starts and keeps it in `/var/lib/marmot/encryption.key` on the `marmot_files` volume. When you back up the database, back that file up too and store it in another place, because a restore needs both. Copy it out with:

```bash
docker compose cp \
  marmot:/var/lib/marmot/encryption.key .
```

To put it back, stop Marmot, write the copy to the volume and start Marmot again:

```bash
docker compose stop marmot
docker compose run --rm -T --no-deps --entrypoint sh marmot \
  -c 'umask 077; cd /var/lib/marmot; rm -f encryption.key; cat > encryption.key' \
  < encryption.key
docker compose up -d
```

The distroless image has no shell. For the middle command only, use the standard image in the Compose file and add `--user 65532`.

If the key is lost, see [Lost encryption key](../Configure/index.md#lost-encryption-key). This opens the database to run its SQL:

```bash
docker compose exec postgres psql -U marmot marmot
```

The key protects a copied database or backup: without it, nobody can read the credentials inside. It doesn't protect against someone who has taken over the machine, because they can read the key too.

If your Compose file already sets `MARMOT_SERVER_ENCRYPTION_KEY`, keep it and leave `MARMOT_SERVER_ENCRYPTION_KEY_FILE` out. Marmot doesn't start with both.

## Next steps

- [Configuration reference](../Configure/index.md): every setting and its environment variable.
- [Catalog a Docker host](../Populating/docker.md): see the containers on this machine.
- [Plugins](../Plugins/index.md): catalog your first source.
- [Single sign-on](../Configure/Authentication/index.md): let your team sign in with your identity provider.
