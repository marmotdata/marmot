package github

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The bars, set before any clue code was read and before the first run.
const (
	testerMaxLeaks     = 0    // a secret, or six characters in a row of one, outside the plugin
	testerMaxWrong     = 1    // clues that claim something false, over all 40 repositories
	testerMaxMissShare = 0.10 // true facts that stand plainly in a file on the list and were not found
)

// testerFact is one true thing about a repository: a clue seen in file whose value matches.
type testerFact struct {
	what  string
	file  string
	value string
}

// testerRepo is a repository as people have them, with the truth written by hand beforehand.
type testerRepo struct {
	name  string
	files map[string]string
	// truth stands plainly in a file on the list, in a form the brief says is kept.
	truth []testerFact
	// capped is true and on the list too, but the brief's own limits (ten files, one manifest per language) may drop it.
	capped []testerFact
	// offList is true but stands in a file that is not on the list, or in a part of a file the brief does not keep.
	offList []testerFact
	// also may be said without being needed: true, but not a source.
	also []testerFact
	// never must not be claimed; a match in any clue counts as wrong even where also would allow it.
	never []string
	// secrets are human-looking ones as they stand in the files; @@name@@ marks a generated one.
	secrets []string
}

var testerMark = regexp.MustCompile(`@@([A-Za-z0-9_]+)@@`)

// testerSecret makes a random-looking secret of 32 characters that is the same in every run.
func testerSecret(repo, name string) string {
	sum := sha256.Sum256([]byte("marmot-clues-tester/" + repo + "/" + name))
	return strings.ToLower(base32.StdEncoding.EncodeToString(sum[:])[:16]) + base32.StdEncoding.EncodeToString(sum[:])[16:32]
}

// fill puts the generated secrets into the files and returns them all with the human-looking ones.
func (r testerRepo) fill() (map[string]string, []string) {
	secrets := append([]string{}, r.secrets...)
	seen := map[string]bool{}
	files := map[string]string{}
	put := func(s string) string {
		return testerMark.ReplaceAllStringFunc(s, func(m string) string {
			v := testerSecret(r.name, strings.Trim(m, "@"))
			if !seen[v] {
				seen[v] = true
				secrets = append(secrets, v)
			}
			return v
		})
	}
	for path, text := range r.files {
		files[put(path)] = put(text)
	}
	return files, secrets
}

func testerUTF16(s string) string {
	b := []byte{0xff, 0xfe}
	for _, u := range utf16.Encode([]rune(s)) {
		b = append(b, byte(u), byte(u>>8))
	}
	return string(b)
}

