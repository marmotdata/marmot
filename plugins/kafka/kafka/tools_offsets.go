package kafka

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
)

// nowMilli is the clock reset_consumer_group_offsets checks a timestamp against; tests replace it.
var nowMilli = func() int64 { return time.Now().UnixMilli() }

// partitionMove is one partition's committed offset before a reset and the offset it moves to.
type partitionMove struct {
	Partition int32 `json:"partition"`
	// Committed is -1 when the group has no offset on the partition.
	Committed int64 `json:"committed"`
	Target    int64 `json:"target"`
}

func (s *session) planReset(ctx context.Context, req pluginsdk.ToolRequest, now int64) (*toolPlan, error) {
	group, topic, to := req.StringParam("group"), req.StringParam("topic"), req.StringParam("to")
	tools := s.config.Tools
	if !tools.AllowOffsetResets {
		return nil, outOfScope("offset resets are not allowed; set tools.allow_offset_resets")
	}
	if !matches(tools.ConsumerGroups, group) {
		return nil, outOfScope("tools.consumer_groups does not let tools reset Kafka consumer group %s", group)
	}
	ts, hasTS := req.IntParam("timestamp_ms")
	switch {
	case to == resetTimestamp && !hasTS:
		return nil, refuse("give timestamp_ms to reset to a time")
	case to != resetTimestamp && hasTS:
		return nil, refuse("timestamp_ms is only for to: timestamp")
	case hasTS && ts > now:
		return nil, refuse("%d is in the future; offsets can only be reset to a time that has passed", ts)
	}

	described, err := s.admin.DescribeGroups(ctx, group)
	if err != nil {
		return nil, fmt.Errorf("describing consumer group %s: %w", group, err)
	}
	g, ok := described[group]
	if !ok || g.State == groupStateDead || errors.Is(g.Err, kerr.GroupIDNotFound) {
		return nil, notFound("Kafka has no consumer group %s", group)
	}
	if g.Err != nil {
		return nil, fmt.Errorf("describing consumer group %s: %w", group, g.Err)
	}
	if g.State != groupStateEmpty {
		return nil, refuse("consumer group %s is active (state %s, %d members); stop its consumers before resetting its offsets", group, g.State, len(g.Members))
	}
	partitions, _, err := s.partitionCount(ctx, topic)
	if err != nil {
		return nil, err
	}

	fetched, err := s.admin.FetchOffsetsForTopics(ctx, group, topic)
	if err != nil {
		return nil, fmt.Errorf("reading the offsets of consumer group %s: %w", group, err)
	}
	if err := fetched.Error(); err != nil {
		return nil, fmt.Errorf("reading the offsets of consumer group %s: %w", group, err)
	}
	var targets kadm.ListedOffsets
	switch to {
	case resetEarliest:
		targets, err = s.admin.ListStartOffsets(ctx, topic)
	case resetLatest:
		targets, err = s.admin.ListEndOffsets(ctx, topic)
	default:
		targets, err = s.admin.ListOffsetsAfterMilli(ctx, ts, topic)
	}
	if err != nil {
		return nil, fmt.Errorf("listing the offsets of topic %s: %w", topic, err)
	}
	if err := targets.Error(); err != nil {
		return nil, fmt.Errorf("listing the offsets of topic %s: %w", topic, err)
	}

	moves := make([]partitionMove, 0, partitions)
	committed := map[int32]int64{}
	var redelivered, skipped int64
	for p := int32(0); p < int32(partitions); p++ { //nolint:gosec // G115: a partition count comes from Kafka as an int32
		m := partitionMove{Partition: p, Committed: -1, Target: -1}
		if o, ok := fetched.Lookup(topic, p); ok && o.Err == nil && o.At >= 0 {
			m.Committed = o.At
		}
		lo, ok := targets.Lookup(topic, p)
		if !ok || lo.Err != nil || lo.Offset < 0 {
			return nil, fmt.Errorf("topic %s reported no offset for partition %d", topic, p)
		}
		m.Target = lo.Offset
		if m.Committed >= 0 {
			committed[p] = m.Committed
			if m.Target < m.Committed {
				redelivered += m.Committed - m.Target
			} else {
				skipped += m.Target - m.Committed
			}
		}
		moves = append(moves, m)
	}
	sort.Slice(moves, func(i, j int) bool { return moves[i].Partition < moves[j].Partition })

	where := map[string]string{resetEarliest: "the earliest message", resetLatest: "the latest offset"}[to]
	if to == resetTimestamp {
		where = "the first message at or after " + time.UnixMilli(ts).UTC().Format(time.RFC3339)
	}
	summary := fmt.Sprintf("Move the offsets of Kafka consumer group %s on topic %s to %s", group, topic, where)
	var warnings []string
	if redelivered > 0 {
		warnings = append(warnings, fmt.Sprintf("the group reads %d messages again", redelivered))
	}
	if skipped > 0 {
		warnings = append(warnings, fmt.Sprintf("the group skips %d messages it has not read", skipped))
	}
	if len(committed) < partitions {
		warnings = append(warnings, fmt.Sprintf("the group has no committed offset on %d of the topic's %d partitions; the reset gives it one", partitions-len(committed), partitions))
	}
	warnings = append(warnings, "offsets reset cannot be undone by Marmot; the plan's before values are the offsets to restore by hand")
	shown := moves
	if len(shown) > maxPlanPartitions {
		shown = shown[:maxPlanPartitions]
		warnings = append(warnings, fmt.Sprintf("only the first %d of %d partitions are shown", maxPlanPartitions, len(moves)))
	}
	before, after := make([]map[string]any, 0, len(shown)), make([]map[string]any, 0, len(shown))
	for _, m := range shown {
		b := map[string]any{"partition": m.Partition}
		if m.Committed >= 0 {
			b["committed"] = m.Committed
		}
		before = append(before, b)
		after = append(after, map[string]any{"partition": m.Partition, "committed": m.Target})
	}
	target := "group/" + group
	// Target offsets move with every message produced, so they are shown but not bound; the plan binds the group's state, its offsets and the partition count.
	pre := precondition(map[string]any{"tool": toolResetOffsets, "group": group, "topic": topic, "state": g.State, "partitions": partitions, "committed": committed, "to": to, "timestamp_ms": ts})
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindGroup, Summary: summary,
			Before: raw(map[string]any{"topic": topic, "offsets": before}), After: raw(map[string]any{"topic": topic, "offsets": after}),
			Precondition: pre, Warnings: warnings,
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			var offsets kadm.Offsets
			for _, m := range moves {
				offsets.Add(kadm.Offset{Topic: topic, Partition: m.Partition, At: m.Target, LeaderEpoch: -1})
			}
			resps, err := s.admin.CommitOffsets(ctx, group, offsets)
			if err == nil {
				err = resps.Error()
			}
			if err != nil {
				return nil, fmt.Errorf("committing the offsets of consumer group %s: %w", group, err)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindGroup, Summary: summary,
				Before: raw(map[string]any{"topic": topic, "offsets": before}), After: raw(map[string]any{"topic": topic, "offsets": after}),
				Warnings: warnings,
			}, nil
		},
	}, nil
}
