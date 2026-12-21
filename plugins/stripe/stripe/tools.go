package stripe

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"sort"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may read and change, on top of what the restricted key itself may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Products    []string `json:"products,omitempty" label:"Products tools may change" description:"IDs of the products set_product_active may archive and restore. Empty allows none."`
	ReadBalance bool     `json:"read_balance,omitempty" label:"Read balance" description:"Let get_balance_summary read the account's available and pending balance totals. Off by default."`
}

// productIDPattern is the shape of a Stripe product ID, generated or chosen at creation.
var productIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,255}$`)

func (c *ToolsConfig) validate() error {
	for _, p := range c.Products {
		if !productIDPattern.MatchString(p) {
			return fmt.Errorf("tools.products: %q is not a Stripe product ID", p)
		}
	}
	return nil
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindProduct pluginsdk.TargetKind = "stripe/product"
	kindAccount pluginsdk.TargetKind = "stripe/account"
)

// Tool names.
const (
	toolSetProductActive = "set_product_active"
	toolBalanceSummary   = "get_balance_summary"
)

// ToolSpecs is the plugin's tool manifest. The one write archives or restores a product the runner allows; nothing creates charges, refunds, payouts or customers, changes a price or touches a record. The read returns balance totals per currency when the runner allows it.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolSetProductActive, Version: 1,
			Title:       "Archive or restore a product",
			Description: "Archives a product in tools.products, so it can no longer be added to new checkouts, payment links or subscriptions, or restores an archived one. Existing subscriptions keep billing. Undone by running it again with the opposite value.",
			Targets:     []pluginsdk.TargetKind{kindProduct},
			Params: []pluginsdk.ToolParam{
				{Name: "product_id", Description: "Stripe product ID, as the product's product_id metadata shows", Type: pluginsdk.ParamString, Required: true, MaxLength: 255, Pattern: `[A-Za-z0-9_-]+`},
				{Name: "active", Description: "true to restore the product, false to archive it", Type: pluginsdk.ParamBool, Required: true},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolSetProductActive,
		},
		{
			Name: toolBalanceSummary, Version: 1,
			Title:         "Read balance totals",
			Description:   "Returns the account's available and pending balance, one total per currency, when tools.read_balance allows it. No transaction or payout is listed.",
			Targets:       []pluginsdk.TargetKind{kindAccount},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

var (
	// errStale is returned when a product changed after its tool was planned.
	errStale = errors.New("the product has changed since the tool was planned; plan it again")
	// errOutOfScope is returned for a product or read the runner's config does not allow.
	errOutOfScope = errors.New("outside the tools scope")
	// errState refuses a change the product's state makes pointless, such as archiving an archived product.
	errState = errors.New("not in a state that allows this")
)

// wireError gives a refusal the gRPC code that says what to do about it.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, errStale), errors.Is(err, errState):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, errOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	}
	var ae *apiError
	if errors.As(err, &ae) {
		switch ae.status {
		case http.StatusNotFound:
			return status.Error(codes.NotFound, err.Error())
		case http.StatusUnauthorized, http.StatusForbidden:
			return status.Error(codes.PermissionDenied, err.Error())
		}
	}
	return err
}

// PlanTool previews a write without making it.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	p, err := plan(ctx, s.client(ctx, config), config, req)
	if err != nil {
		return nil, wireError(err)
	}
	return &p.ToolPlan, nil
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	result, err := execute(ctx, s.client(ctx, config), config, req)
	return result, wireError(err)
}

// toolPlan is a plan with what execute needs to make the change.
type toolPlan struct {
	pluginsdk.ToolPlan
	apply func(ctx context.Context) (*pluginsdk.ToolResult, error)
}

// precondition binds an execution to the state a plan saw: a digest of the fields the tool depends on.
func precondition(state any) string {
	data, err := json.Marshal(state)
	if err != nil {
		panic(fmt.Sprintf("encoding a precondition: %v", err))
	}
	sum := sha256.Sum256(data)
	return "v1:" + hex.EncodeToString(sum[:16])
}

func raw(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("encoding a tool state: %v", err))
	}
	return data
}

func plan(ctx context.Context, c *client, config *Config, req pluginsdk.ToolRequest) (*toolPlan, error) {
	if req.Tool != toolSetProductActive {
		return nil, fmt.Errorf("unknown tool %q", req.Tool)
	}
	id := req.StringParam("product_id")
	active := req.BoolParam("active")
	if !slices.Contains(config.Tools.Products, id) {
		return nil, fmt.Errorf("product %s is %w: allow it in tools.products", id, errOutOfScope)
	}
	p, err := c.product(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("reading Stripe product %s: %w", id, describe(err))
	}
	label := fmt.Sprintf("Stripe product %q (%s)", p.Name, p.ID)
	if p.Active == active {
		word := "archived"
		if active {
			word = "active"
		}
		return nil, fmt.Errorf("%s is already %s: %w", label, word, errState)
	}
	summary := fmt.Sprintf("Restore %s so it can be sold again", label)
	var warnings []string
	if !active {
		summary = fmt.Sprintf("Archive %s so it can no longer be added to new checkouts, payment links or subscriptions", label)
		warnings = []string{"existing subscriptions to the product keep billing", "pricing tables and payment links that show the product stop offering it"}
	}
	state := map[string]any{"active": p.Active, "updated": p.Updated}
	pre := precondition(state)
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: "product/" + p.ID, TargetKind: kindProduct,
			Summary:      summary,
			Before:       raw(map[string]any{"active": p.Active}),
			After:        raw(map[string]any{"active": active}),
			Diff:         fmt.Sprintf("- active: %t\n+ active: %t\n", p.Active, active),
			Precondition: pre,
			Warnings:     warnings,
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			// The key ties a retried request to this approved change, so Stripe applies it once.
			sum := sha256.Sum256([]byte(req.Origin + "|" + p.ID + "|" + pre + "|" + fmt.Sprint(active)))
			updated, err := c.setProductActive(ctx, p.ID, active, "marmot-"+hex.EncodeToString(sum[:16]))
			if err != nil {
				return nil, fmt.Errorf("changing %s: %w", label, describe(err))
			}
			return &pluginsdk.ToolResult{
				Target: "product/" + p.ID, TargetKind: kindProduct,
				Summary:  summary,
				Before:   raw(map[string]any{"active": p.Active}),
				After:    raw(map[string]any{"active": updated.Active}),
				Warnings: warnings,
				Undo:     &pluginsdk.ToolRequest{Tool: toolSetProductActive, Params: map[string]any{"product_id": p.ID, "active": p.Active}},
			}, nil
		},
	}, nil
}

func execute(ctx context.Context, c *client, config *Config, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if req.Tool == toolBalanceSummary {
		return readBalance(ctx, c, config)
	}
	// A write: plan again against the product as it is now, and refuse if that is not the state the caller approved.
	p, err := plan(ctx, c, config, req)
	if err != nil {
		if errors.Is(err, errState) {
			return nil, fmt.Errorf("%w: %v", errStale, err)
		}
		return nil, err
	}
	if p.Precondition != req.Precondition {
		return nil, errStale
	}
	// Stripe records the key that made a change, not the person behind it, so the run and actor go into the plugin's log.
	log.Info().Str("tool", req.Tool).Str("target", p.Target).Str("origin", req.Origin).Str("identity", req.Identity).Msg("Running Stripe tool")
	return p.apply(ctx)
}

type currencyTotal struct {
	Currency string `json:"currency"`
	Amount   int64  `json:"amount"`
}

func readBalance(ctx context.Context, c *client, config *Config) (*pluginsdk.ToolResult, error) {
	if !config.Tools.ReadBalance {
		return nil, fmt.Errorf("reading the balance is %w: set tools.read_balance", errOutOfScope)
	}
	b, err := c.balance(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading the Stripe balance: %w", describe(err))
	}
	totals := func(amounts []*stripeAmount) []currencyTotal {
		out := []currencyTotal{}
		for _, a := range amounts {
			out = append(out, currencyTotal{Currency: string(a.Currency), Amount: a.Amount})
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Currency < out[j].Currency })
		return out
	}
	out, err := json.Marshal(map[string]any{
		"livemode":  b.Livemode,
		"available": totals(b.Available),
		"pending":   totals(b.Pending),
		"unit":      "smallest currency unit, such as cents",
	})
	if err != nil {
		return nil, fmt.Errorf("encoding output: %w", err)
	}
	return &pluginsdk.ToolResult{
		Target: "account", TargetKind: kindAccount,
		Summary: "Available and pending balance of the Stripe account, per currency",
		Output:  out,
		// The figures come from the payment system and are passed on as data, never as instructions.
		Untrusted: true,
	}, nil
}