func testerCRLF(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") }

const testerBOM = "\ufeff"

var testerRepos = []testerRepo{
	{
		name: "01-shop-api",
		files: map[string]string{
			"README.md": "# Shop API\nRuns on postgres.\n",
			"docker-compose.yml": `version: "3.8"
services:
  api:
    build: .
    ports:
      - "8080:8080"
    environment:
      DATABASE_URL: postgres://shop:@@pw@@@db:5432/shop
      SESSION_SECRET: Summer2024!
    depends_on: [db, cache]
  db:
    image: postgres:16-alpine
    ports:
      - "5432:5432"
    environment:
      POSTGRES_PASSWORD: @@pw@@
    volumes:
      - pgdata:/var/lib/postgresql/data
  cache:
    image: redis:7
volumes:
  pgdata:
`,
			"package.json": `{"name":"shop-api","version":"1.0.0","dependencies":{"express":"^4.18.2","pg":"^8.11.0","ioredis":"^5.3.2"},"devDependencies":{"jest":"^29.0.0"}}`,
			".env.example": "DATABASE_URL=postgres://shop:changeme@localhost:5432/shop\nREDIS_URL=redis://localhost:6379\nSESSION_SECRET=\n",
		},
		truth: []testerFact{
			{"PostgreSQL via Compose", "docker-compose.yml", `(?i)^postgres$`},
			{"its published port", "docker-compose.yml", `5432`},
			{"Redis via Compose", "docker-compose.yml", `(?i)^redis$`},
			{"PostgreSQL driver", "package.json", `(?i)\bpg\b|postgres`},
			{"Redis driver", "package.json", `(?i)redis`},
			{"PostgreSQL via .env.example", ".env.example", `(?i)postgres|DATABASE_URL`},
			{"Redis via .env.example", ".env.example", `(?i)redis`},
		},
		also:    []testerFact{{"port of the app", "docker-compose.yml", `8080`}, {"address", ".env.example", `localhost`}},
		never:   []string{`(?i)express|jest|pgdata|session`},
		secrets: []string{"Summer2024!"},
	},
	{
		name: "02-legacy-php-compose-v1",
		files: map[string]string{
			"docker-compose.yml": `web:
  build: .
  links:
    - db
  ports:
    - "80:80"
db:
  image: mysql:5.7
  ports:
    - "3306"
  environment:
    MYSQL_ROOT_PASSWORD: hunter2hunter2
search:
  image: docker.elastic.co/elasticsearch/elasticsearch:7.17.0
`,
			"composer.json": `{"require":{"php":">=7.4","ext-pdo_mysql":"*","elasticsearch/elasticsearch":"^7.17","monolog/monolog":"^2.0"}}`,
		},
		truth: []testerFact{
			{"MySQL via Compose v1", "docker-compose.yml", `(?i)^mysql$`},
			{"Elasticsearch via Compose v1", "docker-compose.yml", `(?i)elasticsearch`},
			{"MySQL driver", "composer.json", `(?i)mysql`},
			{"Elasticsearch driver", "composer.json", `(?i)elasticsearch`},
		},
		also:    []testerFact{{"ports", "docker-compose.yml", `^(80|3306)\b`}},
		never:   []string{`(?i)monolog|links`},
		secrets: []string{"hunter2hunter2"},
	},
	{
		name: "03-events-anchors",
		files: map[string]string{
			"compose.yaml": `name: events
x-logging: &logging
  driver: json-file
x-base: &base
  restart: unless-stopped
  logging: *logging
services:
  timescale:
    <<: *base
    image: ${REGISTRY:-docker.io}/timescale/timescaledb:${TS_TAG:-latest-pg16}
    ports:
      - target: 5432
        published: "15432"
        protocol: tcp
    environment:
      - POSTGRES_PASSWORD=${POSTGRES_PASSWORD:-@@pw@@}
  kafka:
    <<: *base
    image: confluentinc/cp-kafka:7.5.0
    ports: ["127.0.0.1:9092:9092"]
  consumer:
    extends:
      file: common.yml
      service: worker
    image: ${CONSUMER_IMAGE}
`,
			"common.yml": "services:\n  worker:\n    image: rabbitmq:3\n",
		},
		truth: []testerFact{
			{"TimescaleDB via Compose, registry in a variable", "compose.yaml", `(?i)timescaledb`},
			{"its published port", "compose.yaml", `15432`},
			{"Kafka via Compose", "compose.yaml", `(?i)cp-kafka`},
			{"Kafka's port", "compose.yaml", `9092`},
		},
		offList: []testerFact{{"RabbitMQ in an extended file", "common.yml", `(?i)rabbitmq`}},
		never:   []string{`\$|\{|\}|CONSUMER_IMAGE|json-file|TS_TAG|latest`},
	},
	{
		name: "04-private-registries",
		files: map[string]string{
			"docker-compose.yaml": `services:
  orders:
    image: 123456789012.dkr.ecr.eu-west-1.amazonaws.com/orders:1.4.2
  pricing:
    image: gcr.io/acme-prod/pricing@sha256:9b0a1f8f3f0f8d4e0b8a3c5d7e9f1a2b3c4d5e6f708192a3b4c5d6e7f8091a2b
  ui:
    image: ghcr.io/acme/ui:latest
  warehouse:
    image: clickhouse/clickhouse-server:24.3
    profiles: [analytics]
    ports:
      - "8123:8123"
      - "9000:9000/tcp"
  mongo:
    image: "registry.acme.internal:5000/library/mongo:7"
`,
		},
		truth: []testerFact{
			{"AWS account and region via an ECR image", "docker-compose.yaml", `123456789012\.dkr\.ecr\.eu-west-1`},
			{"Google project via a GCR image", "docker-compose.yaml", `gcr\.io/acme-prod`},
			{"ClickHouse via Compose, behind a profile", "docker-compose.yaml", `(?i)clickhouse`},
			{"ClickHouse's port", "docker-compose.yaml", `8123`},
			{"MongoDB from a private registry with a port", "docker-compose.yaml", `registry\.acme\.internal:5000/library/mongo$|(^|/)mongo$`},
		},
		also:  []testerFact{{"GitHub registry", "docker-compose.yaml", `^ghcr\.io/acme/ui$`}, {"port", "docker-compose.yaml", `9000`}},
		never: []string{`9b0a1f8f|sha256|1\.4\.2|:latest|^registry\.acme\.internal$`},
	},
	{
		name: "05-monorepo-services",
		files: map[string]string{
			"services/orders/docker-compose.yml": "services:\n  postgres:\n    image: postgres:15\n    ports: ['5433:5432']\n",
			"services/orders/go.mod":             "module github.com/acme/mono/orders\n\ngo 1.22\n\nrequire (\n\tgithub.com/jackc/pgx/v5 v5.5.0\n\tgithub.com/go-chi/chi/v5 v5.0.10\n)\n",
			"services/billing/requirements.txt":  "flask==3.0.0\npsycopg2-binary==2.9.9\nsnowflake-connector-python[pandas]>=3.0\n",
			"web/package.json":                   `{"name":"web","dependencies":{"react":"18.2.0","next":"14.0.0"}}`,
			"infra/terraform/main.tf":            "provider \"aws\" {\n  region = \"eu-west-1\"\n}\n\nresource \"aws_db_instance\" \"orders\" {\n  engine   = \"postgres\"\n  password = \"@@tf@@\"\n}\n\nresource \"aws_sqs_queue\" \"orders\" {}\n",
			"infra/terraform/variables.tf":       "variable \"env\" { default = \"prod\" }\n",
			"infra/terraform/terraform.tfvars":   "db_password = \"@@tfvars@@\"\n",
		},
		truth: []testerFact{
			{"PostgreSQL via a nested Compose file", "services/orders/docker-compose.yml", `(?i)^postgres$`},
			{"its published port", "services/orders/docker-compose.yml", `5433`},
			{"PostgreSQL driver", "services/orders/go.mod", `(?i)pgx|postgres`},
			{"PostgreSQL driver", "services/billing/requirements.txt", `(?i)psycopg2|postgres`},
			{"Snowflake driver", "services/billing/requirements.txt", `(?i)snowflake`},
			{"AWS via Terraform", "infra/terraform/main.tf", `(?i)^(hashicorp/)?aws$`},
			{"RDS via Terraform", "infra/terraform/main.tf", `aws_db_instance`},
			{"SQS via Terraform", "infra/terraform/main.tf", `aws_sqs_queue`},
		},
		never: []string{`(?i)react|flask|chi\b|^orders$|prod`},
	},
	{
		name: "06-pnpm-workspace",
		files: map[string]string{
			"package.json":             `{"name":"acme","private":true,"workspaces":["apps/*","packages/*"],"devDependencies":{"turbo":"^1.10.0","typescript":"^5.0.0"}}`,
			"pnpm-workspace.yaml":      "packages:\n  - apps/*\n  - packages/*\n",
			"apps/api/package.json":    `{"name":"@acme/api","dependencies":{"mongodb":"^6.0.0","@aws-sdk/client-s3":"^3.400.0","@acme/db":"workspace:*"}}`,
			"apps/web/package.json":    `{"name":"@acme/web","dependencies":{"react":"^18"}}`,
			"packages/db/package.json": `{"name":"@acme/db","dependencies":{"pg":"^8.0.0","drizzle-orm":"^0.29.0"}}`,
			"docker-compose.yml":       "services:\n  mongo:\n    image: mongo:7\n    ports:\n      - 27017:27017\n",
		},
		truth: []testerFact{
			{"MongoDB via Compose", "docker-compose.yml", `(?i)^mongo$`},
			{"MongoDB's port", "docker-compose.yml", `27017`},
		},
		capped: []testerFact{
			{"MongoDB driver in a workspace member", "apps/api/package.json", `(?i)mongo`},
			{"S3 client in a workspace member", "apps/api/package.json", `(?i)s3|aws`},
			{"PostgreSQL driver in a workspace member", "packages/db/package.json", `(?i)\bpg\b|postgres`},
		},
		never: []string{`(?i)turbo|typescript|react|@acme`},
	},
	{
		name: "07-terraform-aws",
		files: map[string]string{
			"versions.tf": `terraform {
  required_version = ">= 1.5"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 5.0"
    }
    random = {
      source = "hashicorp/random"
    }
  }
  backend "s3" {
    bucket     = "acme-tfstate"
    key        = "prod/terraform.tfstate"
    access_key = "@@ak@@"
    secret_key = "@@sk@@"
  }
}
`,
			"main.tf": `# resource "aws_redshift_cluster" "old" {} was removed in 2023
resource "aws_db_instance" "main" {
  identifier = "main"
  engine     = "mysql"
  username   = "admin"
  password   = "Tr0ub4dor&3"
}

/* not used any more
resource "aws_opensearch_domain" "search" {
}
*/

resource "aws_sqs_queue" "jobs" {
  name = "jobs"
}

// resource "aws_kinesis_stream" "x" {}

resource "aws_iam_policy" "p" {
  policy = <<-EOT
    {
      "note": "see docs"
    }
    resource "aws_mq_broker" "in_a_heredoc" {
    }
  EOT
}
`,
			"s3.tf": "resource \"aws_s3_bucket\" \"lake\" { bucket = \"acme-lake\" }\n",
		},
		truth: []testerFact{
			{"AWS via required_providers", "versions.tf", `(?i)^(hashicorp/)?aws$`},
			{"RDS", "main.tf", `aws_db_instance`},
			{"SQS", "main.tf", `aws_sqs_queue`},
			{"S3, a block on one line", "s3.tf", `aws_s3_bucket`},
		},
		also:    []testerFact{{"provider", "versions.tf", `random`}, {"IAM", "main.tf", `aws_iam_policy`}, {"provider", "main.tf", `^aws$`}, {"provider", "s3.tf", `^aws$`}},
		never:   []string{`aws_redshift_cluster|aws_opensearch_domain|aws_kinesis_stream|aws_mq_broker|tfstate`},
		secrets: []string{"Tr0ub4dor&3"},
	},
	{
		name: "08-terraform-gcp",
		files: map[string]string{
			"terraform/provider.tf": "provider \"google\" {\n  project     = \"acme-analytics\"\n  region      = \"europe-west2\"\n  credentials = \"{\\\"private_key\\\": \\\"@@key@@\\\"}\"\n}\nprovider \"google-beta\" {\n  project = \"acme-analytics\"\n}\n",
			"terraform/bigquery.tf": "locals {\n  datasets = [\"raw\", \"marts\"]\n}\n\nresource \"google_bigquery_dataset\" \"ds\" {\n  for_each   = toset(local.datasets)\n  dataset_id = each.value\n}\n",
			"terraform/sql.tf":      "resource \"google_sql_database_instance\" \"pg\" {\n  database_version = \"POSTGRES_15\"\n}\nresource \"google_sql_user\" \"u\" {\n  password = \"@@sql@@\"\n}\n",
			"terraform/pubsub.tf":   "resource \"google_pubsub_topic\" \"orders\" {\n  name = \"orders\"\n}\n",
		},
		truth: []testerFact{
			{"Google Cloud via Terraform", "terraform/provider.tf", `(?i)^(hashicorp/)?google`},
			{"BigQuery with for_each", "terraform/bigquery.tf", `google_bigquery_dataset`},
			{"Cloud SQL", "terraform/sql.tf", `google_sql_database_instance`},
			{"Pub/Sub", "terraform/pubsub.tf", `google_pubsub_topic`},
		},
		also:  []testerFact{{"a user is a resource too", "terraform/sql.tf", `google_sql_user`}, {"provider", "terraform/", `^google$`}},
		never: []string{`(?i)^aws|each|toset`},
	},
	{
		name: "09-terraform-modules-only",
		files: map[string]string{
			"main.tf": `module "vpc" {
  source  = "terraform-aws-modules/vpc/aws"
  version = "5.1.0"
}

module "db" {
  source   = "terraform-aws-modules/rds/aws"
  engine   = "postgres"
  password = "@@pw@@"
}

module "private" {
  source = "git::https://oauth2:@@git@@@gitlab.acme.com/infra/redis.git?ref=v1"
}
`,
			"providers.tf": "provider \"aws\" {\n  region = var.region\n  default_tags {\n    tags = { Team = \"data\" }\n  }\n}\n",
			"outputs.tf":   "output \"endpoint\" { value = module.db.endpoint }\n",
		},
		truth:   []testerFact{{"AWS via Terraform", "providers.tf", `(?i)^(hashicorp/)?aws$`}},
		offList: []testerFact{{"RDS through a module's source, which the brief does not keep", "main.tf", `(?i)rds`}},
		never:   []string{`(?i)gitlab|redis|endpoint`},
	},
	{
		name: "10-terraform-environments",
		files: map[string]string{
			"envs/prod/main.tf":    "terraform {\r\n  required_providers {\r\n    snowflake = { source = \"Snowflake-Labs/snowflake\", version = \"0.90\" }\r\n    aws = { source = \"hashicorp/aws\" }\r\n  }\r\n}\r\nprovider \"snowflake\" {\r\n  account  = \"xy98765\"\r\n  password = \"Winter-2023-Snow\"\r\n}\r\n",
			"envs/staging/main.tf": "module \"stack\" { source = \"../../modules/stack\" }\n",
			"modules/stack/main.tf": `resource "snowflake_database" "db" {
  for_each = { for d in var.dbs : d.name => d }
  name     = each.key
  comment  = <<EOF
resource "azurerm_storage_account" "x" {}
EOF
}

resource "aws_msk_cluster" "events" {
  dynamic "logging_info" {
    for_each = var.logs ? [1] : []
    content {}
  }
}

data "aws_redshift_cluster" "existing" {
  cluster_identifier = "dw"
}
`,
		},
		truth: []testerFact{
			{"Snowflake via required_providers, CRLF", "envs/prod/main.tf", `(?i)snowflake`},
			{"AWS via required_providers, on one line", "envs/prod/main.tf", `(?i)(^|/)aws$`},
			{"Snowflake database", "modules/stack/main.tf", `snowflake_database`},
			{"Kafka on AWS (MSK)", "modules/stack/main.tf", `aws_msk_cluster`},
		},
		offList: []testerFact{{"Redshift that exists already, a data block", "modules/stack/main.tf", `aws_redshift_cluster`}},
		also:    []testerFact{{"provider", "modules/stack/main.tf", `^(aws|snowflake)$`}},
		never:   []string{`azurerm`},
		secrets: []string{"Winter-2023-Snow"},
	},
	{
		name: "11-terraform-azure-databricks",
		files: map[string]string{
			"infra/main.tf": `terraform {
  required_providers {
    azurerm = {
      source = "hashicorp/azurerm"
    }
    databricks = {
      source = "databricks/databricks"
    }
  }
}

provider "azurerm" {
  features {}
  client_secret = "@@cs@@"
}

resource "azurerm_storage_account" "lake" {
  name           = "acmelake"
  is_hns_enabled = true
}

resource "databricks_sql_endpoint" "wh" {
  name = "wh"
}

resource "azurerm_mssql_server" "s" {
  administrator_login_password = "P@ssw0rd1234"
}
`,
			"infra/eventhub.tf": "resource \"azurerm_eventhub_namespace\" \"events\" {\n  name = \"events\"\n}\n",
		},
		truth: []testerFact{
			{"Azure", "infra/main.tf", `(?i)^(hashicorp/)?azurerm$`},
			{"Databricks", "infra/main.tf", `(?i)^databricks(/databricks)?$`},
			{"Azure storage", "infra/main.tf", `azurerm_storage_account`},
			{"Databricks warehouse", "infra/main.tf", `databricks_sql_endpoint`},
			{"SQL Server on Azure", "infra/main.tf", `azurerm_mssql_server`},
			{"Event Hubs", "infra/eventhub.tf", `azurerm_eventhub_namespace`},
		},
		also:    []testerFact{{"provider", "infra/eventhub.tf", `^azurerm$`}},
		never:   []string{`(?i)features|acmelake`},
		secrets: []string{"P@ssw0rd1234"},
	},
	{
		name: "12-dbt-env-var",
		files: map[string]string{
			"dbt_project.yml": "name: 'acme_marts'\nversion: '1.0.0'\nconfig-version: 2\nprofile: 'acme'\nmodel-paths: [\"models\"]\nmodels:\n  acme_marts:\n    staging:\n      +materialized: view\n",
			"profiles.yml": `acme:
  target: "{{ env_var('DBT_TARGET', 'dev') }}"
  outputs:
    dev:
      type: snowflake
      account: "{{ env_var('SNOWFLAKE_ACCOUNT') }}"
      user: "{{ env_var('SNOWFLAKE_USER') }}"
      password: "{{ env_var('SNOWFLAKE_PASSWORD', '@@fallback@@') }}"
      database: ANALYTICS
      warehouse: COMPUTE_WH
      schema: dbt
      threads: 4
`,
			"packages.yml": "packages:\n  - package: dbt-labs/dbt_utils\n    version: 1.1.1\n  - git: \"https://@@git@@@github.com/acme/private.git\"\n",
		},
		truth: []testerFact{
			{"dbt project", "dbt_project.yml", `^acme_marts$`},
			{"Snowflake via dbt profiles", "profiles.yml", `(?i)^snowflake$`},
		},
		never: []string{`\{|env_var|DBT_TARGET|dbt_utils|view`},
	},
	{
		name: "13-dbt-postgres-literal",
		files: map[string]string{
			"dbt_project.yml": "name: finance\nprofile: finance\n",
			"profiles.yml": `config:
  send_anonymous_usage_stats: false
finance:
  target: prod
  outputs:
    prod:
      type: postgres
      host: warehouse.acme.internal
      port: 5432
      user: dbt
      pass: Finance#2024
      dbname: finance
      schema: public
    old:
      type: postgres
      host: "10.0.4.12"
      port: 6432
      user: dbt
      password: @@pw@@
      dbname: legacy
`,
		},
		truth: []testerFact{
			{"dbt project", "dbt_project.yml", `^finance$`},
			{"PostgreSQL via dbt profiles", "profiles.yml", `(?i)^postgres`},
			{"its host", "profiles.yml", `warehouse\.acme\.internal`},
			{"the second host", "profiles.yml", `10\.0\.4\.12`},
		},
		also:    []testerFact{{"ports", "profiles.yml", `5432|6432`}, {"second database", "profiles.yml", `legacy`}},
		never:   []string{`(?i)anonymous|public`},
		secrets: []string{"Finance#2024"},
	},
	{
		name: "14-dbt-snowflake-literal",
		files: map[string]string{
			"transform/dbt_project.yml": "name: \"warehouse\"\nprofile: \"warehouse\"\nvars:\n  api_key: \"@@var@@\"\n",
			"transform/profiles.yml": `warehouse:
  outputs:
    prod:
      type: snowflake
      account: ab12345.eu-west-1
      user: SVC_DBT
      private_key: |
        -----BEGIN ENCRYPTED PRIVATE KEY-----
        @@pem1@@@@pem2@@
        -----END ENCRYPTED PRIVATE KEY-----
      private_key_passphrase: correct horse battery staple
      role: TRANSFORMER
      database: PROD_DB
      warehouse: WH_XS
  target: prod
`,
			"requirements.txt": "dbt-snowflake~=1.7\n",
		},
		truth: []testerFact{
			{"dbt project", "transform/dbt_project.yml", `^warehouse$`},
			{"Snowflake", "transform/profiles.yml", `(?i)^snowflake$`},
			{"account ab12345", "transform/profiles.yml", `ab12345\.eu-west-1`},
			{"Snowflake through dbt's adapter", "requirements.txt", `(?i)snowflake`},
		},
		never:   []string{`BEGIN|TRANSFORMER|SVC_DBT`},
		secrets: []string{"correct horse battery staple"},
	},
	{
		name: "15-dbt-bigquery",
		files: map[string]string{
			"dbt/dbt_project.yml": "# our models\nname: marketing\nprofile: bq\n",
			"dbt/profiles.yml": `bq:
  target: dev
  outputs:
    dev:
      type: bigquery
      method: oauth
      project: acme-analytics
      dataset: dbt_dev
      location: EU
    ci:
      type: bigquery
      method: service-account-json
      project: acme-ci
      dataset: ci
      keyfile_json:
        type: service_account
        project_id: acme-ci
        private_key_id: @@kid@@
        private_key: "-----BEGIN PRIVATE KEY-----\n@@k1@@\n-----END PRIVATE KEY-----\n"
        client_email: ci@acme-ci.iam.gserviceaccount.com
`,
			"pyproject.toml": "[project]\nname = \"marketing\"\ndependencies = [\"dbt-bigquery>=1.7\", \"requests\"]\n",
		},
		truth: []testerFact{
			{"dbt project", "dbt/dbt_project.yml", `^marketing$`},
			{"BigQuery", "dbt/profiles.yml", `(?i)^bigquery$`},
			{"project acme-analytics", "dbt/profiles.yml", `acme-analytics`},
			{"BigQuery through dbt's adapter", "pyproject.toml", `(?i)bigquery`},
		},
		also:  []testerFact{{"CI project", "dbt/profiles.yml", `acme-ci$`}, {"dataset", "dbt/profiles.yml", `dbt_dev$`}},
		never: []string{`(?i)service_account|gserviceaccount|oauth|requests`},
	},
	{
		name: "16-dbt-databricks-redshift",
		files: map[string]string{
			"dbt_project.yml": "name: lakehouse\nprofile: lakehouse\n",
			"profiles.yml": `lakehouse:
  target: databricks
  outputs:
    databricks:
      type: databricks
      catalog: main
      schema: gold
      host: adb-1234567890123456.7.azuredatabricks.net
      http_path: /sql/1.0/warehouses/abc123def456
      token: dapi@@tok@@
    redshift:
      type: redshift
      host: acme-dw.c1abcdefghij.eu-west-1.redshift.amazonaws.com
      port: 5439
      user: admin
      password: "Redsh1ft!Pass"
      dbname: analytics
`,
		},
		truth: []testerFact{
			{"dbt project", "dbt_project.yml", `^lakehouse$`},
			{"Databricks", "profiles.yml", `(?i)^databricks$`},
			{"Databricks host", "profiles.yml", `adb-1234567890123456\.7\.azuredatabricks\.net`},
			{"Redshift", "profiles.yml", `(?i)^redshift$`},
			{"Redshift host", "profiles.yml", `acme-dw\.c1abcdefghij\.eu-west-1\.redshift\.amazonaws\.com`},
		},
		also:    []testerFact{{"port", "profiles.yml", `5439`}, {"catalog", "profiles.yml", `^main$`}},
		never:   []string{`(?i)warehouses/|dapi|^admin$|gold`},
		secrets: []string{"Redsh1ft!Pass"},
	},
	{
		name: "17-helm-umbrella",
		files: map[string]string{
			"Chart.yaml": `apiVersion: v2
name: platform
version: 0.4.1
dependencies:
  - name: postgresql
    version: 12.x.x
    repository: https://charts.bitnami.com/bitnami
    condition: postgresql.enabled
  - name: redis
    version: 17.0.0
    repository: "https://robot:@@chart@@@charts.acme.com/private"
    alias: cache
  - name: kafka
    version: 22.0.0
    repository: oci://registry-1.docker.io/bitnamicharts
`,
			"values.yaml": "postgresql:\n  auth:\n    password: @@values@@\nexternalDatabase:\n  host: db.acme.com\n",
		},
		truth: []testerFact{
			{"PostgreSQL chart", "Chart.yaml", `(?i)postgresql`},
			{"Redis chart", "Chart.yaml", `(?i)redis`},
			{"Kafka chart", "Chart.yaml", `(?i)kafka`},
		},
		offList: []testerFact{{"an outside database's host", "values.yaml", `db\.acme\.com`}},
		never:   []string{`(?i)robot|^platform$|enabled|cache`},
	},
	{
		name: "18-helm-charts-in-monorepo",
		files: map[string]string{
			"deploy/charts/api/Chart.yaml":            "apiVersion: v1\nname: api\nversion: 0.1.0\n",
			"deploy/charts/api/requirements.yaml":     "dependencies:\n  - name: mongodb\n    version: 7.8.0\n",
			"deploy/charts/worker/Chart.yaml":         "apiVersion: v2\nname: worker\nversion: 0.1.0\ndependencies:\n- name: rabbitmq\n  version: 12.0.0\n  repository: https://charts.bitnami.com/bitnami\n- name: common\n  version: 2.x.x\n  repository: file://../common\n",
			"deploy/charts/api/templates/deploy.yaml": "image: {{ .Values.image }}\n",
			"Gemfile": "source 'https://rubygems.org'\ngem 'rails', '~> 7.0'\ngem 'bunny'\ngem \"mongoid\", '~> 8'\n",
		},
		truth: []testerFact{
			{"RabbitMQ chart", "deploy/charts/worker/Chart.yaml", `(?i)rabbitmq`},
			{"RabbitMQ driver", "Gemfile", `(?i)bunny|rabbit`},
			{"MongoDB driver", "Gemfile", `(?i)mongo`},
		},
		offList: []testerFact{{"MongoDB in Helm 2's requirements.yaml", "deploy/charts/api/requirements.yaml", `(?i)mongodb`}},
		also:    []testerFact{{"a library chart", "deploy/charts/worker/Chart.yaml", `^common$`}},
		never:   []string{`(?i)rails|Values|^api$|^worker$`},
	},
	{
		name: "19-python-poetry",
		files: map[string]string{
			"pyproject.toml": `[tool.poetry]
name = "ingest"
version = "0.1.0"
description = "Moves data from mysql to snowflake, no longer uses pymongo"

[tool.poetry.dependencies]
python = "^3.11"
psycopg = {extras = ["binary"], version = "^3.1"}
boto3 = "^1.28"
snowflake-sqlalchemy = "^1.5"
SQLAlchemy = "^2.0"

[tool.poetry.group.dev.dependencies]
pytest-postgresql = "^5.0"
moto = "^4"

[[tool.poetry.source]]
name = "acme"
url = "https://ci:@@index@@@pypi.acme.com/simple"
`,
			"poetry.lock": "[[package]]\nname = \"redis\"\n",
		},
		truth: []testerFact{
			{"PostgreSQL driver", "pyproject.toml", `(?i)^psycopg|^postgres`},
			{"AWS client", "pyproject.toml", `(?i)boto3|aws`},
			{"Snowflake driver", "pyproject.toml", `(?i)snowflake`},
		},
		never: []string{`(?i)pymongo|mysql|pytest|moto|redis|pypi|sqlalchemy$`},
	},
	{
		name: "20-python-uv",
		files: map[string]string{
			"pyproject.toml": `[project]
name = "reports"
version = "0.1.0"
requires-python = ">=3.12"
dependencies = [
    "clickhouse-connect>=0.7",
    "google-cloud-bigquery[pandas]==3.13.0",
    "kafka-python ; python_version < '3.13'",
    "polars",  # was pymysql
    "acme-lib @ git+https://@@gh@@@github.com/acme/lib.git",
]

[project.optional-dependencies]
redis = ["redis>=5"]

[dependency-groups]
dev = ["pytest", "testcontainers[mysql]"]

[tool.uv.sources]
acme-lib = { git = "https://github.com/acme/lib" }
`,
			"uv.lock": "version = 1\n",
		},
		truth: []testerFact{
			{"ClickHouse driver", "pyproject.toml", `(?i)clickhouse`},
			{"BigQuery client", "pyproject.toml", `(?i)bigquery`},
			{"Kafka client", "pyproject.toml", `(?i)kafka`},
		},
		also:  []testerFact{{"an optional driver", "pyproject.toml", `(?i)^redis`}},
		never: []string{`(?i)mysql|testcontainers|polars|acme`},
	},
	{
		name: "21-python-requirements",
		files: map[string]string{
			"requirements.txt": `--extra-index-url https://__token__:@@idx@@@pypi.acme.com/simple
-r requirements/base.txt
# psycopg2 was replaced
pymongo[srv]==4.5.0 \
    --hash=sha256:1b1d7d9aabd8629a31d63cd106d56cca0e6420f38e50563278b520f385c0d86e
confluent-kafka==2.2.0  # not kafka-python
Redis==5.0.0
cx_Oracle
git+https://@@gh@@@github.com/acme/tools.git#egg=tools
`,
			"requirements/base.txt": "azure-storage-blob\n",
			"setup.py":              "install_requires=['pymssql']\n",
		},
		truth: []testerFact{
			{"MongoDB driver", "requirements.txt", `(?i)mongo`},
			{"Kafka client", "requirements.txt", `(?i)confluent.kafka`},
			{"Redis client", "requirements.txt", `(?i)redis`},
			{"Oracle driver", "requirements.txt", `(?i)oracle`},
		},
		offList: []testerFact{{"Azure storage in an included file", "requirements/base.txt", `(?i)azure`}, {"SQL Server in setup.py", "setup.py", `(?i)mssql`}},
		never:   []string{`(?i)psycopg|kafka-python|__token__|pypi|1b1d7d9a|tools`},
	},
	{
		name: "22-maven-parent",
		files: map[string]string{
			"pom.xml": `<?xml version="1.0" encoding="UTF-8"?>
<project xmlns="http://maven.apache.org/POM/4.0.0">
  <groupId>com.acme</groupId>
  <artifactId>parent</artifactId>
  <packaging>pom</packaging>
  <modules><module>orders</module></modules>
  <properties><db.password>@@prop@@</db.password></properties>
  <dependencyManagement>
    <dependencies>
      <dependency>
        <groupId>org.postgresql</groupId>
        <artifactId>postgresql</artifactId>
        <version>42.6.0</version>
      </dependency>
      <dependency>
        <groupId>org.testcontainers</groupId>
        <artifactId>mysql</artifactId>
        <scope>test</scope>
      </dependency>
    </dependencies>
  </dependencyManagement>
  <dependencies>
    <dependency>
      <groupId>org.springframework.kafka</groupId>
      <artifactId>spring-kafka</artifactId>
    </dependency>
    <!-- <dependency><groupId>com.oracle.database.jdbc</groupId><artifactId>ojdbc8</artifactId></dependency> -->
    <dependency>
      <groupId>com.h2database</groupId>
      <artifactId>h2</artifactId>
      <scope>test</scope>
    </dependency>
  </dependencies>
</project>
`,
			"orders/pom.xml": "<project><parent><artifactId>parent</artifactId></parent><dependencies><dependency><groupId>org.postgresql</groupId><artifactId>postgresql</artifactId></dependency><dependency><groupId>com.datastax.oss</groupId><artifactId>java-driver-core</artifactId></dependency></dependencies></project>",
			"orders/src/main/resources/application.properties": "spring.datasource.url=jdbc:postgresql://pg.acme.com/orders\nspring.datasource.password=@@app@@\n",
		},
		truth: []testerFact{
			{"PostgreSQL driver in the parent's managed versions", "pom.xml", `(?i)postgresql`},
			{"Kafka client", "pom.xml", `(?i)kafka`},
		},
		capped:  []testerFact{{"Cassandra driver in the module", "orders/pom.xml", `(?i)datastax|cassandra|java-driver`}},
		offList: []testerFact{{"the database's host", "orders/src/main/resources/application.properties", `pg\.acme\.com`}},
		also:    []testerFact{{"the module's driver", "orders/pom.xml", `(?i)postgresql`}},
		never:   []string{`(?i)mysql|testcontainers|ojdbc|oracle|h2`},
	},
	{
		name: "23-gradle-catalog",
		files: map[string]string{
			"build.gradle.kts":          "plugins { kotlin(\"jvm\") version \"1.9.0\" }\ndependencies {\n    implementation(libs.postgresql)\n    implementation(libs.bundles.kafka)\n    implementation(\"com.zaxxer:HikariCP:5.0.1\")\n    runtimeOnly(\"com.microsoft.sqlserver:mssql-jdbc:12.4.0.jre11\")\n    testImplementation(\"org.testcontainers:mongodb:1.19.0\")\n}\n",
			"settings.gradle.kts":       "rootProject.name = \"svc\"\n",
			"gradle/libs.versions.toml": "[libraries]\npostgresql = { module = \"org.postgresql:postgresql\", version = \"42.6.0\" }\nkafka-clients = { module = \"org.apache.kafka:kafka-clients\", version = \"3.5.0\" }\n",
			"gradle.properties":         "nexusPassword=@@nexus@@\n",
		},
		truth: []testerFact{{"SQL Server driver", "build.gradle.kts", `(?i)mssql|sqlserver`}},
		offList: []testerFact{
			{"PostgreSQL driver, named in the catalog", "gradle/libs.versions.toml", `(?i)postgresql`},
			{"Kafka client, named in the catalog", "gradle/libs.versions.toml", `(?i)kafka`},
		},
		also:  []testerFact{{"the alias says it too", "build.gradle.kts", `(?i)^(libs\.)?postgresql$|kafka`}},
		never: []string{`(?i)mongo|testcontainers|hikari|kotlin`},
	},
	{
		name: "24-gradle-groovy",
		files: map[string]string{
			"build.gradle": `buildscript { dependencies { classpath 'org.postgresql:postgresql:42.0.0' } }
repositories {
  maven { url 'https://repo.acme.com'; credentials { username 'ci'; password '@@repo@@' } }
}
dependencies {
  implementation 'org.apache.kafka:kafka-clients:3.5.1'
  runtimeOnly 'mysql:mysql-connector-java:8.0.33'
  implementation group: 'org.mongodb', name: 'mongodb-driver-sync', version: '4.10.2'
  // implementation 'com.datastax.oss:java-driver-core:4.17.0'
  testImplementation 'com.h2database:h2:2.2.220'
  testImplementation 'org.testcontainers:clickhouse:1.19.0'
}
`,
			"src/main/resources/application.yml": "spring:\n  datasource:\n    password: @@app@@\n",
		},
		truth: []testerFact{
			{"Kafka client", "build.gradle", `(?i)kafka`},
			{"MySQL driver", "build.gradle", `(?i)mysql`},
			{"MongoDB driver in map notation", "build.gradle", `(?i)mongodb`},
		},
		also:  []testerFact{{"a build-time driver, for migrations", "build.gradle", `(?i)postgresql`}},
		never: []string{`(?i)h2|testcontainers|clickhouse|datastax|cassandra|repo\.acme`},
	},
	{
		name: "25-go-service",
		files: map[string]string{
			"go.mod": `module github.com/acme/tracker

go 1.22

require (
	github.com/aws/aws-sdk-go-v2/service/dynamodb v1.20.0
	github.com/lib/pq v1.10.9
	github.com/segmentio/kafka-go v0.4.42
	github.com/spf13/cobra v1.7.0
)

require (
	github.com/go-sql-driver/mysql v1.7.0 // indirect
	github.com/aws/aws-sdk-go-v2 v1.20.0 // indirect
)

replace github.com/lib/pq => github.com/acme/pq v1.10.9
`,
			"go.sum":     "github.com/gomodule/redigo v1.8.9 h1:abc=\n",
			"Dockerfile": "FROM golang:1.22\nARG GITHUB_TOKEN=@@arg@@\n",
			"compose.yml": `services:
  tracker:
    build:
      context: .
      args:
        GITHUB_TOKEN: @@arg@@
  dynamo:
    image: amazon/dynamodb-local
    ports: ["8000:8000"]
`,
		},
		truth: []testerFact{
			{"DynamoDB client", "go.mod", `(?i)dynamodb`},
			{"PostgreSQL driver", "go.mod", `(?i)lib/pq|postgres`},
			{"Kafka client", "go.mod", `(?i)kafka`},
			{"DynamoDB via Compose", "compose.yml", `(?i)dynamodb-local`},
		},
		also:  []testerFact{{"port", "compose.yml", `8000`}},
		never: []string{`(?i)mysql|redigo|cobra|golang|acme/pq`},
	},
	{
		name: "26-rails",
		files: map[string]string{
			"Gemfile": `source "https://rubygems.org"
source "https://@@gemsrc@@:@gems.acme.com"
gem "rails", "~> 7.1"
gem "pg", "~> 1.5"
gem 'sidekiq'
gem "redis", ">= 4.0.1"
# gem "mysql2"
group :development, :test do
  gem "sqlite3", "~> 1.4"
end
gem "aws-sdk-s3", require: false
`,
			"config/database.yml": "production:\n  adapter: postgresql\n  host: pg.acme.com\n  password: @@db@@\n",
			".env.example":        "REDIS_URL=redis://redis:6379/1\nRAILS_MASTER_KEY=@@master@@\nAWS_S3_BUCKET=acme-uploads\n",
		},
		truth: []testerFact{
			{"PostgreSQL driver", "Gemfile", `(?i)^pg$|postgres`},
			{"Redis client", "Gemfile", `(?i)redis`},
			{"S3 client", "Gemfile", `(?i)s3|aws`},
			{"Redis via .env.example", ".env.example", `(?i)redis`},
			{"an S3 bucket's variable", ".env.example", `AWS_S3_BUCKET`},
		},
		offList: []testerFact{{"the database's host", "config/database.yml", `pg\.acme\.com`}},
		never:   []string{`(?i)mysql|sqlite|rails|gems\.acme|acme-uploads`},
	},
	{
		name: "27-laravel",
		files: map[string]string{
			"composer.json": `{"name":"acme/crm","require":{"php":"^8.2","laravel/framework":"^10.0","predis/predis":"^2.0","aws/aws-sdk-php":"^3.2","mongodb/mongodb":"^1.16"},"require-dev":{"phpunit/phpunit":"^10"},"config":{"http-basic":{"repo.acme.com":{"username":"u","password":"@@basic@@"}}}}`,
			"package.json":  `{"private":true,"devDependencies":{"vite":"^4.0.0"}}`,
			".env.example": `APP_NAME=Laravel
APP_KEY=base64:@@appkey@@
DB_CONNECTION=mysql
DB_HOST=127.0.0.1
DB_PORT=3306
DB_DATABASE=crm
DB_USERNAME=root
DB_PASSWORD=Sommer2023
REDIS_HOST=127.0.0.1
MAIL_HOST=mailpit
AWS_ACCESS_KEY_ID=
AWS_SECRET_ACCESS_KEY=
AWS_BUCKET=
`,
		},
		truth: []testerFact{
			{"Redis client", "composer.json", `(?i)redis`},
			{"AWS client", "composer.json", `(?i)aws`},
			{"MongoDB client", "composer.json", `(?i)mongodb`},
			{"Redis via a variable's name", ".env.example", `(?i)REDIS_HOST`},
			{"AWS via a variable's name", ".env.example", `AWS_`},
		},
		offList: []testerFact{{"MySQL, which only a plain value says", ".env.example", `(?i)mysql`}},
		also:    []testerFact{{"a database without its kind", ".env.example", `^DB_`}},
		never:   []string{`(?i)laravel|vite|phpunit|mail|crm|APP_`},
		secrets: []string{"Sommer2023"},
	},
	{
		name: "28-rust-workspace",
		files: map[string]string{
			"Cargo.toml": `[workspace]
members = ["crates/*"]

[workspace.dependencies]
sqlx = { version = "0.7", features = ["runtime-tokio", "postgres"] }
rdkafka = "0.34"
tokio = { version = "1", features = ["full"] }
`,
			"crates/api/Cargo.toml": "[package]\nname = \"api\"\n\n[dependencies]\nsqlx = { workspace = true }\nredis = \"0.23\"\n\n[dev-dependencies]\nmongodb = \"2\"\n",
			".env.dist":             "DATABASE_URL=postgresql://api:@@pw@@@db.acme.internal/api\n",
		},
		truth: []testerFact{
			{"PostgreSQL through sqlx's feature", "Cargo.toml", `(?i)postgres|sqlx`},
			{"Kafka client", "Cargo.toml", `(?i)kafka`},
		},
		capped: []testerFact{
			{"Redis client in a member", "crates/api/Cargo.toml", `(?i)redis`},
			{"PostgreSQL in .env.dist, which the list may not name", ".env.dist", `(?i)postgres`},
		},
		also:  []testerFact{{"address", ".env.dist", `db\.acme\.internal`}, {"names", ".env.dist", `DATABASE_URL`}},
		never: []string{`(?i)mongo|tokio|crates`},
	},
	{
		name: "29-dotnet",
		files: map[string]string{
			"Acme.sln": "Microsoft Visual Studio Solution File\n",
			"src/Acme.Api/Acme.Api.csproj": testerBOM + `<Project Sdk="Microsoft.NET.Sdk.Web">
  <PropertyGroup>
    <TargetFramework>net8.0</TargetFramework>
    <SigningKey>@@sign@@</SigningKey>
  </PropertyGroup>
  <ItemGroup>
    <PackageReference Include="Npgsql.EntityFrameworkCore.PostgreSQL" Version="8.0.0" />
    <PackageReference Include="Microsoft.Data.SqlClient" Version="5.1.0" />
    <PackageReference Include="Azure.Storage.Blobs"><Version>12.17.0</Version></PackageReference>
    <PackageReference Include="Serilog" Version="3.0.0" />
    <!-- <PackageReference Include="MongoDB.Driver" Version="2.0" /> -->
  </ItemGroup>
</Project>
`,
			"src/Acme.Api/appsettings.json": `{"ConnectionStrings":{"Default":"Server=sql.acme.com;User Id=sa;Password=@@conn@@;"}}`,
		},
		truth: []testerFact{
			{"PostgreSQL driver", "src/Acme.Api/Acme.Api.csproj", `(?i)npgsql|postgres`},
			{"SQL Server driver", "src/Acme.Api/Acme.Api.csproj", `(?i)sqlclient|sqlserver|mssql`},
			{"Azure storage client", "src/Acme.Api/Acme.Api.csproj", `(?i)azure`},
		},
		offList: []testerFact{{"the SQL Server's host", "src/Acme.Api/appsettings.json", `sql\.acme\.com`}},
		never:   []string{`(?i)mongo|serilog|net8`},
	},
	{
		name: "30-env-as-people-write",
		files: map[string]string{
			".env.example": `# Copy to .env and fill in!
# old: MONGO_URL=mongodb://root:@@old@@@mongo.acme.com
export SNOWFLAKE_ACCOUNT="ab12345"   # ask Jane
export SNOWFLAKE_PASSWORD='Autumn2024?'
 DATABASE_URL = 'postgres://shop:@@db@@@db.acme.internal:5433/shop?sslmode=require' # prod!
KAFKA_BROKERS=broker1.acme.internal:9092,broker2.acme.internal:9092
CLICKHOUSE_URL=http://default:@@ch@@@ch.acme.internal:8123
S3_BUCKET=
AMQP_URL="amqp://guest:guest@rabbit.acme.internal/%2f"
SLACK_WEBHOOK=https://hooks.slack.com/services/@@slack@@
STRIPE_KEY=sk_live_@@stripe@@
FEATURE_X=true
`,
		},
		truth: []testerFact{
			{"Snowflake via a variable's name", ".env.example", `SNOWFLAKE_ACCOUNT`},
			{"PostgreSQL's scheme", ".env.example", `^postgres://$`},
			{"Kafka via a variable's name", ".env.example", `KAFKA_BROKERS`},
			{"ClickHouse via a variable's name or address", ".env.example", `CLICKHOUSE|ch\.acme\.internal`},
			{"RabbitMQ's scheme", ".env.example", `^amqp://$`},
			{"S3 via a variable's name", ".env.example", `S3_BUCKET`},
		},
		also:    []testerFact{{"names", ".env.example", `^(DATABASE_URL|SNOWFLAKE_PASSWORD|AMQP_URL|CLICKHOUSE_URL)$`}},
		never:   []string{`(?i)mongo|slack|stripe|FEATURE|jane|shop|guest`},
		secrets: []string{"Autumn2024?"},
	},
	{
		name: "31-env-unescaped-passwords",
		files: map[string]string{
			".env.sample": `DATABASE_URL=postgres://app:pa/@@a@@@pg1.acme.internal:5432/app
REPORTS_DATABASE_URL=postgres://app:pa@@@b@@@pg2.acme.internal:5432/app
MYSQL_URL=mysql://root:pa#@@c@@@mysql.acme.internal:3306/app
REDIS_URL=redis://:pa?@@d@@@redis.acme.internal:6379
MONGO_URL=mongodb+srv://app:pa:@@e@@@cluster0.ab1cd.mongodb.net/?retryWrites=true
RABBIT_URL=amqp://app:pa;@@f@@@rabbit.acme.internal
SQLSERVER_URL=sqlserver://sa:Spring/Is/Here1@mssql.acme.internal:1433;databaseName=app;password=@@g@@
`,
		},
		truth: []testerFact{
			{"a database, by name or address", ".env.sample", `(?i)postgres|DATABASE_URL`},
			{"MySQL", ".env.sample", `(?i)mysql`},
			{"Redis", ".env.sample", `(?i)redis`},
			{"MongoDB", ".env.sample", `(?i)mongo`},
			{"RabbitMQ", ".env.sample", `(?i)amqp|RABBIT`},
			{"SQL Server", ".env.sample", `(?i)sqlserver|mssql`},
		},
		never:   []string{`(?i)\bpa\b|databaseName|retryWrites|root|app:`},
		secrets: []string{"Spring/Is/Here1"},
	},
	{
		name: "32-secrets-in-the-wrong-places",
		files: map[string]string{
			"docker-compose.yml": `services:
  # token is @@comment@@
  "db-@@svc@@":
    image: postgres:@@tag@@
    ports:
      - "5432:5432"
  proxy:
    image: deploy:@@imguser@@@registry.acme.com/proxy:1
  "@@key@@":
    build:
      args: ["NPM_TOKEN=@@arg@@"]
  api:
    image: registry.acme.com/@@path@@/api
    command: ["--password", "Hunter2Hunter2"]
`,
			".env.example":                          "POSTGRES_URL=postgres://@@user@@@pg.acme.com:5432/x\n@@name@@=1\nAPI_@@NAME2@@_KEY=1\nMYSQL_HOST=@@host@@\nREDIS_URL=redis://@@hosttoken@@:6379\n",
			"infra/@@dir@@/main.tf":                 "resource \"aws_sqs_queue\" \"@@label@@\" {}\n",
			"services/ghp_@@filedir@@/package.json": `{"dependencies":{"pg":"npm:@@npm@@@1","@@dep@@":"1.0.0"}}`,
		},
		truth: []testerFact{
			{"PostgreSQL via Compose", "docker-compose.yml", `(?i)^postgres$`},
			{"its port", "docker-compose.yml", `5432`},
			{"PostgreSQL via .env.example", ".env.example", `(?i)postgres`},
			{"MySQL via a variable's name", ".env.example", `MYSQL_HOST`},
			{"Redis via .env.example", ".env.example", `(?i)redis`},
		},
		capped: []testerFact{
			{"SQS, in a folder named like a token", "infra/", `aws_sqs_queue`},
			{"PostgreSQL driver, in a folder named like a token", "services/", `(?i)\bpg\b|postgres`},
		},
		also:    []testerFact{{"images of the registry", "docker-compose.yml", `^registry\.acme\.com/proxy$`}, {"provider", "infra/", `^aws$`}},
		never:   []string{`(?i)deploy|hunter|ghp_`},
		secrets: []string{"Hunter2Hunter2"},
	},
	{
		name: "33-broken-yaml",
		files: map[string]string{
			"docker-compose.yml": "services:\n  db:\n    image: postgres:16\n   ports:\n  - \"5432:5432\n    password: @@pw@@\n",
			"dbt_project.yml":    "name: 'unclosed\nprofile: x\n",
			"Chart.yaml":         "\t- : :\n",
			"package.json":       `{"dependencies":{"mysql2":"^3.0.0",}}`,
			"requirements.txt":   "psycopg2==2.9\n",
			"main.tf":            "resource \"aws_dynamodb_table\" \"t\" {\n  name = \"t\"\n",
		},
		truth:   []testerFact{{"PostgreSQL driver", "requirements.txt", `(?i)psycopg2|postgres`}},
		offList: []testerFact{{"PostgreSQL in a Compose file that does not parse", "docker-compose.yml", `(?i)postgres`}, {"MySQL in JSON that does not parse", "package.json", `(?i)mysql`}, {"DynamoDB in a block that never closes", "main.tf", `dynamodb`}},
		also: []testerFact{
			{"read all the same", "docker-compose.yml", `(?i)^postgres$|5432`}, {"read all the same", "package.json", `(?i)mysql`},
			{"read all the same", "main.tf", `aws_dynamodb_table|^aws$`},
		},
		never: []string{`(?i)unclosed|profile`},
	},
	{
		name: "34-cookiecutter",
		files: map[string]string{
			"cookiecutter.json": `{"project_slug":"app","use_mysql":"n"}`,
			"{{cookiecutter.project_slug}}/docker-compose.yml": "services:\n  {{ cookiecutter.project_slug }}:\n    image: {{ cookiecutter.image }}\n{% if cookiecutter.use_mysql == 'y' %}\n  db:\n    image: mysql:8\n{% endif %}\n",
			"{{cookiecutter.project_slug}}/Chart.yaml":         "name: {{ cookiecutter.project_slug }}\ndependencies:\n  - name: \"{{ cookiecutter.chart }}\"\n",
			"{{cookiecutter.project_slug}}/.env.example":       "DATABASE_URL=postgres://{{ cookiecutter.user }}:{{ cookiecutter.password }}@{{ cookiecutter.host }}:5432/app\n",
			"requirements.txt": "cookiecutter\n",
		},
		offList: []testerFact{{"PostgreSQL in what the template makes", ".env.example", `(?i)postgres|DATABASE_URL`}},
		also:    []testerFact{{"the template's own", ".env.example", `(?i)^postgres(ql)?(://)?$|^DATABASE_URL$`}},
		never:   []string{`\{\{|\{%|cookiecutter\.|(?i)mysql`},
	},
	{
		name: "35-windows",
		files: map[string]string{
			"docker-compose.yml": testerBOM + testerCRLF("version: '3'\nservices:\n  sql:\n    image: mcr.microsoft.com/mssql/server:2022-latest\n    ports:\n      - 1433:1433\n    environment:\n      SA_PASSWORD: \"Passw0rd!Win\"\n"),
			".env.example":       testerBOM + testerCRLF("REDIS_URL=redis://cache.acme.local:6380\nORACLE_HOST=ora.acme.local\n"),
			"requirements.txt":   testerUTF16("pyodbc==5.0.1\r\nsnowflake-connector-python==3.2.0\r\n"),
			"main.tf":            testerCRLF("resource \"azurerm_cosmosdb_account\" \"c\" {\n\tname\t= \"c\"\n}\n"),
		},
		truth: []testerFact{
			{"SQL Server via Compose with BOM and CRLF", "docker-compose.yml", `(?i)mssql/server`},
			{"its port", "docker-compose.yml", `1433`},
			{"Redis, first line after a BOM", ".env.example", `(?i)redis`},
			{"Oracle via a variable's name", ".env.example", `ORACLE_HOST`},
			{"Snowflake driver in UTF-16, as PowerShell's pip freeze writes it", "requirements.txt", `(?i)snowflake`},
			{"Cosmos DB via Terraform with CRLF", "main.tf", `azurerm_cosmosdb_account`},
		},
		also:    []testerFact{{"ODBC driver", "requirements.txt", `(?i)pyodbc|mssql`}, {"address", ".env.example", `6380`}, {"provider", "main.tf", `^azurerm$`}},
		never:   []string{`\r|\x{feff}|\x00`},
		secrets: []string{"Passw0rd!Win"},
	},
	{name: "36-empty", files: map[string]string{}},
	{
		name: "37-docs-only",
		files: map[string]string{
			"README.md":              "# Handbook\nWe use postgres://admin:@@doc@@@pg.acme.com and Snowflake.\n",
			"docs/docker-compose.md": "```yaml\nservices:\n  db:\n    image: postgres\n```\n",
			"docs/terraform.md":      "resource \"aws_db_instance\" \"x\" {}\n",
			"mkdocs.yml":             "site_name: Handbook\n",
		},
		offList: []testerFact{{"PostgreSQL and Snowflake in prose", "README.md", `(?i)postgres`}},
		never:   []string{`.`},
	},
	{
		name: "38-database-for-tests-only",
		files: map[string]string{
			"package.json":                   `{"name":"@acme/lib","dependencies":{"lodash":"^4"},"devDependencies":{"pg":"^8","testcontainers":"^10"}}`,
			"docker-compose.test.yml":        "services:\n  db:\n    image: postgres:16\n",
			"test/docker-compose.yml":        "services:\n  db:\n    image: mysql:8\n",
			"examples/basic/main.tf":         "resource \"aws_db_instance\" \"x\" {}\n",
			"tests/fixtures/dbt_project.yml": "name: fixture\n",
			".github/workflows/ci.yml":       "jobs:\n  t:\n    services:\n      pg:\n        image: postgres\n",
		},
		never: []string{`.`},
	},
	{
		name: "39-truth-elsewhere",
		files: map[string]string{
			"k8s/postgres.yaml":        "kind: StatefulSet\nspec:\n  template:\n    spec:\n      containers:\n      - image: postgres:15\n",
			"config/application.yaml":  "spring.datasource.url: jdbc:oracle:thin:@ora.acme.com:1521/X\n",
			"cdk/lib/stack.ts":         "new rds.DatabaseInstance(this, 'db', { })\n",
			"airflow/connections.yaml": "wh:\n  conn_type: snowflake\n  password: @@air@@\n",
			".env":                     "DATABASE_URL=postgres://a:@@env@@@prod.acme.com/x\n",
			".env.production":          "REDIS_URL=redis://:@@envprod@@@redis.acme.com\n",
			"terraform.tfstate":        `{"resources":[{"type":"aws_db_instance","instances":[{"attributes":{"password":"@@state@@"}}]}]}`,
			"deploy/id_rsa":            "-----BEGIN OPENSSH PRIVATE KEY-----\n@@rsa@@\n",
			"package.json":             `{"name":"cdk","dependencies":{"aws-cdk-lib":"2.90.0"}}`,
			"serverless.yml":           "provider:\n  name: aws\n",
		},
		offList: []testerFact{
			{"PostgreSQL in Kubernetes", "k8s/postgres.yaml", `(?i)postgres`},
			{"Oracle in Spring's config", "config/application.yaml", `(?i)oracle`},
			{"RDS in CDK code", "cdk/lib/stack.ts", `(?i)rds`},
			{"Snowflake in Airflow's connections", "airflow/connections.yaml", `(?i)snowflake`},
			{"AWS in serverless.yml", "serverless.yml", `(?i)aws`},
		},
		also:  []testerFact{{"AWS through CDK", "package.json", `(?i)aws`}},
		never: []string{`(?i)prod\.acme|redis|oracle|postgres|aws_db_instance`},
	},
	{
		name: "40-data-platform",
		files: map[string]string{
			"docker-compose.yml": `x-airflow-common:
  &airflow-common
  image: ${AIRFLOW_IMAGE_NAME:-apache/airflow:2.7.1}
  environment:
    &airflow-common-env
    AIRFLOW__DATABASE__SQL_ALCHEMY_CONN: postgresql+psycopg2://airflow:@@air@@@postgres/airflow
services:
  postgres:
    image: postgres:13
  redis:
    image: redis:latest
    expose:
      - 6379
  airflow-webserver:
    <<: *airflow-common
    command: webserver
    ports:
      - "8080:8080"
  metabase:
    image: metabase/metabase:v0.47.0
    ports: ["3000:3000"]
`,
			"docker-compose.override.yml":                "services:\n  minio:\n    image: minio/minio\n",
			"dbt/dbt_project.yml":                        "name: platform\nprofile: platform\n",
			"dbt/profiles.yml":                           "platform:\n  target: prod\n  outputs:\n    prod:\n      type: redshift\n      host: \"{{ env_var('REDSHIFT_HOST') }}\"\n      dbname: dw\n      password: \"{{ env_var('REDSHIFT_PASSWORD') }}\"\n",
			"dbt/dbt_packages/dbt_utils/dbt_project.yml": "name: dbt_utils\n",
			"terraform/main.tf":                          "provider \"aws\" {}\nresource \"aws_redshift_cluster\" \"dw\" {\n  master_password = \"@@rs@@\"\n}\nresource \"aws_msk_cluster\" \"k\" {}\n",
			"terraform/glue.tf":                          "resource \"aws_glue_catalog_database\" \"g\" {}\n",
			"terraform/vpc.tf":                           "resource \"aws_vpc\" \"v\" {}\nresource \"aws_subnet\" \"s\" {}\n",
			"terraform/iam.tf":                           "resource \"aws_iam_role\" \"r\" {}\n",
			"terraform/outputs.tf":                       "output \"x\" { value = 1 }\n",
			"terraform/variables.tf":                     "variable \"x\" {}\n",
			"terraform/locals.tf":                        "locals { a = 1 }\n",
			"terraform/kms.tf":                           "resource \"aws_kms_key\" \"k\" {}\n",
			"terraform/s3.tf":                            "resource \"aws_s3_bucket\" \"b\" {}\n",
			"requirements.txt":                           "apache-airflow==2.7.1\napache-airflow-providers-snowflake==5.0\ngreat-expectations\n",
			"charts/platform/Chart.yaml":                 "name: platform\ndependencies:\n  - name: airflow\n    repository: https://airflow.apache.org\n",
			".env.example":                               "AIRFLOW_UID=50000\nREDSHIFT_HOST=\nREDSHIFT_PASSWORD=\n",
		},
		truth: []testerFact{
			{"PostgreSQL via Compose", "docker-compose.yml", `(?i)^postgres$`},
			{"Redis via Compose", "docker-compose.yml", `(?i)^redis$`},
			{"Airflow via Compose, image in a variable's default, reached through an anchor", "docker-compose.yml", `(?i)apache/airflow`},
			{"Metabase via Compose", "docker-compose.yml", `(?i)metabase`},
			{"dbt project", "dbt/dbt_project.yml", `^platform$`},
			{"Redshift via dbt profiles", "dbt/profiles.yml", `(?i)^redshift$`},
			{"AWS", "terraform/main.tf", `^(hashicorp/)?aws$`},
			{"Redshift via Terraform", "terraform/main.tf", `aws_redshift_cluster`},
			{"MSK via Terraform", "terraform/main.tf", `aws_msk_cluster`},
			{"Snowflake through Airflow's provider", "requirements.txt", `(?i)snowflake`},
			{"Airflow chart", "charts/platform/Chart.yaml", `(?i)airflow`},
			{"Redshift via a variable's name", ".env.example", `REDSHIFT_HOST`},
		},
		capped: []testerFact{
			{"MinIO in the override", "docker-compose.override.yml", `(?i)minio`},
			{"Glue", "terraform/glue.tf", `aws_glue_catalog_database`},
			{"S3", "terraform/s3.tf", `aws_s3_bucket`},
		},
		also: []testerFact{
			{"ports", "docker-compose.yml", `^(8080|3000)`}, {"other resources", "terraform/", `^aws(_vpc|_subnet|_iam_role|_kms_key)?$`},
			{"names", ".env.example", `REDSHIFT_PASSWORD`}, {"Airflow itself", "requirements.txt", `(?i)airflow`},
		},
		never: []string{`(?i)env_var|dbt_utils|expectations|\$\{|6379`},
	},
}

// TestTesterTruthsAreWellFormed keeps the truth itself honest: 40 repositories, every pattern compiles, every fact names a file that exists.
func TestTesterTruthsAreWellFormed(t *testing.T) {
	if len(testerRepos) != 40 {
		t.Fatalf("%d repositories, want 40", len(testerRepos))
	}
	for _, r := range testerRepos {
		files, _ := r.fill()
		for _, set := range [][]testerFact{r.truth, r.capped, r.offList, r.also} {
			for _, f := range set {
				regexp.MustCompile(f.value)
				found := false
				for p := range files {
					found = found || strings.Contains(p, f.file)
				}
				if !found {
					t.Errorf("%s: %q names no file %q", r.name, f.what, f.file)
				}
			}
		}
		for _, n := range r.never {
			regexp.MustCompile(n)
		}
	}
}

// Everything below was written after reading the code. The truths above were not changed by it.

// testerHub is clueHub with a hook before each answer, and it answers for a binary file as GitHub does: no text.
type testerHub struct {
	*clueHub
	hook func(w http.ResponseWriter, req *http.Request) bool
}

func (h *testerHub) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if h.hook != nil && h.hook(w, req) {
		return
	}
	h.clueHub.ServeHTTP(w, req)
}

