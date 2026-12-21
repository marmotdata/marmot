# stripe

The plugin's `api_base` points at a WireMock (`stripe`) in front of `stripe-mock`, Stripe's official API mock. stripe-mock
is stateless and answers every endpoint from the fixtures bundled with v0.208.0, one object per list, so the expectations
use its fixture values (product `prod_QXg1hqf4jFNsqG`, price
`price_1PgafmB7WZ01zgkW6dKueIc5`, webhook endpoint `we_1Pgc6yB7WZ01zgkWzAudq4eU`, meter `meter_123`). It reflects the
`active` value a product update sends but always reads a product back as active.

Every mapping matches `Authorization: Bearer rk_test_e2e`.

| Mapping | What it answers |
|---|---|
| `fixture/mappings/proxy.json` | everything under `/v1/`, passed to stripe-mock (lowest priority) |
| `fixture/mappings/account.json` | `GET /v1/account`: stripe-mock's account fixture with a fixed ID `acct_1E2eKelpOutfit` and a business name, since stripe-mock makes up a new account ID on every request; its email, support phone and bank account must not reach the catalog |
| `fixture/mappings/products-page-*.json` | `GET /v1/products?limit=100`: the T-shirt with `has_more`, then after it an archived `Legacy plan` with metadata, a tax code, unit label, statement descriptor and URL |
| `fixture/remove/meters-empty.json` | `GET /v1/billing/meters` with no meters, for the removal step |
| `fixture/break/products-renamed.json` | the first products page with the T-shirt renamed |

Source: the product list and object shapes follow `components.schemas.product` and the list envelope in Stripe's
published OpenAPI description, https://github.com/stripe/openapi (`openapi/spec3.json`, release v2608), the same
description stripe-mock serves. Check it when updating the fake.
