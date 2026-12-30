---
sidebar_position: 2
title: Quick start
description: Run Marmot on your machine with Docker Compose and catalog your first source.
---

import { Steps, Step } from '@site/src/components/Steps';
import { ThemedImg } from '@site/src/components/ThemedImg';

# Quick start

Run Marmot on your machine with Docker Compose and catalog your first source, so you can search it in **Discover**. To skip running it yourself, [Marmot Cloud](Cloud/getting-started.md) launches a managed instance instead.

## Before you start

- [Docker](https://docs.docker.com/get-docker/) and [Docker Compose](https://docs.docker.com/compose/install/) are installed.
- Port 8080 is free.

<Steps>
  <Step title="Create the Compose file">

Save this as `docker-compose.yaml`. It runs Marmot and PostgreSQL for trying things out:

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
      MARMOT_DATABASE_PASSWORD: marmot
      MARMOT_DATABASE_NAME: marmot
      MARMOT_DATABASE_SSLMODE: disable
      MARMOT_SERVER_ENCRYPTION_KEY_FILE: /var/lib/marmot/encryption.key
    depends_on:
      postgres:
        condition: service_healthy

  postgres:
    image: postgres:16-alpine
    environment:
      POSTGRES_USER: marmot
      POSTGRES_PASSWORD: marmot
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

Marmot makes an encryption key the first time it starts and encrypts the passwords and API keys you give it. The key is in `/var/lib/marmot/encryption.key` on the `marmot_files` volume. When you back up the database, back that file up too, because a restore needs both: [Docker Compose](Deploy/Docker-Compose.md#back-up-the-encryption-key) has the commands.

  </Step>
  <Step title="Start Marmot">

```bash
docker compose up -d
```

  </Step>
  <Step title="Sign in">

Open [http://localhost:8080](http://localhost:8080) and choose your password. You sign in as `admin`.

For the first 30 minutes, whoever opens a new Marmot first can choose that password. If other people can reach this machine, [set the password beforehand](Deploy/Docker-Compose.md). After the 30 minutes you need a link, which this prints:

```bash
docker compose exec marmot marmot setup-link
```

  </Step>
  <Step title="Catalog your first source">

In Marmot, open **Plugins** and pick your system under **Add a source**:

<ThemedImg
  lightSrc="/img/quickstart-add-source-light.png"
  darkSrc="/img/quickstart-add-source-dark.png"
  alt="The Add a source section of the Plugins page, with plugins grouped into databases, transformation, data integration and catalogs"
/>

1. Enter a **Pipeline name**, such as `warehouse`, and select **Continue**.
2. Fill in the connection details and select **Check and continue**.
3. Select **Create pipeline**.
4. The first run starts by itself. If the pipeline's page says it has not run yet, select **Run now**.

  </Step>
  <Step title="Find it in Discover">

When the run finishes, open **Discover**. Your source's tables, topics or files are listed there, and you can search them alongside glossary terms, data products and teams:

<ThemedImg
  lightSrc="/img/quickstart-discover-light.png"
  darkSrc="/img/quickstart-discover-dark.png"
  alt="Discover listing cataloged assets with filters for kind, type and provider"
  size="window"
/>

  </Step>
</Steps>

## Next steps

- [Catalog your first data source](first-source.md): a sample database to describe, trace and ask an agent about.
- [Set up Ask Marmot](Configure/ask-marmot.md): connect a language model and ask about your catalog in plain words.
- [Self-host](Deploy/index.md): run Marmot for your team.
- [Plugins](Plugins/index.md): every system Marmot can catalog.
- [Search and the query language](queries.md): find assets precisely.
- Ask for help in the [Marmot Discord](https://discord.gg/TWCk7hVFN4).