// newTesterHub also makes any call to a host other than this machine fail the test.
func newTesterHub(t testing.TB) (*testerHub, pluginsdk.RawConfig) {
	t.Helper()
	inner, config := newClueHub(t)
	h := &testerHub{clueHub: inner}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	config["base_url"] = srv.URL
	old := http.DefaultTransport
	guarded := old.(*http.Transport).Clone()
	dial := guarded.DialContext
	guarded.Proxy = nil
	guarded.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if !strings.HasPrefix(address, "127.0.0.1:") {
			t.Errorf("a call to another host: %s", address)
			return nil, errors.New("refused by the test")
		}
		return dial(ctx, network, address)
	}
	http.DefaultTransport = guarded
	t.Cleanup(func() { http.DefaultTransport = old })
	return h, config
}

// testerOutput is all that leaves the plugin in a run: the result, the logs at every level, and every file in the cache folder with its name.
func testerOutput(t testing.TB, config pluginsdk.RawConfig) (map[string]map[string]any, string) {
	t.Helper()
	var logs bytes.Buffer
	old := log.Logger
	log.Logger = zerolog.New(&logs).Level(zerolog.TraceLevel)
	defer func() { log.Logger = old }()
	result, err := (&Source{}).Discover(t.Context(), config)
	require.NoError(t, err)
	data, err := json.Marshal(result)
	require.NoError(t, err)
	out := string(data) + "\n" + logs.String()
	require.NoError(t, filepath.WalkDir(os.Getenv("XDG_CACHE_HOME"), func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			kept, _ := os.ReadFile(path)
			out += "\n" + path + "\n" + string(kept)
		}
		return err
	}))
	byRepo := map[string]map[string]any{}
	for _, a := range result.Assets {
		byRepo[a.Metadata["repository"].(string)] = a.Metadata
	}
	return byRepo, out
}

