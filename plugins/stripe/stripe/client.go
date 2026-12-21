package stripe

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	stripego "github.com/stripe/stripe-go/v87"
)

// listPageSize is the most items Stripe returns per page of a list.
const listPageSize = 100

// client reads and changes one Stripe account through the official SDK.
type client struct {
	sc *stripego.Client
}

// newClient builds an SDK client that sends every request through httpClient to apiBase, or to Stripe's API when apiBase is empty. The SDK's own logging is off, since the plugin's stdout and stderr belong to its host, and so is its telemetry.
func newClient(httpClient *http.Client, apiBase, key string) *client {
	cfg := &stripego.BackendConfig{
		HTTPClient:    httpClient,
		LeveledLogger: &stripego.LeveledLogger{Level: stripego.LevelNull},
	}
	if apiBase != "" {
		cfg.URL = stripego.String(apiBase)
	}
	backends := &stripego.Backends{
		API:     stripego.GetBackendWithConfig(stripego.APIBackend, cfg),
		Connect: stripego.GetBackendWithConfig(stripego.ConnectBackend, cfg),
		Uploads: stripego.GetBackendWithConfig(stripego.UploadsBackend, cfg),
		// Meter events are never sent; the backend is set so the SDK has no default to fall back to.
		MeterEvents: stripego.GetBackendWithConfig(stripego.MeterEventsBackend, cfg),
	}
	return &client{sc: stripego.NewClient(key, stripego.WithBackends(backends))}
}

func listParams() stripego.ListParams {
	return stripego.ListParams{Limit: stripego.Int64(listPageSize)}
}

// collect drains a list, following has_more and starting_after.
func collect[T any](ctx context.Context, list *stripego.V1List[T]) ([]T, error) {
	var out []T
	for item, err := range list.All(ctx) {
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

func (c *client) account(ctx context.Context) (*stripego.Account, error) {
	return c.sc.V1Accounts.Retrieve(ctx, &stripego.AccountRetrieveParams{})
}

func (c *client) products(ctx context.Context, includeArchived bool) ([]*stripego.Product, error) {
	p := &stripego.ProductListParams{ListParams: listParams()}
	if !includeArchived {
		p.Active = stripego.Bool(true)
	}
	return collect(ctx, c.sc.V1Products.List(ctx, p))
}

func (c *client) prices(ctx context.Context) ([]*stripego.Price, error) {
	return collect(ctx, c.sc.V1Prices.List(ctx, &stripego.PriceListParams{ListParams: listParams()}))
}

func (c *client) webhookEndpoints(ctx context.Context) ([]*stripego.WebhookEndpoint, error) {
	return collect(ctx, c.sc.V1WebhookEndpoints.List(ctx, &stripego.WebhookEndpointListParams{ListParams: listParams()}))
}

func (c *client) meters(ctx context.Context) ([]*stripego.BillingMeter, error) {
	return collect(ctx, c.sc.V1BillingMeters.List(ctx, &stripego.BillingMeterListParams{ListParams: listParams()}))
}

func (c *client) product(ctx context.Context, id string) (*stripego.Product, error) {
	return c.sc.V1Products.Retrieve(ctx, id, &stripego.ProductRetrieveParams{})
}

// setProductActive archives or restores a product. The idempotency key makes a retried request change it once.
func (c *client) setProductActive(ctx context.Context, id string, active bool, idempotencyKey string) (*stripego.Product, error) {
	p := &stripego.ProductUpdateParams{Active: stripego.Bool(active)}
	p.SetIdempotencyKey(idempotencyKey)
	return c.sc.V1Products.Update(ctx, id, p)
}

func (c *client) balance(ctx context.Context) (*stripego.Balance, error) {
	return c.sc.V1Balance.Retrieve(ctx, &stripego.BalanceRetrieveParams{})
}

// describe turns a Stripe API error into a short message with its status, code and Stripe's own text, without the request details the SDK's error carries.
func describe(err error) error {
	var se *stripego.Error
	if !errors.As(err, &se) || se.HTTPStatusCode == 0 {
		return err
	}
	msg := fmt.Sprintf("Stripe answered %d", se.HTTPStatusCode)
	if se.Code != "" {
		msg += " (" + string(se.Code) + ")"
	}
	if se.Msg != "" {
		msg += ": " + se.Msg
	}
	if se.HTTPStatusCode == http.StatusForbidden || se.HTTPStatusCode == http.StatusUnauthorized {
		msg += "; check the restricted key's permissions"
	}
	return &apiError{status: se.HTTPStatusCode, msg: msg}
}

// apiError is a Stripe error answer, reduced to what a person needs to act on it.
type apiError struct {
	status int
	msg    string
}

func (e *apiError) Error() string { return e.msg }

// stripeAmount is one currency's total in a balance.
type stripeAmount = stripego.BalanceAmount
