---
title: Catalog your first data source
description: Catalog a small sample PostgreSQL database, describe one of its tables, follow its lineage and ask an agent about it.
---

import { Steps, Step } from '@site/src/components/Steps';
import { ThemedImg } from '@site/src/components/ThemedImg';

# Catalog your first data source

Catalog a small marketplace database in PostgreSQL, then find a table, say what it means and who owns it, see what's built from it and ask an agent about it. The sample database runs next to the Marmot from the [quick start](quick-start.md), so nothing touches your own systems.

Marmot connects to the database to read its tables, columns and foreign keys. The database never connects to Marmot.

## Before you start

- Marmot is running from the [quick start](quick-start.md), with its `docker-compose.yaml`, and you can sign in as `admin`.

<Steps>
  <Step title="Add a sample database">

Save this as `marketplace.sql`, next to `docker-compose.yaml`. It creates sellers, listings and orders, with foreign keys between them, and a `gmv_daily` view of sales by day:

```sql
CREATE TABLE sellers (
  seller_id int PRIMARY KEY,
  display_name text NOT NULL
);
CREATE TABLE listings (
  listing_id int PRIMARY KEY,
  seller_id int REFERENCES sellers,
  title text NOT NULL,
  category text NOT NULL,
  price_gbp numeric(10,2) NOT NULL
);
CREATE TABLE orders (
  order_id int PRIMARY KEY,
  listing_id int REFERENCES listings,
  amount_gbp numeric(10,2) NOT NULL,
  placed_at timestamptz NOT NULL
);
CREATE VIEW gmv_daily AS
  SELECT o.placed_at::date AS day, l.category,
         sum(o.amount_gbp) AS gmv_gbp
  FROM orders o JOIN listings l USING (listing_id)
  GROUP BY 1, 2;

INSERT INTO sellers
  SELECT g, 'Seller ' || g FROM generate_series(1, 20) g;
INSERT INTO listings
  SELECT g, 1 + g % 20, 'Listing ' || g,
         (ARRAY['cycling', 'audio', 'outdoor'])[1 + g % 3], 10 + g
  FROM generate_series(1, 200) g;
INSERT INTO orders
  SELECT g, 1 + g % 200, 10 + g % 200,
         now() - (g % 30) * interval '1 day'
  FROM generate_series(1, 1000) g;
```

Add a `marketplace` service under `services:` in `docker-compose.yaml`. PostgreSQL runs the file when the database is first created:

```yaml
  marketplace:
    image: postgres:16-alpine
    environment:
      POSTGRES_USER: kelp
      POSTGRES_PASSWORD: kelp
      POSTGRES_DB: marketplace
    volumes:
      - ./marketplace.sql:/docker-entrypoint-initdb.d/marketplace.sql:ro
```

Start it:

```bash
docker compose up -d marketplace
```

  </Step>
  <Step title="Create a pipeline for it">

A pipeline is a plugin with its connection settings and, optionally, a schedule. Each run catalogs what the plugin finds.

1. In Marmot, open **Plugins** and pick **PostgreSQL** under **Add a source**.
2. Enter `marketplace` as the **Pipeline name** and select **Continue**.
3. Enter `marketplace` as the **Host**, `kelp` as the **User** and `kelp` as the **Password**. The **Port** is already 5432.
4. Optional: select **Test connection** to check that Marmot can reach the database.
5. Select **Check and continue**.
6. Leave **Run on a schedule** off for now and select **Create pipeline**.

The **Configure** step, filled in:

<ThemedImg
  lightSrc="/img/tutorial-configure-light.png"
  darkSrc="/img/tutorial-configure-dark.png"
  alt="The Configure step of a new PostgreSQL pipeline named marketplace, with host marketplace, port 5432, user kelp and a password filled in"
  size="panel"
/>

The host is `marketplace` because that's the service's name on the Docker Compose network. **Answer queries** is on, so agents and people can also query the sample database through Marmot, read only. Leave **Query Database** empty: queries then run in `marketplace`, the only database on this server that holds tables. See [Query your data](query-data.md).

  </Step>
  <Step title="Watch the first run">

The first run starts by itself. It takes a few seconds. To run it again later, select **Run now** on the pipeline's page. When the run finishes it shows what it added: two databases (`marketplace` and PostgreSQL's own `postgres`), the three tables and the view. See [Read pipeline runs](Populating/runs.md) for what a run records.

  </Step>
  <Step title="Find a table">

Open **Discover**. The six assets are listed, with filters for their type and provider down the side:

<ThemedImg
  lightSrc="/img/tutorial-discover-light.png"
  darkSrc="/img/tutorial-discover-dark.png"
  alt="Discover listing six PostgreSQL assets from the marketplace pipeline: the orders, sellers and listings tables, the gmv_daily view and the postgres and marketplace databases"
  size="window"
/>

Type `orders` in the search box, or narrow to tables with `@type: "table"`. The [query language](queries.md) can combine filters, such as `@provider: "postgresql" AND @type: "view"`. Select **orders** to open its page.

  </Step>
  <Step title="Say what it means and who owns it">

The plugin recorded the table's columns, row count and size, but not what a row means or who to ask about it.

1. Open the menu beside the name, select **Edit notes**, enter "One row per order a buyer places. Refunds stay as the original order." and save.
2. Select **Add owner** and choose yourself, or a team.
3. Select **Add tag** and enter `sales`.

The top of the page, with notes, an owner and a tag:

<ThemedImg
  lightSrc="/img/tutorial-asset-light.png"
  darkSrc="/img/tutorial-asset-dark.png"
  alt="The orders table's page with the notes One row per order a buyer places, Admin User as owner, the tag sales, and About this asset showing it was last synced from PostgreSQL"
  size="window"
/>

[Assets](assets.md) lists everything else you can add, such as links and documentation pages.

  </Step>
  <Step title="Follow its lineage">

Open **gmv_daily** and its **Lineage** tab. Marmot drew the view from the tables its query reads, and drew foreign keys from the table that holds the key to the table it points at:

<ThemedImg
  lightSrc="/img/tutorial-lineage-light.png"
  darkSrc="/img/tutorial-lineage-dark.png"
  alt="The lineage graph of gmv_daily, with edges from orders to listings and from both orders and listings to the gmv_daily view"
  size="panel"
/>

Everything downstream of `orders` is what breaks if you change it. Lineage from other tools, such as dbt models or Airflow jobs, joins the same graph. See [Lineage](lineage.md).

  </Step>
  <Step title="Ask an agent about it">

Connect an AI client such as Claude Code or Cursor to Marmot's MCP server, following [Connect an AI client](MCP/connect-a-client.md), and ask:

```text
Who owns the orders table, and what is built from it?
```

The agent searches Marmot and answers from what you added: the owner, the notes and the `gmv_daily` view downstream.

  </Step>
  <Step title="Keep it current">

Open the pipeline, select **Edit pipeline** and turn on **Run on a schedule**. New tables and columns then appear without anyone running it.

  </Step>
</Steps>

## Next steps

- [What Marmot works out by itself](what-marmot-works-out.md): the links, joins and counts that follow from here.
- [Plugins](Plugins/index.md): catalog your real databases, warehouses, dbt projects and streams.
- [Assign ownership across the catalog](ownership.md): teams that own the assets they look after.
- [Roll out Marmot to your team](rollout.md): from one source to a catalog people use.