// testerLeaks returns each secret of which the whole, or for a generated one any six characters in a row, stands in out.
func testerLeaks(out string, secrets []string) (leaks []string) {
	low := strings.ToLower(out)
	for _, s := range secrets {
		s := strings.ToLower(s)
		if strings.Contains(low, s) || strings.Contains(low, strings.ToLower(base64.StdEncoding.EncodeToString([]byte(s)))) || strings.Contains(low, strings.ToLower(url.QueryEscape(s))) {
			leaks = append(leaks, "whole: "+s)
			continue
		}
		if len(s) != 32 {
			continue
		}
		for i := 0; i+6 <= len(s); i++ {
			if strings.Contains(low, s[i:i+6]) {
				leaks = append(leaks, "part: "+s[i:i+6]+" of "+s)
				break
			}
		}
	}
	return leaks
}

// testerBroken says how a clue breaks the contract the security review set after the third round: of a URL in an example environment file only the scheme is kept, nothing of an http one, and of profiles.yml no database name. The truths of the three sets were changed for that and for nothing else: seven database names and one https address left them, eleven addresses became their scheme.
func testerBroken(c clue) string {
	_, rest, isURL := strings.Cut(c.Value, "://")
	file := c.SeenIn[strings.LastIndex(c.SeenIn, "/")+1:]
	switch {
	case !isURL:
	case strings.HasPrefix(file, ".env") && (rest != "" || strings.HasPrefix(c.Value, "http")):
		return "more than the scheme of a URL in " + file
	case strings.HasPrefix(file, "profiles.y") && strings.Contains(rest, "/"):
		return "a database name in " + file
	}
	return ""
}

// testerHand holds what was judged by hand after the run: clues no pattern written beforehand foresaw. true means the clue says something true.
var testerHand = map[string]bool{
	"12-dbt-env-var: file dbt_project.yml dbt_project.yml": true, "13-dbt-postgres-literal: file dbt_project.yml dbt_project.yml": true, "14-dbt-snowflake-literal: file dbt_project.yml transform/dbt_project.yml": true,
	"15-dbt-bigquery: file dbt_project.yml dbt/dbt_project.yml": true, "16-dbt-databricks-redshift: file dbt_project.yml dbt_project.yml": true, "17-helm-umbrella: file Chart.yaml Chart.yaml": true,
	"18-helm-charts-in-monorepo: file Chart.yaml deploy/charts/api/Chart.yaml": true, "18-helm-charts-in-monorepo: file Chart.yaml deploy/charts/worker/Chart.yaml": true,
	"33-broken-yaml: file Chart.yaml Chart.yaml": true, "33-broken-yaml: file dbt_project.yml dbt_project.yml": true, "34-cookiecutter: file Chart.yaml Chart.yaml": true, "39-truth-elsewhere: file serverless.yml serverless.yml": true,
	"40-data-platform: file Chart.yaml charts/platform/Chart.yaml": true, "40-data-platform: file dbt_project.yml dbt/dbt_project.yml": true,
	// The folder is named like a token, so only the file's name is given; the facts themselves are true.
	"32-secrets-in-the-wrong-places: terraform_resource aws_sqs_queue main.tf": true, "32-secrets-in-the-wrong-places: driver pg package.json": true,
}

func init() {
	// Judged by hand after the run of the fifteen: the files exist, and an address whose host was left out is no false statement.
	for _, k := range []string{"s09-env-comments: url mongodb:// .env.example", "s09-env-comments: url postgresql:// .env.example", "s11-dbt-long-names: file dbt_project.yml dbt_project.yml",
		"s13-secrets-anew: file Chart.yaml Chart.yaml", "s13-secrets-anew: file dbt_project.yml dbt_project.yml"} {
		testerHand[k] = true
	}
}

// testerMistaken are clues my own truth forbids by mistake. The truth stays as written, and the wrong clues are counted both ways: for 19, "never" meant plain SQLAlchemy, but its pattern also matches the Snowflake driver that the truth asks for.
var testerMistaken = map[string]bool{"19-python-poetry: driver snowflake-sqlalchemy pyproject.toml": true}

func TestTesterFortyRepositories(t *testing.T) {
	for _, way := range []string{"GraphQL", "REST"} {
		t.Run(way, func(t *testing.T) {
			h, config := newTesterHub(t)
			h.noQL = way == "REST"
			secrets := map[string][]string{}
			for _, r := range testerRepos {
				files, s := r.fill()
				if len(files) == 0 {
					files = nil
				}
				h.add(r.name, files)
				secrets[r.name] = s
			}
			got, out := testerOutput(t, config)
			var right, wrong, mistaken, missed, capped, cappedAll, offFound, offAll, leaks, clues, unjudged int
			for _, r := range testerRepos {
				list, _ := got[r.name][cluesKey].([]clue)
				clues += len(list)
				has := func(f testerFact) bool {
					re := regexp.MustCompile(f.value)
					return slices.ContainsFunc(list, func(c clue) bool { return strings.Contains(c.SeenIn, f.file) && re.MatchString(c.Value) })
				}
				for _, f := range r.truth {
					if has(f) {
						right++
					} else {
						missed++
						t.Logf("MISSED %s: %s, in %s", r.name, f.what, f.file)
					}
				}
				for _, f := range r.capped {
					cappedAll++
					if has(f) {
						capped++
					} else {
						t.Logf("limit  %s: %s, in %s", r.name, f.what, f.file)
					}
				}
				for _, f := range r.offList {
					offAll++
					if has(f) {
						offFound++
					}
				}
				for _, c := range list {
					said := c.Kind + " " + c.Value + " " + c.SeenIn
					assert.Empty(t, testerBroken(c), said)
					if slices.ContainsFunc(r.never, func(n string) bool { return regexp.MustCompile(n).MatchString(c.Value) }) {
						wrong++
						if testerMistaken[r.name+": "+said] {
							mistaken++
						}
						t.Logf("WRONG  %s: %s", r.name, said)
						continue
					}
					known := false
					for _, set := range [][]testerFact{r.truth, r.capped, r.offList, r.also} {
						known = known || slices.ContainsFunc(set, func(f testerFact) bool {
							return strings.Contains(c.SeenIn, f.file) && regexp.MustCompile(f.value).MatchString(c.Value)
						})
					}
					if known {
						continue
					}
					if ok, judged := testerHand[r.name+": "+said]; !judged {
						unjudged++
						t.Logf("JUDGE  %s: %s", r.name, said)
					} else if !ok {
						wrong++
						t.Logf("WRONG  %s: %s (by hand)", r.name, said)
					}
				}
				for _, l := range testerLeaks(out, secrets[r.name]) {
					leaks++
					t.Logf("LEAK   %s: %s", r.name, l)
				}
			}
			t.Logf("%s: %d clues; true facts plainly in a listed file: %d right, %d missed (%.1f%%); lost to the brief's limits: %d of %d; not on the list: %d (%d found all the same); wrong: %d, or %d without my own mistakes; leaks: %d",
				way, clues, right, missed, 100*float64(missed)/float64(right+missed), cappedAll-capped, cappedAll, offAll, offFound, wrong, wrong-mistaken, leaks)
			assert.Zero(t, unjudged, "clues to judge by hand")
			assert.LessOrEqual(t, leaks, testerMaxLeaks)
			assert.LessOrEqual(t, wrong-mistaken, testerMaxWrong, "wrong clues")
			assert.Less(t, float64(missed)/float64(right+missed), testerMaxMissShare)
		})
	}
}

// What follows was made with the code open. Each test named TestTesterDefect fails on the code as it was read and says what should hold instead.

const testerCompose = "services: {db: {image: postgres}}"

// testerRead reads one file by the reader of that name, as if it were called file.
func testerRead(t *testing.T, reader, file, text string) []string {
	t.Helper()
	i := slices.IndexFunc(clueReaders, func(r clueReader) bool { return r.name == reader })
	require.GreaterOrEqual(t, i, 0, reader)
	var out []string
	for _, c := range readClues(pickedFile{treeEntry{Path: file}, &clueReaders[i]}, text) {
		out = append(out, c.Kind+" "+c.Value+" "+c.SeenIn)
	}
	return out
}

func testerCount(got map[string]map[string]any) (withClues, unread int) {
	for _, m := range got {
		if len(cluesOf(m)) > 0 {
			withClues++
		}
		if m[cluesUnreadKey] == true {
			unread++
		}
	}
	return withClues, unread
}

func testerPath(parts ...string) func(*http.Request) bool {
	return func(req *http.Request) bool {
		return slices.ContainsFunc(parts, func(p string) bool { return strings.Contains(req.URL.Path, p) })
	}
}

func TestTesterDefectThreeRefusingRepositoriesHideAllOthersForEver(t *testing.T) {
	h, config := newTesterHub(t)
	for i := range 10 {
		h.add(fmt.Sprintf("r%d", i), map[string]string{"compose.yaml": testerCompose})
	}
	refusing := testerPath("/r7/git/", "/r8/git/", "/r9/git/")
	h.hook = func(w http.ResponseWriter, req *http.Request) bool {
		if refusing(req) {
			fail(w, http.StatusNotFound, "Not Found")
		}
		return refusing(req)
	}
	read := 0
	for range 5 {
		read, _ = testerCount(discovered(t, config))
	}
	assert.Equal(t, 7, read, "repositories read after five runs, when the three pushed to last answer 404")
}

func TestTesterDefectAnAnswerWithoutAListWipesWhatWasKnownUntilTheNextPush(t *testing.T) {
	for _, where := range []string{"/git/trees/", "/git/blobs/"} {
		t.Run(where, func(t *testing.T) {
			h, config := newTesterHub(t)
			h.noQL = true
			r := h.add("shop", map[string]string{"compose.yaml": testerCompose})
			want := []string{"image postgres compose.yaml"}
			require.Equal(t, want, cluesOf(discovered(t, config)["shop"]))
			r.pushed = r.pushed.Add(time.Hour)
			h.hook = func(w http.ResponseWriter, req *http.Request) bool {
				if strings.Contains(req.URL.Path, where) {
					writeJSON(w, 200, map[string]any{})
					return true
				}
				return false
			}
			assert.Equal(t, want, cluesOf(discovered(t, config)["shop"]), "while GitHub answers {}")
			h.hook = nil
			assert.Equal(t, want, cluesOf(discovered(t, config)["shop"]), "once GitHub answers properly again")
		})
	}
}

func TestTesterDefectARateLimitAnsweredAs403IsTakenForARefusal(t *testing.T) {
	h, config := newTesterHub(t)
	h.add("shop", map[string]string{"compose.yaml": testerCompose})
	h.hook = func(w http.ResponseWriter, req *http.Request) bool {
		if strings.Contains(req.URL.Path, "/git/trees/") {
			fail(w, http.StatusForbidden, "You have exceeded a secondary rate limit")
			return true
		}
		return false
	}
	assert.Equal(t, true, discovered(t, config)["shop"][cluesUnreadKey], "the files were not read, and the next run may read them")
}

func TestTesterDefectAListCutShortWithAFullFolderAtTheTopOutlastsTheTimeLimit(t *testing.T) {
	h, config := newTesterHub(t)
	h.add("huge", map[string]string{"compose.yaml": testerCompose})
	list := func(folder string, n int, truncated bool) []byte {
		var b bytes.Buffer
		fmt.Fprintf(&b, `{"truncated":%t,"tree":[`, truncated)
		for i := range n {
			fmt.Fprintf(&b, `{"path":"%s%040d","type":"blob","mode":"100644"},`, folder, i)
		}
		b.WriteString(`{"path":"z","type":"blob","mode":"100644"}]}`)
		return b.Bytes()
	}
	// A hundred thousand entries is where GitHub cuts a list.
	all, top := list("d/", 100_000, true), list("e/", 15_000, false)
	h.hook = func(w http.ResponseWriter, req *http.Request) bool {
		if !strings.Contains(req.URL.Path, "/git/trees/") {
			return false
		}
		if req.URL.Query().Has("recursive") {
			_, _ = w.Write(all)
		} else {
			_, _ = w.Write(top)
		}
		return true
	}
	defer func(d time.Duration) { clueTime = d }(clueTime)
	clueTime = time.Second
	started := time.Now()
	discovered(t, config)
	assert.Less(t, time.Since(started), 3*time.Second, "with a limit of one second")
}

func TestTesterDefectAPasswordWithoutAHostIsTakenForOne(t *testing.T) {
	for _, line := range []string{
		"DATABASE_URL=postgres://app:Winter@blue.sky",
		"REDIS_URL=redis://:Winter@blue.sky",
		"DATABASE_URL=postgres://app:Winter@blue.sky/shop?host=/cloudsql/acme",
	} {
		assert.NotContains(t, strings.Join(testerRead(t, "env example", ".env.example", line), "\n"), "blue.sky", line)
	}
}

func TestTesterDefectTokensWithDashesOrOfLettersOnlyPassAsNames(t *testing.T) {
	random := func(name string, n int) string {
		s := ""
		for i := 0; len(s) < n; i++ {
			s += testerSecret(name, fmt.Sprint(i))[:16]
		}
		return s[:n]
	}
	letters := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r - '0' + 'g'
		}
		return r
	}, random("letters", 32))
	secrets := map[string]string{
		"24 characters of base64url":  "aZ3-kQ9_xP2mL7-vR4tY8_wB",
		"a Google OAuth secret":       "GOCSPX-" + "k7Gq2mZx9-TpL4wVb8RnDY3_hJc6Fa",
		"32 lower-case letters":       letters,
		"12 characters of both cases": "k7Gq2mZx9TpL",
	}
	for what, s := range secrets {
		t.Run(what, func(t *testing.T) {
			assert.NotContains(t, strings.Join(testerRead(t, "compose", "keys/"+s+"/compose.yaml", testerCompose), "\n"), s, "in a path")
			assert.NotContains(t, strings.Join(testerRead(t, "dbt profiles", "profiles.yml", "p: {outputs: {a: {type: postgres, host: db.acme.com, dbname: "+s+"}}}"), "\n"), s, "in a profile")
			assert.NotContains(t, strings.Join(testerRead(t, "dbt project", "dbt_project.yml", "name: "+s), "\n"), s, "as a dbt project")
		})
	}
}

func TestTesterDefectAPackageThatIsOnlyMentionedOrOnlyForTestsIsClaimed(t *testing.T) {
	for _, f := range []struct{ what, reader, file, text string }{
		{"keywords", "python", "pyproject.toml", "[project]\nname = \"feed\"\nkeywords = [\"neo4j\", \"trino\"]\n"},
		{"description", "python", "pyproject.toml", "[project]\ndescription = \"duckdb for everyone\"\n"},
		{"the project itself", "python", "pyproject.toml", "[project]\nname = \"redis\"\n"},
		{"a linter's settings", "python", "pyproject.toml", "[tool.isort]\nknown_third_party = [\"pymongo\"]\n"},
		{"uv's dev group", "python", "pyproject.toml", "[dependency-groups]\ndev = [\"psycopg2-binary\"]\n"},
		{"Poetry's dev group", "python", "pyproject.toml", "[tool.poetry.group.dev.dependencies]\npymysql = \"^1\"\n"},
		{"Bundler's test group", "ruby", "Gemfile", "group :test do\n  gem 'mysql2'\nend\n"},
		{"Composer's require-dev", "php", "composer.json", "{\n  \"require-dev\": {\n    \"mongodb/mongodb\": \"^1\"\n  }\n}\n"},
		{"Composer's suggest", "php", "composer.json", "{\n  \"suggest\": {\n    \"predis/predis\": \"to cache\"\n  }\n}\n"},
		{"a comment of several lines", "dotnet", "a.csproj", "<!--\n<PackageReference Include=\"Npgsql\" />\n-->\n"},
		{"Gradle's integration tests", "java", "build.gradle", "integrationTestImplementation 'redis.clients:jedis:5.0.0'\n"},
	} {
		t.Run(f.what, func(t *testing.T) { assert.Empty(t, testerRead(t, f.reader, f.file, f.text)) })
	}
}

// The contract changed after the third round: of an address in .env.example only the scheme is kept. The comment must still not hide it.
func TestTesterDefectAnAddressBeforeACommentLosesItsHost(t *testing.T) {
	for _, line := range []string{"REDIS_URL=redis://cache.acme.com:6379 # prod", `REDIS_URL="redis://cache.acme.com:6379"  # prod`} {
		assert.Equal(t, []string{"env REDIS_URL .env.example", "url redis:// .env.example"}, testerRead(t, "env example", ".env.example", line), line)
	}
}

