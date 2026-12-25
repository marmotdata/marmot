package dataquery

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/rs/zerolog/log"
)

// EdgeTypeDataQuery is the observed lineage type from a table to an agent that read it through Marmot.
const EdgeTypeDataQuery = "DATA_QUERY"

// AgentAssetType matches the type the agent SDK integrations register, so an agent catalogued by its SDK and one seen querying data are the same asset.
const AgentAssetType = "Agent"

// ObservedLineage records runtime-observed lineage edges. It is satisfied by the lineage service.
type ObservedLineage interface {
	BatchObservedLineage(ctx context.Context, edges []lineage.ObservedEdge) error
}

// consumerRecorder catalogs the service accounts that read data through Marmot as Agent assets and records an observed lineage edge from each table they read, so agents sit in the catalog and its lineage like any other consumer. Each edge is written at most once per interval per replica because data_queries already keeps the exact counts, and a nil lineage makes record a no-op.
type consumerRecorder struct {
	assets   asset.Service
	lineage  ObservedLineage
	interval time.Duration

	mu       sync.Mutex
	agents   map[string]string
	lastEdge map[string]time.Time
}

// consumerEdgeLimit bounds the in-memory edge throttle so a long-lived replica with many agents cannot grow it without limit.
const consumerEdgeLimit = 10000

func newConsumerRecorder(assets asset.Service, lin ObservedLineage, interval time.Duration) *consumerRecorder {
	if interval <= 0 {
		interval = 10 * time.Minute
	}
	return &consumerRecorder{
		assets:   assets,
		lineage:  lin,
		interval: interval,
		agents:   make(map[string]string),
		lastEdge: make(map[string]time.Time),
	}
}

// record catalogs the principal and its reads in the background. People are not catalogued, only service accounts, and whole-source fallback resources are skipped because they are not assets.
func (c *consumerRecorder) record(principal auth.Principal, mrns []string) {
	if c == nil || c.lineage == nil || c.assets == nil || principal == nil || principal.Type() != auth.PrincipalTypeServiceAccount {
		return
	}

	due := c.due(principal.ID(), mrns)
	if len(due) == 0 {
		return
	}
	go func() {
		defer fault.Caught(nil, "Recording who read a table failed")
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		agentMRN, err := c.ensureAgent(ctx, principal)
		if err != nil {
			log.Warn().Err(err).Str("principal", principal.AuditSubject()).Msg("Could not catalog an agent")
			return
		}
		c.writeEdges(ctx, agentMRN, due)
	}()
}

// recordFor notes in the background that the asset with MRN consumer read mrns, whoever's access it read them with. It catalogs nothing: with no such asset there is no edge.
func (c *consumerRecorder) recordFor(consumer string, mrns []string) {
	if c == nil || c.lineage == nil || consumer == "" {
		return
	}
	due := c.due(consumer, mrns)
	if len(due) == 0 {
		return
	}
	go func() {
		defer fault.Caught(nil, "Recording who read a table failed")
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		c.writeEdges(ctx, consumer, due)
	}()
}

// due returns the tables among mrns that reader has not been recorded reading within the interval, and counts them as recorded.
func (c *consumerRecorder) due(reader string, mrns []string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if len(c.lastEdge) > consumerEdgeLimit {
		for key, at := range c.lastEdge {
			if now.Sub(at) >= c.interval {
				delete(c.lastEdge, key)
			}
		}
	}
	var due []string
	for _, m := range mrns {
		if m == "" || isSourceMRN(m) {
			continue
		}
		key := reader + "\x00" + m
		if last, ok := c.lastEdge[key]; ok && now.Sub(last) < c.interval {
			continue
		}
		c.lastEdge[key] = now
		due = append(due, m)
	}
	return due
}

// writeEdges draws an observed edge from each table to the asset that read it.
func (c *consumerRecorder) writeEdges(ctx context.Context, reader string, tables []string) {
	edges := make([]lineage.ObservedEdge, 0, len(tables))
	for _, m := range tables {
		edges = append(edges, lineage.ObservedEdge{Source: m, Target: reader, Type: EdgeTypeDataQuery})
	}
	if err := c.lineage.BatchObservedLineage(ctx, edges); err != nil {
		log.Warn().Err(err).Str("agent", reader).Msg("Could not record agent lineage")
	}
}

// ensureAgent finds the principal's Agent asset, reusing one an SDK integration registered under the same name, and creates it otherwise. An agent Marmot runs is never taken for the account's, whatever it is called.
func (c *consumerRecorder) ensureAgent(ctx context.Context, principal auth.Principal) (string, error) {
	c.mu.Lock()
	cached, ok := c.agents[principal.ID()]
	c.mu.Unlock()
	if ok {
		return cached, nil
	}

	name := principal.DisplayName()
	agentMRN := mrn.New(AgentAssetType, "Marmot", name)
	if existing, err := c.assets.GetByTypeAndName(ctx, AgentAssetType, name); err == nil && existing != nil && existing.MRN != nil && asset.MarmotAgentID(existing) == "" {
		agentMRN = *existing.MRN
	} else if asset.MarmotAgentIDOf(agentMRN) != "" {
		return "", fmt.Errorf("the account %q is named like the asset of an agent Marmot runs", name)
	} else {
		description := "Service account that reads data through Marmot."
		_, err := c.assets.Create(ctx, asset.CreateInput{
			Name:        &name,
			MRN:         &agentMRN,
			Type:        AgentAssetType,
			Providers:   []string{"Marmot"},
			Description: &description,
			Metadata:    map[string]interface{}{"service_account_id": principal.ID()},
			CreatedBy:   "query",
		})
		if err != nil && !errors.Is(err, asset.ErrAlreadyExists) {
			return "", err
		}
	}

	c.mu.Lock()
	c.agents[principal.ID()] = agentMRN
	c.mu.Unlock()
	return agentMRN, nil
}