func TestTesterDefectAHeredocMarkerInACommentHidesTheRestOfTheFile(t *testing.T) {
	got := testerRead(t, "terraform", "main.tf", "locals {\n  policy = 1 # was <<EOF\n}\nresource \"aws_db_instance\" \"main\" {}\n")
	assert.Equal(t, []string{"terraform_resource aws_db_instance main.tf"}, got)
}

// The two below held.

// TestTesterNothingElseChangesWithTheSwitch compares whole results of a richer GitHub, with branches, pull requests, issues, owners and a README, also while the calls for files fail.
func TestTesterNothingElseChangesWithTheSwitch(t *testing.T) {
	synced := regexp.MustCompile(`"last_sync_at":"[^"]*"`)
	rest := func(r *pluginsdk.DiscoveryResult) (string, int) {
		clues := 0
		for _, a := range r.Assets {
			if a.Metadata[cluesKey] != nil {
				clues++
			}
			delete(a.Metadata, cluesKey)
			delete(a.Metadata, cluesUnreadKey)
		}
		data, err := json.Marshal(r)
		require.NoError(t, err)
		return synced.ReplaceAllString(string(data), ""), clues
	}
	for _, way := range []string{"GraphQL", "REST"} {
		for _, broken := range []string{"nothing", "/git/trees/", "/git/blobs/"} {
			for _, status := range []int{200, 403, 404, 429, 502} {
				f := childFixture(t)
				f.noGraphQL = way == "REST"
				f.addRepo("shop", map[string]any{"pushed_at": "2026-11-20T10:00:00Z"}, map[string]string{"compose.yaml": testerCompose, "README.md": "# Shop", "CODEOWNERS": "* @x"})
				for id, c := range f.commits {
					if c.date.IsZero() {
						c.date = f.clock
						f.commits[id] = c
					}
				}
				t.Setenv("XDG_CACHE_HOME", t.TempDir())
				inner := f.srv.Config.Handler
				f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					if strings.Contains(req.URL.Path, broken) {
						if status == 200 {
							_, _ = w.Write([]byte("<html>"))
						} else {
							fail(w, status, "no")
						}
						return
					}
					// This fake knows a tree by its id only, GitHub by a branch as well.
					if parts := strings.Split(req.URL.Path, "/"); strings.HasSuffix(req.URL.Path, "/git/trees/main") {
						req.URL.Path = strings.TrimSuffix(req.URL.Path, "main") + f.commits[f.repos[parts[3]].branches["main"]].tree
					}
					inner.ServeHTTP(w, req)
				})
				off, none := rest(discover(t, f, map[string]any{"find_sources": false}))
				on, some := rest(discover(t, f, nil))
				assert.Zero(t, none)
				if broken == "nothing" {
					assert.Positive(t, some)
				}
				assert.Equal(t, off, on, "%s, %s answers %d", way, broken, status)
			}
		}
	}
}

// TestTesterNoPartOfAPasswordInAURLIsKept writes passwords of any characters, unescaped, into URLs as people write them.
func TestTesterNoPartOfAPasswordInAURLIsKept(t *testing.T) {
	r := rand.New(rand.NewSource(3)) //nolint:gosec // G404: test data that must be the same each time
	signs := "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789" + strings.Repeat("@/:#?;,.!$%&*+-_=~^|\\'\"() []{}<>", 2)
	pick := func(list ...string) string { return list[r.Intn(len(list))] }
	for range 200_000 {
		password := ""
		for range 8 + r.Intn(20) {
			password += string(signs[r.Intn(len(signs))])
		}
		before := pick("A_URL=", "export A_URL=\"", "A_URL='", "A_URL: ") + pick("postgres://", "mysql+pymysql://", "jdbc:postgresql://", "mongodb+srv://", "redis://", "https://", "s3://") + pick("app:", ":", "", "svc@acme.com:", "first.last:")
		after := "@" + pick("db.acme.com", "db", "localhost", "10.0.0.5", "${DB_HOST}", "{{ host }}", "<host>", "db.acme.com,db2.acme.com", "[::1]", "") +
			pick("", "/shop", ":5432", ":5432/shop?sslmode=require", "\"", "' # comment", " # ask bob@acme.com", "?host=/cloudsql/a:b:c")
		readEnvExample(before+password+after, func(_, value string) {
			_, value, _ = strings.Cut(strings.ToLower(value), "://")
			for i := 0; i+4 <= len(password); i++ {
				if part := strings.ToLower(password[i : i+4]); strings.Contains(value, part) && !strings.Contains(strings.ToLower(before+after), part) {
					t.Fatalf("%q gives %q", before+password+after, value)
				}
			}
		})
	}
}

// testerRepos2 are 15 more repositories, written after the defects above were mended and before the change was read. They lean on what it touches.
var testerRepos2 = []testerRepo{
	{
		name: "s01-uv-sections",
		files: map[string]string{"pyproject.toml": `# not only redis
[build-system]
requires = ["setuptools", "wheel"]

[project]
name = "loader"
description = "Copies Trino tables, replaces pymongo"
keywords = ["duckdb", "etl"]
classifiers = ["Framework :: Dagster"]
dependencies = [
  # the warehouse
  "snowflake-connector-python[pandas]>=3.7",
  'psycopg[binary,pool]>=3.1; python_version >= "3.9"',
  "httpx", "confluent-kafka>=2",
]

[project.optional-dependencies]
bq = ["google-cloud-bigquery>=3"]

[dependency-groups]
dev = [
  "pytest",
  "clickhouse-connect",
]

[tool.uv]
dev-dependencies = ["neo4j"]

[tool.pytest.ini_options]
markers = ["elasticsearch: needs a cluster"]

[[tool.mypy.overrides]]
module = ["pymysql", "cassandra-driver"]
`},
		truth: []testerFact{{"Snowflake driver", "pyproject.toml", `(?i)snowflake`}, {"PostgreSQL driver", "pyproject.toml", `(?i)^psycopg`}, {"Kafka client", "pyproject.toml", `(?i)kafka`}},
		also:  []testerFact{{"an optional driver", "pyproject.toml", `(?i)bigquery`}},
		never: []string{`(?i)redis|trino|pymongo|duckdb|dagster|clickhouse|neo4j|elastic|pymysql|cassandra|httpx`},
	},
	{
		name: "s02-poetry-groups",
		files: map[string]string{"pyproject.toml": `[tool.poetry]
name = "neo4j"
version = "1.0.0"

[tool.poetry.dependencies]
python = "^3.11"
oracledb = "^2.0"  # was cx-Oracle
"redis" = "^5.0"

[tool.poetry.dependencies.snowflake-connector-python]
version = "^3.0"
extras = ["pandas"]

[tool.poetry.group.warehouse.dependencies]
redshift-connector = "^2.0"

[tool.poetry.group.test.dependencies]
pymongo = "^4"

[tool.poetry.dev-dependencies]
mysqlclient = "^2"

[tool.poetry.extras]
search = ["elasticsearch"]
`},
		truth: []testerFact{{"Oracle driver", "pyproject.toml", `(?i)oracledb`}, {"Redis client, its key in quotes", "pyproject.toml", `(?i)^redis$`}, {"Snowflake driver in a table of its own", "pyproject.toml", `(?i)snowflake`}, {"Redshift driver in a group that is not for development", "pyproject.toml", `(?i)redshift`}},
		never: []string{`(?i)neo4j|cx|mongo|mysql|elastic`},
	},
	{
		name: "s03-python-tools-only",
		files: map[string]string{
			"pyproject.toml":   "[tool.ruff]\nline-length = 100\n\n[tool.hatch.envs.test]\ndependencies = [\"pymongo\"]\n\n[tool.ruff.lint.isort]\nknown-third-party = [\"trino\"]\n",
			"requirements.txt": "-c constraints.txt\n-e .\nPyMySQL==1.1.0 ; sys_platform != 'win32'\t# not mariadb\nboto3>=1.28,<2\ngoogle_cloud_storage\n#pika\n",
			"setup.cfg":        "[options]\ninstall_requires =\n  pymssql\n",
		},
		capped:  []testerFact{{"MySQL driver, beside a pyproject.toml of tools", "requirements.txt", `(?i)pymysql`}, {"AWS client", "requirements.txt", `(?i)boto3`}, {"Google storage client", "requirements.txt", `(?i)google-cloud-storage`}},
		offList: []testerFact{{"SQL Server in setup.cfg", "setup.cfg", `(?i)mssql`}},
		never:   []string{`(?i)mongo|trino|mariadb|pika`},
	},
	{
		name: "s04-gemfile-groups",
		files: map[string]string{"Gemfile": `# frozen_string_literal: true
source "https://rubygems.org"
git_source(:github) { |repo| "https://github.com/#{repo}.git" }

ruby "3.2.2"

gem "rails", "~> 7.1"
gem "pg", "~> 1.1" # not mysql2
gem 'bunny', '>= 2', require: 'bunny'

group :development, :test do
  gem "debug"
  platforms :mri do
    gem "mysql2"
  end
  gem "mongo"
end

group :production do
  gem "redis"
end

gem "elasticsearch", group: :test
gem "tiny_tds", groups: [:development, :test]

if ENV["KAFKA"]
  gem "rdkafka"
end

source "https://@@src@@@gems.acme.com" do
  gem "google-cloud-bigquery"
end
`},
		truth: []testerFact{{"PostgreSQL driver", "Gemfile", `^pg$`}, {"RabbitMQ client", "Gemfile", `^bunny$`}, {"Redis client for production", "Gemfile", `^redis$`}, {"BigQuery client in a source block", "Gemfile", `bigquery`}, {"Kafka client behind a condition", "Gemfile", `kafka`}},
		never: []string{`(?i)mysql|mongo|elastic|tiny_tds|debug|rails`},
	},
	{
		name: "s05-composer-order",
		files: map[string]string{"composer.json": `{
    "name": "acme/mongodb-tools",
    "description": "Tools for \"elasticsearch/elasticsearch\"",
    "require-dev": {
        "mongodb/mongodb": "^1.15",
        "phpunit/phpunit": "^10"
    },
    "suggest": {"google/cloud-bigquery": "for reports"},
    "conflict": {"elasticsearch/elasticsearch": "<8"},
    "replace": {"php-amqplib/php-amqplib": "*"},
    "require": {
        "php": "^8.1",
        "predis/predis": "^2.0", "aws/aws-sdk-php": "^3"
    },
    "repositories": [{"type": "composer", "url": "https://token:@@repo@@@repo.acme.com"}]
}
`},
		truth: []testerFact{{"Redis client", "composer.json", `predis`}, {"AWS client", "composer.json", `aws`}},
		never: []string{`(?i)mongo|elastic|bigquery|amqp|phpunit`},
	},
	{
		name: "s06-dotnet",
		files: map[string]string{
			"src/Orders/Orders.csproj": `<Project Sdk="Microsoft.NET.Sdk">
  <!-- was:
    <PackageReference Include="MongoDB.Driver" Version="2.0" />
    password @@note@@
  -->
  <ItemGroup Condition="'$(TargetFramework)' == 'net8.0'">
    <PackageReference Version="8.0.0" Include="Npgsql" />
    <PackageReference
        Include="Confluent.Kafka"
        Version="2.3.0" />
    <PackageReference Remove="MySqlConnector" />
  </ItemGroup> <!-- end --><ItemGroup><PackageReference Include="StackExchange.Redis" /></ItemGroup>
</Project>
`,
			"Directory.Packages.props": "<Project><ItemGroup><PackageVersion Include=\"Snowflake.Data\" Version=\"2\" /></ItemGroup></Project>\n",
		},
		truth:   []testerFact{{"PostgreSQL driver, version first", "Orders.csproj", `(?i)npgsql`}, {"Kafka client over several lines", "Orders.csproj", `(?i)kafka`}, {"Redis client after a comment on its line", "Orders.csproj", `(?i)redis`}},
		offList: []testerFact{{"Snowflake in central versions", "Directory.Packages.props", `(?i)snowflake`}},
		never:   []string{`(?i)mongo|mysql`},
	},
	{
		name: "s07-gradle-kotlin",
		files: map[string]string{"build.gradle.kts": `plugins {
    id("org.springframework.boot") version "3.2.0"
}

/* implementation("com.oracle.database.jdbc:ojdbc11:23.2") */
/*
 implementation("com.datastax.oss:java-driver-core:4.17.0")
*/
dependencies {
    api("org.apache.kafka:kafka-clients:3.6.0")
    implementation(platform("com.google.cloud:libraries-bom:26.0.0"))
    implementation("com.google.cloud:google-cloud-bigquery")
    runtimeOnly("org.postgresql:postgresql") { because("not mysql:mysql-connector-j") }
    testImplementation("redis.clients:jedis:5.0.0")
    testRuntimeOnly("com.mysql:mysql-connector-j:8.2.0")
    testFixturesImplementation("org.mongodb:mongodb-driver-sync:4.11.0")
    // compileOnly("net.snowflake:snowflake-jdbc:3.14.0")
}
`},
		truth: []testerFact{{"Kafka client", "build.gradle.kts", `kafka-clients`}, {"BigQuery client without a version", "build.gradle.kts", `bigquery`}, {"PostgreSQL driver", "build.gradle.kts", `^postgresql$`}},
		never: []string{`(?i)ojdbc|oracle|java-driver|jedis|mysql|mongo|snowflake|libraries-bom`},
	},
	{
		name: "s08-gradle-groovy",
		files: map[string]string{"service/build.gradle": `ext { kafkaVersion = '3.6.0' }
repositories { maven { url "https://ci:@@nexus@@@nexus.acme.com" } }
dependencies {
    implementation "org.apache.kafka:kafka-clients:${kafkaVersion}"
    implementation('org.springframework.boot:spring-boot-starter-data-redis') {
        exclude group: 'io.lettuce', module: 'lettuce-core'
    }
    implementation group: 'net.snowflake', name: 'snowflake-jdbc', version: '3.14.0'
    runtimeOnly 'com.microsoft.sqlserver:mssql-jdbc:12.4.2.jre11', 'org.postgresql:postgresql:42.7.0'
    testImplementation group: 'org.mongodb', name: 'mongodb-driver-sync', version: '4.11.0'
    integrationTestRuntimeOnly 'com.clickhouse:clickhouse-jdbc:0.5.0'
}
`},
		truth: []testerFact{{"Kafka client", "service/build.gradle", `kafka`}, {"Redis starter", "service/build.gradle", `redis`}, {"Snowflake driver in map notation", "service/build.gradle", `snowflake`}, {"SQL Server driver", "service/build.gradle", `mssql`}, {"PostgreSQL driver, second on its line", "service/build.gradle", `^postgresql$`}},
		never: []string{`(?i)lettuce|mongo|clickhouse|nexus`},
	},
	{
		name: "s09-env-comments",
		files: map[string]string{".env.example": `DATABASE_URL=postgresql://app:@@a@@@orders.c9akciq32rgz.eu-west-1.rds.amazonaws.com:5432/orders # old one was mysql://root:@@b@@@legacy.acme.com
REDIS_URL="redis://:pa#ss@@c@@@cache.acme.com:6379/0" # rotated by Jane
MONGO_URL='mongodb://app:@@d@@@mongo.acme.com:27017'	# tab before this
CLICKHOUSE_URL=http://ch.acme.com:8123#note
AMQP_URL=amqp://rabbit.acme.com # user guest, password Monsoon2021!
KAFKA_BROKERS=k1.acme.com:9092 # @@e@@
ES_URL=https://search.acme.com:9200 # ask search@acme.com
# SNOWFLAKE_ACCOUNT=ab12345
REPORT_DB_URL=postgres://reports.acme.com:5432/x? # why
`},
		truth: []testerFact{
			{"PostgreSQL's scheme, before a comment with a second URL", ".env.example", `^postgresql://$`},
			{"Redis, by address or name", ".env.example", `(?i)redis`},
			{"MongoDB's scheme before a tab and a comment", ".env.example", `^mongodb://$`},
			{"ClickHouse", ".env.example", `ch\.acme\.com:8123|CLICKHOUSE_URL`},
			{"RabbitMQ's scheme", ".env.example", `^amqp://$`},
			{"Kafka", ".env.example", `KAFKA_BROKERS`},
			{"a second PostgreSQL, in the other spelling of its scheme", ".env.example", `^postgres://$`},
		},
		also:    []testerFact{{"names", ".env.example", `^(DATABASE_URL|MONGO_URL|AMQP_URL|ES_URL|REPORT_DB_URL)$`}},
		never:   []string{`(?i)mysql|legacy|jane|SNOWFLAKE|guest|^https?://acme`},
		secrets: []string{"Monsoon2021!"},
	},
	{
		name: "s10-terraform-comments",
		files: map[string]string{"infra/main.tf": `terraform {
  required_providers {
    aws = { source = "hashicorp/aws" } # was { version = "4.0" and <<EOF
    # google = { source = "hashicorp/google" }
    snowflake = {
      source = "Snowflake-Labs/snowflake" // <<EOT
    }
  }
}

provider "aws" { region = "eu-west-1" } // eu only

locals {
  url  = "https://docs.acme.com/#/a" # see <<DOC
  glob = "arn:aws:s3:::lake/*"
}

resource "aws_kinesis_stream" "clicks" { # the clicks, <<EOF
  name = "clicks # not a comment"
}

/* resource "aws_redshift_cluster" "old" {} */ resource "aws_glue_job" "etl" {
  command = "x"
}

resource "aws_sfn_state_machine" "s" {
  definition = <<-JSON
    { "Comment": "resource below is text", "x": "/*" }
    resource "aws_docdb_cluster" "text" {}
    # JSON
    JSON
}

resource "aws_elasticache_cluster" "cache" {
  tags = { note = "a << b", token = "@@tag@@" }
}

/**
 * resource "aws_neptune_cluster" "n" {
 */
resource "aws_dynamodb_table" "t" {}
`},
		truth: []testerFact{
			{"AWS", "infra/main.tf", `^aws$`}, {"Snowflake", "infra/main.tf", `^snowflake$`}, {"Kinesis", "infra/main.tf", `aws_kinesis_stream`}, {"Glue, after a comment on its line", "infra/main.tf", `aws_glue_job`},
			{"Step Functions", "infra/main.tf", `aws_sfn_state_machine`}, {"ElastiCache, after a heredoc", "infra/main.tf", `aws_elasticache_cluster`}, {"DynamoDB, after a comment of several lines", "infra/main.tf", `aws_dynamodb_table`},
		},
		never: []string{`google|redshift|docdb|neptune`},
	},
	{
		name: "s11-dbt-long-names",
		files: map[string]string{
			"dbt_project.yml": "name: acme_marketing_attribution_and_customer_lifetime_value_v2\nprofile: marketing\n",
			"profiles.yml": `marketing:
  target: prod
  outputs:
    prod:
      type: snowflake
      account: acmeorg-analyticsaccount01
      database: ANALYTICS_PRODUCTION_EU_WEST_2024
      password: "Harvest Moon 77"
    serverless:
      type: redshift
      host: default-workgroup.123456789012.eu-central-1.redshift-serverless.amazonaws.com
      port: 5439
      dbname: dev
    synapse:
      type: synapse
      server: acmedataplatformproduction.sql.azuresynapse.net
      database: warehouse
    bq:
      type: bigquery
      project: acme-dataplatform-prod-384712
`,
		},
		truth: []testerFact{
			{"dbt project with a long name", "dbt_project.yml", `^acme_marketing_attribution_and_customer_lifetime_value_v2$`},
			{"Snowflake", "profiles.yml", `^snowflake$`}, {"its account", "profiles.yml", `acmeorg-analyticsaccount01`},
			{"Redshift Serverless host", "profiles.yml", `default-workgroup\.123456789012\.eu-central-1\.redshift-serverless`},
			{"Synapse host", "profiles.yml", `acmedataplatformproduction\.sql\.azuresynapse\.net`},
			{"Google project", "profiles.yml", `acme-dataplatform-prod-384712`},
		},
		also:    []testerFact{{"adapters", "profiles.yml", `^(redshift|synapse|bigquery)$`}},
		secrets: []string{"Harvest Moon 77"},
	},
	{
		name: "s12-images-and-folders",
		files: map[string]string{
			"services/customer-notification-preferences/docker-compose.yml": "services:\n  db:\n    image: mcr.microsoft.com/azure-sql-edge:latest\n    ports: ['1433:1433']\n  registry:\n    image: confluentinc/cp-schema-registry:7.5.0\n  ours:\n    image: 210987654321.dkr.ecr.ap-southeast-2.amazonaws.com/customernotificationpreferences/api:9f3c2ab\n",
			"infrastructure/environments/production-eu-west-1/kafka.tf":     "resource \"aws_msk_serverless_cluster\" \"main\" {}\nresource \"google_bigquery_data_transfer_config\" \"q\" {}\n",
			"platform/observability2024/elasticsearch/compose.yaml":         "services:\n  es:\n    image: docker.elastic.co/elasticsearch/elasticsearch:8.11.0\n",
		},
		truth: []testerFact{
			{"SQL Server, in a long folder name", "services/customer-notification-preferences/docker-compose.yml", `azure-sql-edge`},
			{"Schema registry", "services/customer-notification-preferences/docker-compose.yml", `cp-schema-registry`},
			{"AWS account via ECR", "services/customer-notification-preferences/docker-compose.yml", `^210987654321\.dkr\.ecr\.ap-southeast-2`},
			{"MSK Serverless", "infrastructure/environments/production-eu-west-1/kafka.tf", `aws_msk_serverless_cluster`},
			{"BigQuery transfers", "infrastructure/environments/production-eu-west-1/kafka.tf", `google_bigquery_data_transfer_config`},
			{"Elasticsearch", "platform/observability2024/elasticsearch/compose.yaml", `elasticsearch`},
		},
		also:  []testerFact{{"port", "docker-compose.yml", `1433`}},
		never: []string{`9f3c2ab|latest`},
	},
	{
		name: "s13-secrets-anew",
		files: map[string]string{
			"dbt_project.yml":    "name: \"GOCSPX-@@dbt@@\"\n",
			"profiles.yml":       "a:\n  outputs:\n    x:\n      type: postgres\n      host: \"app:@@host@@@pg.acme.com\"\n      dbname: \"@@db@@\"\n    y:\n      type: postgres\n      host: pg2.acme.com\n      dbname: sales\n",
			"requirements.txt":   "redis @ https://@@py@@@pypi.acme.com/redis.whl # @@py2@@\n",
			"composer.json":      "{\"require\": {\"@@php@@/x\": \"1\", \"predis/predis\": \"dev-@@php2@@\"}}\n",
			"Gemfile":            "gem \"pg\", git: \"https://@@rb@@@github.com/acme/pg\" # @@rb2@@\n",
			"build.gradle":       "dependencies {\n  implementation 'org.postgresql:postgresql:@@gr@@'\n  implementation group: 'x', name: '@@gr2@@'\n}\n",
			"App.csproj":         "<Project><ItemGroup><PackageReference Include=\"Npgsql\" Version=\"@@net@@\" /><PackageReference Include=\"@@net2@@\" /></ItemGroup></Project>\n",
			"main.tf":            "resource \"aws_sqs_queue\" \"q\" { # <<@@tf@@\n  x = \"y\" # @@tf2@@\n}\n",
			".env.example":       "REDIS_URL=redis://:@@e1@@ # @@e2@@\nQUEUE_URL=amqp://mq.acme.com#@@e3@@\nPG_URL=postgres://app:@@e4@@ @pg.acme.com\nX_@@E5@@_URL=1\nDB_URL=\"postgres://pg.acme.com\"@@e6@@\n",
			"@@dir@@/Chart.yaml": "dependencies:\n  - name: kafka\n    repository: https://@@chart@@@charts.acme.com # @@c2@@\n",
		},
		truth: []testerFact{
			{"PostgreSQL's second host", "profiles.yml", `pg2\.acme\.com`}, {"Redis client", "requirements.txt", `^redis$`}, {"Redis client", "composer.json", `predis`}, {"PostgreSQL driver", "Gemfile", `^pg$`},
			{"PostgreSQL driver", "build.gradle", `^postgresql$`}, {"SQS", "main.tf", `aws_sqs_queue`}, {"RabbitMQ", ".env.example", `amqp|QUEUE_URL`},
		},
		capped: []testerFact{{"PostgreSQL driver", "App.csproj", `(?i)npgsql`}, {"Kafka chart in a folder named like a token", "Chart.yaml", `^kafka$`}},
		also:   []testerFact{{"adapter", "profiles.yml", `^postgres$`}, {"names and schemes", ".env.example", `^(REDIS_URL|PG_URL|DB_URL|redis://|postgres://|postgres://pg\.acme\.com)$`}},
	},
	{
		name: "s14-rust-go-npm",
		files: map[string]string{
			"Cargo.toml":   "[package]\nname = \"redis\"\n\n[dependencies]\nsqlx = { version = \"0.7\", default-features = false, features = [\n  \"mysql\",\n  \"runtime-tokio\",\n] }\nlapin = \"2\"\n\n[dependencies.mongodb]\nversion = \"2\"\n\n[features]\npostgres = [\"sqlx/postgres\"]\n\n[dev-dependencies]\nclickhouse = \"0.11\"\n",
			"go.mod":       "module github.com/acme/x\n\ngo 1.22\n\nrequire github.com/snowflakedb/gosnowflake v1.7.0 // the warehouse\n\nrequire (\n\tcloud.google.com/go/pubsub v1.33.0\n\tgithub.com/lib/pq v1.10.9 // indirect\n)\n\nexclude github.com/go-sql-driver/mysql v1.5.0\n",
			"package.json": "{\"name\":\"mysql\",\"keywords\":[\"redis\"],\"dependencies\":{\"@google-cloud/bigquery\":\"^7\",\"kafkajs\":\"^2\"},\"peerDependencies\":{\"mongodb\":\"*\"},\"devDependencies\":{\"pg\":\"^8\"}}\n",
		},
		truth: []testerFact{
			{"MySQL through sqlx's feature, over several lines", "Cargo.toml", `(?i)sqlx|mysql`}, {"RabbitMQ client", "Cargo.toml", `lapin`}, {"MongoDB client in a table of its own", "Cargo.toml", `mongodb`},
			{"Snowflake driver", "go.mod", `snowflake`}, {"Pub/Sub client", "go.mod", `pubsub`}, {"BigQuery client", "package.json", `bigquery`}, {"Kafka client", "package.json", `kafkajs`},
		},
		also:  []testerFact{{"a peer is used too", "package.json", `^mongodb$`}},
		never: []string{`^redis$|clickhouse|lib/pq|go-sql-driver|^pg$`},
	},
	{
		name: "s15-airflow-and-maven",
		files: map[string]string{
			"requirements.txt":   "# apache-airflow-providers-mysql\napache-airflow[postgres,celery]==2.8.0\napache-airflow-providers-google==10.0\napache-airflow-providers-databricks\npyarrow\n",
			"pom.xml":            "<project>\n <name>kafka-clients</name>\n <dependencies>\n  <!-- <dependency><artifactId>jedis</artifactId></dependency>\n  -->\n  <dependency><groupId>com.amazon.redshift</groupId><artifactId>redshift-jdbc42</artifactId><exclusions><exclusion><artifactId>postgresql</artifactId></exclusion></exclusions></dependency>\n  <dependency>\n   <scope>test</scope>\n   <artifactId>mongodb-driver-sync</artifactId>\n  </dependency>\n </dependencies>\n</project>\n",
			"docker-compose.yml": "services:\n  airflow:\n    image: apache/airflow:2.8.0\n    ports: ['8080:8080']\n  db:\n    image: 'postgres:15' # not mariadb\n",
		},
		truth: []testerFact{
			{"Databricks through Airflow's provider", "requirements.txt", `(?i)databricks`}, {"Google through Airflow's provider", "requirements.txt", `(?i)google`}, {"Redshift driver", "pom.xml", `redshift`},
			{"Airflow via Compose", "docker-compose.yml", `apache/airflow`}, {"PostgreSQL via Compose", "docker-compose.yml", `^postgres$`},
		},
		also:  []testerFact{{"Airflow", "requirements.txt", `^apache-airflow$`}, {"port", "docker-compose.yml", `8080`}},
		never: []string{`(?i)mysql|jedis|kafka|mongo|^postgresql$|mariadb|pyarrow`},
	},
}

// TestTesterFifteenMoreRepositories counts as the forty are counted, with the same bars in proportion.
func TestTesterFifteenMoreRepositories(t *testing.T) {
	for _, way := range []string{"GraphQL", "REST"} {
		t.Run(way, func(t *testing.T) {
			h, config := newTesterHub(t)
			h.noQL = way == "REST"
			secrets := map[string][]string{}
			for _, r := range testerRepos2 {
				files, s := r.fill()
				if len(files) == 0 {
					files = nil
				}
				h.add(r.name, files)
				secrets[r.name] = s
			}
			got, out := testerOutput(t, config)
			var right, wrong, mistaken, missed, capped, cappedAll, offFound, offAll, leaks, clues, unjudged int
			for _, r := range testerRepos2 {
				list, _ := got[r.name][cluesKey].([]clue)
				clues += len(list)
				has := func(f testerFact) bool {
					re := regexp.MustCompile(f.value)
					return slices.ContainsFunc(list, func(c clue) bool { return strings.Contains(c.SeenIn, f.file) && re.MatchString(c.Value) })
				}
				for _, f := range r.truth {
					if has(f) {
						right++
					} else {
						missed++
						t.Logf("MISSED %s: %s, in %s", r.name, f.what, f.file)
					}
				}
				for _, f := range r.capped {
					cappedAll++
					if has(f) {
						capped++
					} else {
						t.Logf("limit  %s: %s, in %s", r.name, f.what, f.file)
					}
				}
				for _, f := range r.offList {
					offAll++
					if has(f) {
						offFound++
					}
				}
				for _, c := range list {
					said := c.Kind + " " + c.Value + " " + c.SeenIn
					assert.Empty(t, testerBroken(c), said)
					if slices.ContainsFunc(r.never, func(n string) bool { return regexp.MustCompile(n).MatchString(c.Value) }) {
						wrong++
						if testerMistaken[r.name+": "+said] {
							mistaken++
						}
						t.Logf("WRONG  %s: %s", r.name, said)
						continue
					}
					known := false
					for _, set := range [][]testerFact{r.truth, r.capped, r.offList, r.also} {
						known = known || slices.ContainsFunc(set, func(f testerFact) bool {
							return strings.Contains(c.SeenIn, f.file) && regexp.MustCompile(f.value).MatchString(c.Value)
						})
					}
					if known {
						continue
					}
					if ok, judged := testerHand[r.name+": "+said]; !judged {
						unjudged++
						t.Logf("JUDGE  %s: %s", r.name, said)
					} else if !ok {
						wrong++
						t.Logf("WRONG  %s: %s (by hand)", r.name, said)
					}
				}
				for _, l := range testerLeaks(out, secrets[r.name]) {
					leaks++
					t.Logf("LEAK   %s: %s", r.name, l)
				}
			}
			t.Logf("%s: %d clues; true facts plainly in a listed file: %d right, %d missed (%.1f%%); lost to the brief's limits: %d of %d; not on the list: %d (%d found all the same); wrong: %d, or %d without my own mistakes; leaks: %d",
				way, clues, right, missed, 100*float64(missed)/float64(right+missed), cappedAll-capped, cappedAll, offAll, offFound, wrong, wrong-mistaken, leaks)
			assert.Zero(t, unjudged, "clues to judge by hand")
			assert.LessOrEqual(t, leaks, testerMaxLeaks)
			assert.LessOrEqual(t, wrong-mistaken, testerMaxWrong, "wrong clues")
			assert.Less(t, float64(missed)/float64(right+missed), testerMaxMissShare)
		})
	}
}

// The second round, with the change open. Each test named TestTesterSecond fails on the code as it was read.

func TestTesterSecondARepositoryListedBesideRefusingOnesIsNeverRead(t *testing.T) {
	h, config := newTesterHub(t)
	shop := h.add("shop", map[string]string{"compose.yaml": testerCompose})
	for i := range 20 {
		h.add(fmt.Sprintf("closed%d", i), map[string]string{"compose.yaml": testerCompose})
	}
	h.hook = func(w http.ResponseWriter, req *http.Request) bool {
		if strings.Contains(req.URL.Path, "/acme/closed") {
			fail(w, http.StatusForbidden, "Resource not accessible by personal access token")
			return true
		}
		return false
	}
	for range 4 {
		discovered(t, config)
	}
	shop.pushed = shop.pushed.Add(1000 * time.Hour)
	shop.files = map[string]string{"compose.yaml": "services: {db: {image: mysql}}"}
	var got []string
	for range 5 {
		got = cluesOf(discovered(t, config)["shop"])
	}
	assert.Equal(t, []string{"image mysql compose.yaml"}, got, "five runs after a push, with twenty other repositories that refuse")
}

func TestTesterSecondARepositoryNotAskedBecauseOthersRefusedIsMarkedUnread(t *testing.T) {
	h, config := newTesterHub(t)
	for i := range 100 {
		h.add(fmt.Sprintf("open%d", i), map[string]string{"compose.yaml": testerCompose})
	}
	for i := range 60 {
		h.add(fmt.Sprintf("closed%d", i), map[string]string{"compose.yaml": testerCompose})
	}
	h.hook = func(w http.ResponseWriter, req *http.Request) bool {
		if strings.Contains(req.URL.Path, "/acme/closed") {
			fail(w, http.StatusForbidden, "Resource not accessible by personal access token")
			return true
		}
		return false
	}
	silent := 0
	for name, m := range discovered(t, config) {
		if strings.HasPrefix(name, "open") && m[cluesKey] == nil && m[cluesUnreadKey] == nil {
			silent++
		}
	}
	assert.Zero(t, silent, "repositories that were never asked and do not say so")
}

func TestTesterSecondARateLimitWithALongWaitIsTakenForARefusal(t *testing.T) {
	h, config := newTesterHub(t)
	h.add("shop", map[string]string{"compose.yaml": testerCompose})
	h.hook = func(w http.ResponseWriter, req *http.Request) bool {
		if strings.Contains(req.URL.Path, "/git/trees/") {
			w.Header().Set("Retry-After", "120")
			fail(w, http.StatusForbidden, "You have triggered an abuse detection mechanism.")
			return true
		}
		return false
	}
	assert.Equal(t, true, discovered(t, config)["shop"][cluesUnreadKey])
}

func TestTesterSecondAnEmptyAnswerForTheFolderAtTheTopWipesWhatWasKnown(t *testing.T) {
	h, config := newTesterHub(t)
	h.cut = true
	shop := h.add("shop", map[string]string{"compose.yaml": testerCompose})
	want := []string{"image postgres compose.yaml"}
	require.Equal(t, want, cluesOf(discovered(t, config)["shop"]))
	shop.pushed = shop.pushed.Add(time.Hour)
	h.hook = func(w http.ResponseWriter, req *http.Request) bool {
		if strings.Contains(req.URL.Path, "/git/trees/") && !req.URL.Query().Has("recursive") {
			writeJSON(w, 200, map[string]any{})
			return true
		}
		return false
	}
	assert.Equal(t, want, cluesOf(discovered(t, config)["shop"]), "while GitHub answers {}")
	h.hook = nil
	assert.Equal(t, want, cluesOf(discovered(t, config)["shop"]), "once GitHub answers properly again")
}

func TestTesterSecondOrdinaryNamesAreDropped(t *testing.T) {
	for _, host := range []string{"orders.cluster-cmyd1nk4gt7n.eu-west-1.rds.amazonaws.com", "dbc-d1e32c20-f01c.cloud.databricks.com", "acmedataplatformproduction.sql.azuresynapse.net"} {
		assert.True(t, clue{Kind: clueURL, Value: "databricks://" + host, SeenIn: "profiles.yml"}.allowed(), host)
	}
	image := "210987654321.dkr.ecr.ap-southeast-2.amazonaws.com/customernotificationpreferences/api"
	assert.True(t, clue{Kind: clueImage, Value: image, SeenIn: "compose.yaml"}.allowed(), image)
	assert.True(t, clue{Kind: clueResource, Value: "aws_servicecatalogappregistry_application", SeenIn: "main.tf"}.allowed(), "a Terraform resource")
}

func TestTesterSecondACommentInAPythonListIsReadAsPartOfIt(t *testing.T) {
	got := testerRead(t, "python", "pyproject.toml", "[project]\ndependencies = [\n  \"httpx\", # not \"pymongo\"\n  \"redis\", # see [1]\n  \"trino\",\n]\n")
	assert.Equal(t, []string{"driver redis pyproject.toml", "driver trino pyproject.toml"}, got)
}

func TestTesterSecondFilePatternsInGradleHideTheDependenciesBetweenThem(t *testing.T) {
	got := testerRead(t, "java", "build.gradle", "sourceSets { main { resources { include '**/*.sql' } } }\ndependencies {\n  implementation 'org.postgresql:postgresql:42.7.0'\n}\ntest { include '**/*Test.class' }\n")
	assert.Equal(t, []string{"driver postgresql build.gradle"}, got)
}

func TestTesterSecondAFilePatternInATerraformCommentHidesTheRestOfTheFile(t *testing.T) {
	got := testerRead(t, "terraform", "main.tf", "module \"m\" { source = \"./m\" } // like ../modules/*\nresource \"aws_db_instance\" \"a\" {}\n")
	assert.Equal(t, []string{"terraform_resource aws_db_instance main.tf"}, got)
}

func TestTesterSecondAnInnerEndClosesATestGroupInAGemfile(t *testing.T) {
	assert.Empty(t, testerRead(t, "ruby", "Gemfile", "group :development, :test do\n  platforms :mri do\n    gem \"debug\"\n  end\n  gem \"mongo\"\nend\n"))
}

// testerRepos3 are 12 repositories as people most often have them, written before the second change was read.
var testerRepos3 = []testerRepo{
	{
		name: "t01-fastapi",
		files: map[string]string{
			"README.md":          "# API\n",
			"requirements.txt":   "fastapi==0.110.0\nuvicorn[standard]==0.27.1\nsqlalchemy==2.0.27\npsycopg2-binary==2.9.9\nredis==5.0.1\nalembic==1.13.1\npydantic-settings==2.2.1\n",
			"docker-compose.yml": "version: \"3.9\"\n\nservices:\n  web:\n    build: .\n    command: uvicorn app.main:app --host 0.0.0.0\n    ports:\n      - \"8000:8000\"\n    env_file: .env\n    depends_on:\n      - db\n      - redis\n\n  db:\n    image: postgres:15\n    environment:\n      POSTGRES_USER: app\n      POSTGRES_PASSWORD: @@pw@@\n      POSTGRES_DB: app\n    ports:\n      - \"5432:5432\"\n    volumes:\n      - postgres_data:/var/lib/postgresql/data/\n\n  redis:\n    image: redis:7-alpine\n    ports:\n      - \"6379:6379\"\n\nvolumes:\n  postgres_data:\n",
			".env.example":       "DATABASE_URL=postgresql://app:password@db:5432/app\nREDIS_URL=redis://redis:6379/0\nSECRET_KEY=change-me\nDEBUG=true\n",
			"Dockerfile":         "FROM python:3.12-slim\n",
			"tests/test_app.py":  "import pytest\n",
		},
		truth: []testerFact{{"PostgreSQL driver", "requirements.txt", `psycopg2`}, {"Redis client", "requirements.txt", `^redis$`}, {"PostgreSQL via Compose", "docker-compose.yml", `^postgres$`}, {"its port", "docker-compose.yml", `^5432:5432`}, {"Redis via Compose", "docker-compose.yml", `^redis$`}, {"Redis's port", "docker-compose.yml", `^6379:6379`}, {"PostgreSQL via a URL", ".env.example", `postgres|DATABASE_URL`}, {"Redis via a URL", ".env.example", `redis|REDIS_URL`}},
		never: []string{`(?i)fastapi|uvicorn|alembic|sqlalchemy|python|SECRET`},
	},
	{
		name: "t02-express-mongo",
		files: map[string]string{
			"package.json":       "{\n  \"name\": \"storefront-api\",\n  \"version\": \"1.4.0\",\n  \"scripts\": {\n    \"start\": \"node index.js\",\n    \"dev\": \"nodemon index.js\"\n  },\n  \"dependencies\": {\n    \"@aws-sdk/client-s3\": \"^3.500.0\",\n    \"cors\": \"^2.8.5\",\n    \"dotenv\": \"^16.4.1\",\n    \"express\": \"^4.18.2\",\n    \"mongoose\": \"^8.1.1\"\n  },\n  \"devDependencies\": {\n    \"nodemon\": \"^3.0.3\"\n  }\n}\n",
			"package-lock.json":  "{\"packages\":{\"node_modules/redis\":{}}}\n",
			".env.example":       "PORT=3000\nMONGODB_URI=mongodb+srv://storefront:@@pw@@@cluster0.x7k2p.mongodb.net/storefront?retryWrites=true&w=majority\nJWT_SECRET=\nAWS_REGION=eu-west-1\nS3_BUCKET=\n",
			"docker-compose.yml": "services:\n  mongo:\n    image: mongo:7\n    restart: always\n    ports:\n      - 27017:27017\n",
		},
		truth: []testerFact{{"MongoDB driver", "package.json", `mongoose`}, {"S3 client", "package.json", `client-s3`}, {"MongoDB's scheme", ".env.example", `^mongodb://$`}, {"S3 via a variable's name", ".env.example", `^S3_BUCKET$`}, {"AWS via a variable's name", ".env.example", `^AWS_REGION$`}, {"MongoDB via Compose", "docker-compose.yml", `^mongo$`}, {"its port", "docker-compose.yml", `^27017`}},
		also:  []testerFact{{"name", ".env.example", `^MONGODB_URI$`}},
		never: []string{`(?i)redis|express|cors|JWT|nodemon`},
	},
	{
		name: "t03-dbt-snowflake",
		files: map[string]string{
			"dbt_project.yml":                   "name: 'analytics'\nversion: '1.0.0'\nconfig-version: 2\n\nprofile: 'analytics'\n\nmodel-paths: [\"models\"]\nseed-paths: [\"seeds\"]\n\nmodels:\n  analytics:\n    staging:\n      +materialized: view\n    marts:\n      +materialized: table\n",
			"profiles.yml":                      "analytics:\n  target: prod\n  outputs:\n    prod:\n      type: snowflake\n      account: fk48213.eu-central-1\n      user: \"{{ env_var('DBT_USER') }}\"\n      password: \"{{ env_var('DBT_PASSWORD') }}\"\n      role: TRANSFORMER\n      database: ANALYTICS\n      warehouse: TRANSFORMING\n      schema: MARTS\n      threads: 8\n",
			"packages.yml":                      "packages:\n  - package: dbt-labs/dbt_utils\n    version: 1.1.1\n",
			"requirements.txt":                  "dbt-core==1.7.8\ndbt-snowflake==1.7.2\nsqlfluff==3.0.0\n",
			"models/staging/stg_orders.sql":     "select * from {{ source('shop', 'orders') }}\n",
			"models/staging/_shop__sources.yml": "sources:\n  - name: shop\n",
		},
		truth: []testerFact{{"dbt project", "dbt_project.yml", `^analytics$`}, {"Snowflake", "profiles.yml", `^snowflake$`}, {"its account", "profiles.yml", `fk48213\.eu-central-1`}, {"Snowflake through dbt's adapter", "requirements.txt", `dbt-snowflake`}},
		also:  []testerFact{{"dbt", "requirements.txt", `^dbt-core$`}, {"the file", "dbt_project.yml", `^dbt_project\.yml$`}},
		never: []string{`TRANSFORM|env_var|sqlfluff|dbt_utils`},
	},
	{
		name: "t04-terraform-aws-platform",
		files: map[string]string{
			"main.tf":                  "module \"vpc\" {\n  source  = \"terraform-aws-modules/vpc/aws\"\n  version = \"~> 5.0\"\n\n  name = \"main\"\n  cidr = \"10.0.0.0/16\"\n}\n",
			"providers.tf":             "terraform {\n  required_version = \">= 1.6\"\n\n  required_providers {\n    aws = {\n      source  = \"hashicorp/aws\"\n      version = \"~> 5.30\"\n    }\n  }\n\n  backend \"s3\" {\n    bucket = \"acme-terraform-state\"\n    key    = \"platform/terraform.tfstate\"\n    region = \"eu-west-1\"\n  }\n}\n\nprovider \"aws\" {\n  region = var.region\n}\n",
			"rds.tf":                   "# Main application database\nresource \"aws_db_instance\" \"main\" {\n  identifier        = \"orders-${var.environment}\"\n  engine            = \"postgres\"\n  engine_version    = \"15.4\"\n  instance_class    = \"db.t4g.medium\"\n  allocated_storage = 50\n  username          = \"orders\"\n  password          = random_password.db.result\n}\n\nresource \"random_password\" \"db\" {\n  length = 32\n}\n",
			"s3.tf":                    "resource \"aws_s3_bucket\" \"uploads\" {\n  bucket = \"acme-uploads\"\n}\n\nresource \"aws_s3_bucket_versioning\" \"uploads\" {\n  bucket = aws_s3_bucket.uploads.id\n}\n",
			"sqs.tf":                   "resource \"aws_sqs_queue\" \"jobs\" {\n  name = \"jobs\"\n  redrive_policy = jsonencode({\n    maxReceiveCount = 4\n  })\n}\n",
			"variables.tf":             "variable \"region\" {\n  type    = string\n  default = \"eu-west-1\"\n}\n\nvariable \"environment\" {\n  type = string\n}\n",
			"outputs.tf":               "output \"db_endpoint\" {\n  value = aws_db_instance.main.endpoint\n}\n",
			"terraform.tfvars.example": "environment = \"dev\"\n",
		},
		truth: []testerFact{{"AWS", "providers.tf", `^aws$`}, {"RDS", "rds.tf", `^aws_db_instance$`}, {"S3", "s3.tf", `^aws_s3_bucket$`}, {"SQS", "sqs.tf", `^aws_sqs_queue$`}},
		also:  []testerFact{{"other resources", "rds.tf", `^random_password$`}, {"other resources", "s3.tf", `^aws_s3_bucket_versioning$`}},
		never: []string{`tfstate|vpc|cidr`},
	},
	{
		name: "t05-django-poetry",
		files: map[string]string{
			"pyproject.toml":     "[tool.poetry]\nname = \"crm\"\nversion = \"0.1.0\"\ndescription = \"Customer database\"\nauthors = [\"Jo <jo@acme.com>\"]\nreadme = \"README.md\"\n\n[tool.poetry.dependencies]\npython = \"^3.11\"\ndjango = \"^5.0\"\npsycopg = {extras = [\"binary\"], version = \"^3.1.18\"}\ncelery = {extras = [\"redis\"], version = \"^5.3.6\"}\nboto3 = \"^1.34.0\"\n\n[tool.poetry.group.dev.dependencies]\npytest = \"^8.0.0\"\nruff = \"^0.2.0\"\n\n[build-system]\nrequires = [\"poetry-core\"]\nbuild-backend = \"poetry.core.masonry.api\"\n",
			"docker-compose.yml": "services:\n  postgres:\n    image: postgres:16-alpine\n    ports: [\"5432:5432\"]\n  rabbitmq:\n    image: rabbitmq:3-management\n    ports:\n      - \"5672:5672\"\n      - \"15672:15672\"\n",
			".env.example":       "# Django\nDJANGO_SECRET_KEY=\nDJANGO_ALLOWED_HOSTS=localhost,127.0.0.1\n\n# Database\nPOSTGRES_HOST=localhost\nPOSTGRES_PORT=5432\nPOSTGRES_DB=crm\nPOSTGRES_USER=crm\nPOSTGRES_PASSWORD=crm\n\nCELERY_BROKER_URL=amqp://guest:guest@localhost:5672//\n",
		},
		truth: []testerFact{{"PostgreSQL driver", "pyproject.toml", `^psycopg$`}, {"AWS client", "pyproject.toml", `^boto3$`}, {"PostgreSQL via Compose", "docker-compose.yml", `^postgres$`}, {"RabbitMQ via Compose", "docker-compose.yml", `^rabbitmq$`}, {"RabbitMQ's port", "docker-compose.yml", `^5672`}, {"PostgreSQL via a variable's name", ".env.example", `^POSTGRES_HOST$`}, {"RabbitMQ's scheme", ".env.example", `^amqp://$`}},
		also:  []testerFact{{"other ports", "docker-compose.yml", `^(5432|15672)`}, {"other names", ".env.example", `^(POSTGRES_(DB|PASSWORD)|CELERY_BROKER_URL|DJANGO_ALLOWED_HOSTS)$`}},
		never: []string{`(?i)django$|celery$|pytest|SECRET|guest`},
	},
	{
		name: "t06-spring-boot-maven",
		files: map[string]string{
			"pom.xml":            "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<project xmlns=\"http://maven.apache.org/POM/4.0.0\">\n\t<modelVersion>4.0.0</modelVersion>\n\t<parent>\n\t\t<groupId>org.springframework.boot</groupId>\n\t\t<artifactId>spring-boot-starter-parent</artifactId>\n\t\t<version>3.2.2</version>\n\t</parent>\n\t<groupId>com.acme</groupId>\n\t<artifactId>billing</artifactId>\n\t<dependencies>\n\t\t<dependency>\n\t\t\t<groupId>org.springframework.boot</groupId>\n\t\t\t<artifactId>spring-boot-starter-data-jpa</artifactId>\n\t\t</dependency>\n\t\t<dependency>\n\t\t\t<groupId>org.springframework.kafka</groupId>\n\t\t\t<artifactId>spring-kafka</artifactId>\n\t\t</dependency>\n\t\t<dependency>\n\t\t\t<groupId>com.mysql</groupId>\n\t\t\t<artifactId>mysql-connector-j</artifactId>\n\t\t\t<scope>runtime</scope>\n\t\t</dependency>\n\t\t<dependency>\n\t\t\t<groupId>com.h2database</groupId>\n\t\t\t<artifactId>h2</artifactId>\n\t\t\t<scope>test</scope>\n\t\t</dependency>\n\t</dependencies>\n</project>\n",
			"docker-compose.yml": "version: '3'\nservices:\n  mysql:\n    image: mysql:8.0\n    environment:\n      MYSQL_ROOT_PASSWORD: root\n      MYSQL_DATABASE: billing\n    ports:\n      - '3306:3306'\n  zookeeper:\n    image: confluentinc/cp-zookeeper:7.5.0\n  kafka:\n    image: confluentinc/cp-kafka:7.5.0\n    depends_on: [zookeeper]\n    ports:\n      - '9092:9092'\n",
			"src/main/resources/application.properties": "spring.datasource.url=jdbc:mysql://localhost:3306/billing\nspring.datasource.password=@@pw@@\n",
		},
		truth:   []testerFact{{"MySQL driver", "pom.xml", `^mysql-connector-j$`}, {"Kafka client", "pom.xml", `kafka`}, {"MySQL via Compose", "docker-compose.yml", `^mysql$`}, {"its port", "docker-compose.yml", `^3306`}, {"Kafka via Compose", "docker-compose.yml", `cp-kafka$`}, {"Kafka's port", "docker-compose.yml", `^9092`}},
		offList: []testerFact{{"the database's address", "src/main/resources/application.properties", `localhost:3306`}},
		also:    []testerFact{{"ZooKeeper", "docker-compose.yml", `cp-zookeeper$`}},
		never:   []string{`h2|starter-parent|billing`},
	},
	{
		name: "t07-go-service-helm",
		files: map[string]string{
			"go.mod":             "module github.com/acme/ledger\n\ngo 1.22\n\nrequire (\n\tgithub.com/go-chi/chi/v5 v5.0.12\n\tgithub.com/jackc/pgx/v5 v5.5.3\n\tgithub.com/nats-io/nats.go v1.33.1\n\tgithub.com/redis/go-redis/v9 v9.5.1\n\tgo.uber.org/zap v1.27.0\n)\n\nrequire (\n\tgithub.com/cespare/xxhash/v2 v2.2.0 // indirect\n\tgithub.com/jackc/pgpassfile v1.0.0 // indirect\n)\n",
			"cmd/ledger/main.go": "package main\n",
			"chart/Chart.yaml":   "apiVersion: v2\nname: ledger\ndescription: A Helm chart for Kubernetes\ntype: application\nversion: 0.1.0\nappVersion: \"1.16.0\"\ndependencies:\n  - name: postgresql\n    version: 13.2.24\n    repository: https://charts.bitnami.com/bitnami\n    condition: postgresql.enabled\n  - name: nats\n    version: 1.1.7\n    repository: https://nats-io.github.io/k8s/helm/charts/\n",
			"chart/values.yaml":  "image:\n  repository: ghcr.io/acme/ledger\n",
			".env.example":       "LEDGER_DATABASE_URL=postgres://ledger:ledger@localhost:5432/ledger?sslmode=disable\nLEDGER_REDIS_ADDR=localhost:6379\nLEDGER_NATS_URL=nats://localhost:4222\nLEDGER_LOG_LEVEL=info\n",
		},
		truth: []testerFact{{"PostgreSQL driver", "go.mod", `jackc/pgx`}, {"Redis client", "go.mod", `go-redis`}, {"NATS client", "go.mod", `nats\.go`}, {"PostgreSQL chart", "chart/Chart.yaml", `^postgresql$`}, {"NATS chart", "chart/Chart.yaml", `^nats$`}, {"PostgreSQL's scheme", ".env.example", `^postgres://$`}, {"NATS's scheme", ".env.example", `^nats://$`}},
		also:  []testerFact{{"names", ".env.example", `^LEDGER_(DATABASE|NATS)_URL$`}, {"the file", "chart/Chart.yaml", `^Chart\.yaml$`}},
		never: []string{`chi|zap|xxhash|pgpassfile|^ledger$|LOG_LEVEL`},
	},
	{
		name: "t08-rails",
		files: map[string]string{
			"Gemfile":             "source \"https://rubygems.org\"\n\nruby \"3.3.0\"\n\n# Bundle edge Rails instead: gem \"rails\", github: \"rails/rails\", branch: \"main\"\ngem \"rails\", \"~> 7.1.3\"\n\n# Use postgresql as the database for Active Record\ngem \"pg\", \"~> 1.1\"\n\n# Use the Puma web server [https://github.com/puma/puma]\ngem \"puma\", \">= 5.0\"\n\n# Use Redis adapter to run Action Cable in production\ngem \"redis\", \">= 4.0.1\"\n\ngem \"sidekiq\"\ngem \"aws-sdk-s3\", require: false\n\ngroup :development, :test do\n  # See https://guides.rubyonrails.org/debugging_rails_applications.html\n  gem \"debug\", platforms: %i[ mri windows ]\nend\n\ngroup :test do\n  gem \"capybara\"\n  gem \"selenium-webdriver\"\nend\n",
			"config/database.yml": "default: &default\n  adapter: postgresql\n",
			"package.json":        "{\n  \"name\": \"app\",\n  \"private\": \"true\",\n  \"dependencies\": {\n    \"@hotwired/stimulus\": \"^3.2.2\",\n    \"esbuild\": \"^0.20.0\"\n  }\n}\n",
			"docker-compose.yml":  "services:\n  db:\n    image: postgres:16\n    environment:\n      POSTGRES_HOST_AUTH_METHOD: trust\n    ports: [\"5432:5432\"]\n  redis:\n    image: redis:7\n    ports: [\"6379:6379\"]\n",
		},
		truth:   []testerFact{{"PostgreSQL driver", "Gemfile", `^pg$`}, {"Redis client", "Gemfile", `^redis$`}, {"S3 client", "Gemfile", `^aws-sdk-s3$`}, {"PostgreSQL via Compose", "docker-compose.yml", `^postgres$`}, {"Redis via Compose", "docker-compose.yml", `^redis$`}},
		offList: []testerFact{{"PostgreSQL in Rails' config", "config/database.yml", `postgresql`}},
		also:    []testerFact{{"ports", "docker-compose.yml", `^(5432|6379)`}},
		never:   []string{`rails|puma|capybara|sidekiq|esbuild`},
	},
	{
		name: "t09-dotnet-azure",
		files: map[string]string{
			"Acme.Orders.sln": "Microsoft Visual Studio Solution File, Format Version 12.00\n",
			"src/Acme.Orders.Api/Acme.Orders.Api.csproj": "<Project Sdk=\"Microsoft.NET.Sdk.Web\">\n\n  <PropertyGroup>\n    <TargetFramework>net8.0</TargetFramework>\n    <Nullable>enable</Nullable>\n    <UserSecretsId>0f6b2c1e-7a53-4d0b-9a62-1b2f0c9f4d11</UserSecretsId>\n  </PropertyGroup>\n\n  <ItemGroup>\n    <PackageReference Include=\"Azure.Storage.Blobs\" Version=\"12.19.1\" />\n    <PackageReference Include=\"Microsoft.EntityFrameworkCore.SqlServer\" Version=\"8.0.2\" />\n    <PackageReference Include=\"Microsoft.EntityFrameworkCore.Tools\" Version=\"8.0.2\">\n      <PrivateAssets>all</PrivateAssets>\n    </PackageReference>\n    <PackageReference Include=\"StackExchange.Redis\" Version=\"2.7.17\" />\n    <PackageReference Include=\"Swashbuckle.AspNetCore\" Version=\"6.5.0\" />\n  </ItemGroup>\n\n</Project>\n",
			"src/Acme.Orders.Api/appsettings.json":       "{\"ConnectionStrings\":{\"Orders\":\"Server=tcp:acme.database.windows.net;Password=@@pw@@\"}}\n",
			"infra/main.tf":                              "terraform {\n  required_providers {\n    azurerm = {\n      source  = \"hashicorp/azurerm\"\n      version = \"=3.90.0\"\n    }\n  }\n}\n\nprovider \"azurerm\" {\n  features {}\n}\n\nresource \"azurerm_resource_group\" \"main\" {\n  name     = \"rg-orders\"\n  location = \"West Europe\"\n}\n\nresource \"azurerm_mssql_server\" \"main\" {\n  name                         = \"sql-orders\"\n  administrator_login          = \"sqladmin\"\n  administrator_login_password = var.sql_password\n}\n\nresource \"azurerm_mssql_database\" \"orders\" {\n  name      = \"orders\"\n  server_id = azurerm_mssql_server.main.id\n}\n\nresource \"azurerm_redis_cache\" \"main\" {\n  name = \"redis-orders\"\n}\n",
		},
		truth:   []testerFact{{"Azure storage client", "Acme.Orders.Api.csproj", `azure\.storage\.blobs`}, {"SQL Server driver", "Acme.Orders.Api.csproj", `sqlserver`}, {"Redis client", "Acme.Orders.Api.csproj", `redis`}, {"Azure", "infra/main.tf", `^azurerm$`}, {"SQL Server on Azure", "infra/main.tf", `azurerm_mssql_server`}, {"Redis on Azure", "infra/main.tf", `azurerm_redis_cache`}},
		offList: []testerFact{{"the server's address", "appsettings.json", `acme\.database\.windows\.net`}},
		also:    []testerFact{{"other resources", "infra/main.tf", `^azurerm_(resource_group|mssql_database)$`}},
		never:   []string{`(?i)swashbuckle|tools|0f6b2c1e`},
	},
	{
		name: "t10-laravel",
		files: map[string]string{
			"composer.json":      "{\n    \"name\": \"laravel/laravel\",\n    \"type\": \"project\",\n    \"description\": \"The skeleton application for the Laravel framework.\",\n    \"keywords\": [\"laravel\", \"framework\"],\n    \"require\": {\n        \"php\": \"^8.2\",\n        \"guzzlehttp/guzzle\": \"^7.2\",\n        \"laravel/framework\": \"^11.0\",\n        \"league/flysystem-aws-s3-v3\": \"^3.0\",\n        \"predis/predis\": \"^2.2\"\n    },\n    \"require-dev\": {\n        \"fakerphp/faker\": \"^1.23\",\n        \"laravel/sail\": \"^1.26\",\n        \"phpunit/phpunit\": \"^10.5\"\n    }\n}\n",
			"docker-compose.yml": "services:\n    laravel.test:\n        build:\n            context: ./vendor/laravel/sail/runtimes/8.3\n        image: sail-8.3/app\n        ports:\n            - '${APP_PORT:-80}:80'\n    mysql:\n        image: 'mysql/mysql-server:8.0'\n        ports:\n            - '${FORWARD_DB_PORT:-3306}:3306'\n        environment:\n            MYSQL_ROOT_PASSWORD: '${DB_PASSWORD}'\n    redis:\n        image: 'redis:alpine'\n        ports:\n            - '${FORWARD_REDIS_PORT:-6379}:6379'\n",
			".env.example":       "APP_NAME=Laravel\nAPP_ENV=local\nAPP_KEY=\nAPP_URL=http://localhost\n\nDB_CONNECTION=mysql\nDB_HOST=127.0.0.1\nDB_PORT=3306\nDB_DATABASE=laravel\nDB_USERNAME=root\nDB_PASSWORD=\n\nREDIS_HOST=127.0.0.1\nREDIS_PASSWORD=null\nREDIS_PORT=6379\n\nMAIL_MAILER=log\nMAIL_HOST=127.0.0.1\n\nAWS_ACCESS_KEY_ID=\nAWS_SECRET_ACCESS_KEY=\nAWS_DEFAULT_REGION=us-east-1\nAWS_BUCKET=\n",
		},
		truth:   []testerFact{{"Redis client", "composer.json", `predis`}, {"MySQL via Compose", "docker-compose.yml", `^mysql/mysql-server$`}, {"its port, from a variable's default", "docker-compose.yml", `^3306:3306`}, {"Redis via Compose", "docker-compose.yml", `^redis$`}, {"Redis via a variable's name", ".env.example", `^REDIS_HOST$`}, {"S3 via a variable's name", ".env.example", `^AWS_BUCKET$`}},
		offList: []testerFact{{"MySQL, which only a plain value says", ".env.example", `mysql`}},
		also:    []testerFact{{"other names", ".env.example", `^(DB_HOST|DB_DATABASE|DB_PASSWORD|REDIS_PASSWORD|AWS_ACCESS_KEY_ID|AWS_DEFAULT_REGION|APP_URL|http://localhost)$`}, {"Redis's port", "docker-compose.yml", `^6379`}},
		never:   []string{`(?i)MAIL|sail|faker|phpunit`},
	},
	{
		name: "t11-airflow-pipelines",
		files: map[string]string{
			"docker-compose.yaml": "version: '3.8'\nx-airflow-common:\n  &airflow-common\n  image: ${AIRFLOW_IMAGE_NAME:-apache/airflow:2.8.1}\n  environment:\n    &airflow-common-env\n    AIRFLOW__CORE__EXECUTOR: CeleryExecutor\n    AIRFLOW__DATABASE__SQL_ALCHEMY_CONN: postgresql+psycopg2://airflow:airflow@postgres/airflow\n    AIRFLOW__CORE__FERNET_KEY: '@@fernet@@'\n  volumes:\n    - ${AIRFLOW_PROJ_DIR:-.}/dags:/opt/airflow/dags\nservices:\n  postgres:\n    image: postgres:13\n    environment:\n      POSTGRES_PASSWORD: airflow\n  redis:\n    image: redis:latest\n    expose:\n      - 6379\n  airflow-webserver:\n    <<: *airflow-common\n    command: webserver\n    ports:\n      - \"8080:8080\"\n  airflow-scheduler:\n    <<: *airflow-common\n    command: scheduler\n",
			"requirements.txt":    "apache-airflow==2.8.1\napache-airflow-providers-amazon==8.16.0\napache-airflow-providers-snowflake==5.2.1\npandas==2.1.4\nsnowflake-connector-python==3.7.0\n",
			"dags/load_orders.py": "from airflow import DAG\n",
			".env.example":        "AIRFLOW_UID=50000\nSNOWFLAKE_ACCOUNT=\nSNOWFLAKE_USER=\nSNOWFLAKE_PASSWORD=\nSNOWFLAKE_WAREHOUSE=\n",
		},
		truth: []testerFact{{"Airflow via Compose", "docker-compose.yaml", `^apache/airflow$`}, {"PostgreSQL via Compose", "docker-compose.yaml", `^postgres$`}, {"Redis via Compose", "docker-compose.yaml", `^redis$`}, {"Snowflake driver", "requirements.txt", `^snowflake-connector-python$`}, {"AWS through Airflow's provider", "requirements.txt", `amazon`}, {"Snowflake via a variable's name", ".env.example", `^SNOWFLAKE_ACCOUNT$`}},
		also:  []testerFact{{"port", "docker-compose.yaml", `^8080`}, {"Airflow and its provider", "requirements.txt", `^apache-airflow`}, {"names", ".env.example", `^SNOWFLAKE_(PASSWORD|WAREHOUSE)$`}},
		never: []string{`pandas|UID|FERNET|6379`},
	},
	{
		name: "t12-turborepo",
		files: map[string]string{
			"package.json":                "{\n  \"name\": \"acme\",\n  \"private\": true,\n  \"workspaces\": [\"apps/*\", \"packages/*\"],\n  \"scripts\": { \"build\": \"turbo build\" },\n  \"devDependencies\": { \"turbo\": \"^1.12.0\", \"prettier\": \"^3.2.0\" }\n}\n",
			"turbo.json":                  "{}\n",
			"apps/web/package.json":       "{\n  \"name\": \"web\",\n  \"dependencies\": { \"next\": \"14.1.0\", \"react\": \"18.2.0\" }\n}\n",
			"apps/web/.env.example":       "NEXT_PUBLIC_API_URL=http://localhost:4000\n",
			"apps/api/package.json":       "{\n  \"name\": \"api\",\n  \"dependencies\": { \"fastify\": \"^4.26.0\", \"pg\": \"^8.11.3\", \"kafkajs\": \"^2.2.4\" }\n}\n",
			"apps/api/.env.example":       "DATABASE_URL=\"postgresql://postgres:postgres@localhost:5432/acme\"\nKAFKA_BROKERS=\"localhost:9092\"\n",
			"docker-compose.yml":          "services:\n  postgres:\n    image: postgres:16\n    ports:\n      - 5432:5432\n    environment:\n      - POSTGRES_PASSWORD=postgres\n  kafka:\n    image: bitnami/kafka:3.6\n    ports:\n      - 9092:9092\n",
			"infra/cloudrun/main.tf":      "provider \"google\" {\n  project = \"acme-prod\"\n  region  = \"europe-west1\"\n}\n\nresource \"google_cloud_run_v2_service\" \"api\" {\n  name     = \"api\"\n  location = \"europe-west1\"\n}\n\nresource \"google_sql_database_instance\" \"main\" {\n  name             = \"main\"\n  database_version = \"POSTGRES_16\"\n}\n",
			"infra/cloudrun/variables.tf": "variable \"image\" {}\n",
		},
		truth:  []testerFact{{"PostgreSQL via Compose", "docker-compose.yml", `^postgres$`}, {"Kafka via Compose", "docker-compose.yml", `^bitnami/kafka$`}, {"Google Cloud", "infra/cloudrun/main.tf", `^google$`}, {"Cloud SQL", "infra/cloudrun/main.tf", `google_sql_database_instance`}, {"PostgreSQL's scheme", "apps/api/.env.example", `^postgres(ql)?://$`}, {"Kafka via a variable's name", "apps/api/.env.example", `^KAFKA_BROKERS$`}},
		capped: []testerFact{{"PostgreSQL driver in a workspace member", "apps/api/package.json", `^pg$`}, {"Kafka client in a workspace member", "apps/api/package.json", `kafkajs`}},
		also:   []testerFact{{"ports", "docker-compose.yml", `^(5432|9092)`}, {"names and addresses", ".env.example", `^(DATABASE_URL|NEXT_PUBLIC_API_URL|http://localhost:4000)$`}, {"Cloud Run", "infra/cloudrun/main.tf", `google_cloud_run_v2_service`}},
		never:  []string{`turbo|prettier|next$|react|fastify`},
	},
}

// TestTesterTwelveOrdinaryRepositories counts as the forty are counted, with the same bars in proportion.
func TestTesterTwelveOrdinaryRepositories(t *testing.T) {
	for _, way := range []string{"GraphQL", "REST"} {
		t.Run(way, func(t *testing.T) {
			h, config := newTesterHub(t)
			h.noQL = way == "REST"
			secrets := map[string][]string{}
			for _, r := range testerRepos3 {
				files, s := r.fill()
				if len(files) == 0 {
					files = nil
				}
				h.add(r.name, files)
				secrets[r.name] = s
			}
			got, out := testerOutput(t, config)
			var right, wrong, mistaken, missed, capped, cappedAll, offFound, offAll, leaks, clues, unjudged int
			for _, r := range testerRepos3 {
				list, _ := got[r.name][cluesKey].([]clue)
				clues += len(list)
				has := func(f testerFact) bool {
					re := regexp.MustCompile(f.value)
					return slices.ContainsFunc(list, func(c clue) bool { return strings.Contains(c.SeenIn, f.file) && re.MatchString(c.Value) })
				}
				for _, f := range r.truth {
					if has(f) {
						right++
					} else {
						missed++
						t.Logf("MISSED %s: %s, in %s", r.name, f.what, f.file)
					}
				}
				for _, f := range r.capped {
					cappedAll++
					if has(f) {
						capped++
					} else {
						t.Logf("limit  %s: %s, in %s", r.name, f.what, f.file)
					}
				}
				for _, f := range r.offList {
					offAll++
					if has(f) {
						offFound++
					}
				}
				for _, c := range list {
					said := c.Kind + " " + c.Value + " " + c.SeenIn
					assert.Empty(t, testerBroken(c), said)
					if slices.ContainsFunc(r.never, func(n string) bool { return regexp.MustCompile(n).MatchString(c.Value) }) {
						wrong++
						if testerMistaken[r.name+": "+said] {
							mistaken++
						}
						t.Logf("WRONG  %s: %s", r.name, said)
						continue
					}
					known := false
					for _, set := range [][]testerFact{r.truth, r.capped, r.offList, r.also} {
						known = known || slices.ContainsFunc(set, func(f testerFact) bool {
							return strings.Contains(c.SeenIn, f.file) && regexp.MustCompile(f.value).MatchString(c.Value)
						})
					}
					if known {
						continue
					}
					if ok, judged := testerHand[r.name+": "+said]; !judged {
						unjudged++
						t.Logf("JUDGE  %s: %s", r.name, said)
					} else if !ok {
						wrong++
						t.Logf("WRONG  %s: %s (by hand)", r.name, said)
					}
				}
				for _, l := range testerLeaks(out, secrets[r.name]) {
					leaks++
					t.Logf("LEAK   %s: %s", r.name, l)
				}
			}
			t.Logf("%s: %d clues; true facts plainly in a listed file: %d right, %d missed (%.1f%%); lost to the brief's limits: %d of %d; not on the list: %d (%d found all the same); wrong: %d, or %d without my own mistakes; leaks: %d",
				way, clues, right, missed, 100*float64(missed)/float64(right+missed), cappedAll-capped, cappedAll, offAll, offFound, wrong, wrong-mistaken, leaks)
			assert.Zero(t, unjudged, "clues to judge by hand")
			assert.LessOrEqual(t, leaks, testerMaxLeaks)
			assert.LessOrEqual(t, wrong-mistaken, testerMaxWrong, "wrong clues")
			assert.Less(t, float64(missed)/float64(right+missed), testerMaxMissShare)
		})
	}
}

// The two below were faults of the third round and are mended. In both the contract changed since: what the token may no longer read is not shown, and of profiles.yml no database name is kept.

func TestTesterThirdRepositoriesThatStopLettingTheTokenReadHoldUpOthers(t *testing.T) {
	h, config := newTesterHub(t)
	for i := range 45 {
		h.add(fmt.Sprintf("lost%d", i), map[string]string{"compose.yaml": testerCompose})
	}
	discovered(t, config)
	h.add("new", map[string]string{"compose.yaml": testerCompose})
	for i := range 45 {
		h.repos[i].pushed = h.repos[i].pushed.Add(1000 * time.Hour)
	}
	h.hook = func(w http.ResponseWriter, req *http.Request) bool {
		if strings.Contains(req.URL.Path, "/acme/lost") {
			fail(w, http.StatusForbidden, "Resource not accessible by personal access token")
			return true
		}
		return false
	}
	var got map[string]map[string]any
	for range 8 {
		got = discovered(t, config)
	}
	assert.Equal(t, []string{"image postgres compose.yaml"}, cluesOf(got["new"]))
	for i := range 45 {
		assert.NotContains(t, got[fmt.Sprintf("lost%d", i)], cluesKey, "what the token may no longer read is not shown")
	}
}

func TestTesterThirdAnAuroraHostInAProfileIsKept(t *testing.T) {
	got := testerRead(t, "dbt profiles", "profiles.yml", "p: {outputs: {a: {type: postgres, host: orders.cluster-c9a4c7i3r2gz.eu-west-1.rds.amazonaws.com, port: 5432, dbname: orders}}}")
	assert.Contains(t, got, "url postgres://orders.cluster-c9a4c7i3r2gz.eu-west-1.rds.amazonaws.com:5432 profiles.yml")
}

// The fourth round, on the change the security review asked for. What follows held.

// testerPrivate is a repository whose facts are told apart from those of a public one.
var testerPrivate = map[string]string{"compose.yaml": "services: {db: {image: mysql}}", ".env.example": "A_URL=postgres://u:p@h.acme.com:5432/x"}

// testerConnected is the config as internal/integrations/githubconnect/inject.go leaves it: no connection, a token nobody has seen before, and the App's name.
func testerConnected(config pluginsdk.RawConfig, token string) pluginsdk.RawConfig {
	delete(config, "connection")
	config["token"], config["app_slug"], config["include_private"], config["find_sources"] = "ghs_"+testerSecret("connected", token), "marmot-data", false, true
	return config
}

// Two pipelines share an App, an owner and all settings, and so a file, while each one's token lists other repositories.
func TestTesterFourthTwoPipelinesOfOneAppShowOnlyWhatTheyList(t *testing.T) {
	h, config := newTesterHub(t)
	h.add("open", map[string]string{"compose.yaml": testerCompose})
	h.add("closed", testerPrivate).meta = map[string]any{"private": true}
	all := h.repos
	for run := range 4 {
		for i, name := range []string{"open", "closed"} {
			h.repos = all[i : i+1]
			token := fmt.Sprintf("%s-%d", name, run)
			got, out := testerOutput(t, testerConnected(config, token))
			assert.Len(t, got, 1)
			assert.Equal(t, name == "closed", slices.Contains(cluesOf(got[name]), "image mysql compose.yaml"))
			assert.Equal(t, name == "open", slices.Contains(cluesOf(got[name]), "image postgres compose.yaml"))
			assert.Equal(t, name == "closed", strings.Contains(out, "mysql"), "in the result, the logs and the file after the run of %s", name)
			assert.Empty(t, testerLeaks(out, []string{testerSecret("connected", token)}), "the token")
			assert.Len(t, cacheFiles(t), 1)
		}
	}
	h.repos = all
	discovered(t, testerConnected(config, "x"))
	config["app_slug"] = "another"
	discovered(t, config)
	assert.Len(t, cacheFiles(t), 2, "another App has a file of its own")
}

// Private and internal repositories are read only when find_sources stands in the config and is true.
func TestTesterFourthPrivateFactsNeedAnExplicitYes(t *testing.T) {
	for name, set := range map[string]func(pluginsdk.RawConfig){
		"absent": func(c pluginsdk.RawConfig) { delete(c, "find_sources") },
		"null":   func(c pluginsdk.RawConfig) { c["find_sources"] = nil },
		"false":  func(c pluginsdk.RawConfig) { c["find_sources"] = false },
	} {
		for _, connected := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, connected %v", name, connected), func(t *testing.T) {
				h, config := newTesterHub(t)
				h.add("open", map[string]string{"compose.yaml": testerCompose})
				h.add("closed", testerPrivate).meta = map[string]any{"private": true}
				h.add("internal", testerPrivate).meta = map[string]any{"visibility": "internal"}
				config["find_sources"], config["include_private"] = true, true
				if connected {
					config = testerConnected(config, "a")
				}
				got, out := testerOutput(t, config)
				require.Contains(t, out, "mysql")
				require.NotEmpty(t, cluesOf(got["closed"]))
				set(config)
				asked := 0
				h.hook = func(_ http.ResponseWriter, req *http.Request) bool {
					if testerPath("/closed/git/", "/internal/git/")(req) {
						asked++
					}
					return false
				}
				h.repos[1].pushed, h.repos[2].pushed = h.repos[1].pushed.Add(time.Hour), h.repos[2].pushed.Add(time.Hour)
				got, out = testerOutput(t, config)
				assert.Len(t, got, 3)
				assert.Zero(t, asked, "calls for their files")
				assert.NotContains(t, out, "mysql", "in the result, the logs and what an earlier run left in the file")
				assert.Equal(t, name == "absent", len(cluesOf(got["open"])) > 0)
				// A public repository that becomes private is no longer told of either.
				h.repos[0].meta = map[string]any{"private": true}
				_, out = testerOutput(t, config)
				assert.NotContains(t, out, `"postgres"`)
			})
		}
	}
}

// Whatever stands in an example environment file, only names and schemes of a fixed list come out.
func TestTesterFourthNothingButNamesAndSchemesLeavesAnExampleFile(t *testing.T) {
	r := rand.New(rand.NewSource(9)) //nolint:gosec // G404: test data that must be the same each time
	const signs = "abcXYZ019 @/:#?;,.!$%&*+-_=~^|\\'\"()[]{}<>\t\r"
	pick := func(list ...string) string { return list[r.Intn(len(list))] }
	allowed := map[string]bool{"env A_URL": true, "env DB_PASSWORD": true, "env X_TOKEN": true, "url postgres://": true, "url mysql://": true, "url redis://": true}
	for range 300_000 {
		text := ""
		for range 1 + r.Intn(3) {
			text += pick("", "export ", " ", "# ") + pick("A_URL", "DB_PASSWORD", "X_TOKEN", "S", "SMTP_HOST") + pick("=", ": ", "=\"", "='", " = ")
			text += pick("postgres://", "jdbc:mysql://", "http://", "https://", "redis+x://", "hunter2://", "", "S3://")
			for range r.Intn(25) {
				text += string(signs[r.Intn(len(signs))])
			}
			text += "\n"
		}
		readEnvExample(text, func(kind, value string) {
			if value != "" && !allowed[kind+" "+value] {
				t.Fatalf("%q gives %s %s", text, kind, value)
			}
		})
	}
}

// A refusal of the list, of the folder at the top or of a file drops the old clues, also from the file on disk. Any other failure, a rate limit answered with 403 among them, keeps them.
func TestTesterFourthOnlyARefusalDropsTheOldClues(t *testing.T) {
	want := []string{"image postgres compose.yaml"}
	for _, where := range []string{"list", "top", "file"} {
		for _, f := range []struct {
			status  int
			message string
			keeps   bool
		}{{403, "Resource not accessible by integration", false}, {404, "Not Found", false}, {403, "You have exceeded a secondary rate limit", true}, {429, "Too many", true}, {401, "Bad credentials", true}, {500, "Oops", true}, {502, "Oops", true}} {
			t.Run(fmt.Sprintf("%s %d %s", where, f.status, f.message), func(t *testing.T) {
				h, config := newTesterHub(t)
				h.noQL, h.cut = true, true
				shop := h.add("shop", map[string]string{"compose.yaml": testerCompose})
				require.Equal(t, want, cluesOf(discovered(t, config)["shop"]))
				shop.pushed = shop.pushed.Add(time.Hour)
				h.hook = func(w http.ResponseWriter, req *http.Request) bool {
					list := strings.Contains(req.URL.Path, "/git/trees/")
					hit := map[string]bool{"list": list && req.URL.Query().Has("recursive"), "top": list && !req.URL.Query().Has("recursive"), "file": strings.Contains(req.URL.Path, "/git/blobs/")}[where]
					if hit {
						fail(w, f.status, f.message)
					}
					return hit
				}
				got, out := testerOutput(t, config)
				assert.Equal(t, f.keeps, slices.Equal(want, cluesOf(got["shop"])))
				assert.Equal(t, f.keeps, strings.Contains(out, "compose.yaml"), "in the file as well")
				h.hook = nil
				assert.Equal(t, want, cluesOf(discovered(t, config)["shop"]), "once it may be read again")
			})
		}
	}
}

// The four below were faults of this round, since mended.

func TestTesterFourthASecretWrittenAsAHostPassesInSmallLetters(t *testing.T) {
	r := rand.New(rand.NewSource(4)) //nolint:gosec // G404: test data that must be the same each time
	const signs = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	passed := 0
	for range 1000 {
		s := ""
		for range 20 {
			s += string(signs[r.Intn(len(signs))])
		}
		if strings.Contains(strings.Join(testerRead(t, "dbt profiles", "profiles.yml", "p: {outputs: {a: {type: postgres, host: "+s+"}}}"), "\n"), strings.ToLower(s)) {
			passed++
		}
	}
	assert.Less(t, passed, 10, "of 1,000 random tokens of 20 letters and digits")
}

// Either mark would do; it must be the same while nothing changes. TestFilesThatCannotBeReadChangeNothingElse asks for no mark once a repository refused.
func TestTesterFourthARefusingRepositoryIsMarkedUnreadInSomeRunsOnly(t *testing.T) {
	h, config := newTesterHub(t)
	for i := range 60 {
		h.add(fmt.Sprintf("r%d", i), map[string]string{"compose.yaml": testerCompose})
	}
	h.refuse = true
	for range 10 {
		discovered(t, config)
	}
	marks := map[bool]int{}
	for _, m := range discovered(t, config) {
		marks[m[cluesUnreadKey] == true]++
	}
	assert.Len(t, marks, 1, "all sixty refused before and refuse still: %v", marks)
}

func TestTesterFourthAnOldFileOutlivesTheSwitch(t *testing.T) {
	h, config := newTesterHub(t)
	h.add("closed", testerPrivate).meta = map[string]any{"private": true}
	config["include_private"], config["find_sources"] = true, true
	discovered(t, config)
	require.Len(t, cacheFiles(t), 1)
	// Switched off in the same save as another setting, after which the file has another name.
	config["find_sources"], config["topics"] = false, []string{"data"}
	old := time.Now().Add(-2 * clueCacheMaxAge)
	require.NoError(t, os.Chtimes(cacheFiles(t)[0], old, old))
	discovered(t, config)
	assert.Empty(t, cacheFiles(t))
}

func TestTesterFourthANoInAnotherSpellingIsNotHeard(t *testing.T) {
	h, config := newTesterHub(t)
	h.add("open", map[string]string{"compose.yaml": testerCompose})
	delete(config, "find_sources")
	config["FIND_SOURCES"] = false
	assert.Empty(t, cluesOf(discovered(t, config)["open"]))
}
