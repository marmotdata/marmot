package kafka

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/twmb/franz-go/pkg/sr"
)

// subjectLevel reads a subject's own compatibility level, or "" when it has none and the global level applies.
func (s *session) subjectLevel(ctx context.Context, subject string) (string, error) {
	res := s.schemaRegistry.Compatibility(ctx, subject)[0]
	var re *sr.ResponseError
	if errors.As(res.Err, &re) && re.StatusCode == http.StatusNotFound {
		return "", nil
	}
	if res.Err != nil {
		return "", fmt.Errorf("reading the compatibility level of subject %s: %w", subject, res.Err)
	}
	return res.Level.String(), nil
}

func (s *session) globalLevel(ctx context.Context) (string, error) {
	res := s.schemaRegistry.Compatibility(ctx)[0]
	if res.Err != nil {
		return "", fmt.Errorf("reading the registry's global compatibility level: %w", res.Err)
	}
	return res.Level.String(), nil
}

// subjectVersions reads a subject's versions, or that it does not exist.
func (s *session) subjectVersions(ctx context.Context, subject string) ([]int, error) {
	versions, err := s.schemaRegistry.SubjectVersions(ctx, subject)
	var re *sr.ResponseError
	if errors.As(err, &re) && re.StatusCode == http.StatusNotFound {
		return nil, notFound("the Schema Registry has no subject %s", subject)
	}
	if err != nil {
		return nil, fmt.Errorf("listing the versions of subject %s: %w", subject, err)
	}
	return versions, nil
}

func (s *session) readSubjectCompat(ctx context.Context, subject string) (*pluginsdk.ToolResult, error) {
	versions, err := s.subjectVersions(ctx, subject)
	if err != nil {
		return nil, err
	}
	own, err := s.subjectLevel(ctx, subject)
	if err != nil {
		return nil, err
	}
	global, err := s.globalLevel(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"subject": subject, "global_level": global, "versions": len(versions), "compatibility": global, "source": "global"}
	if own != "" {
		out["subject_level"] = own
		out["compatibility"] = own
		out["source"] = "subject"
	}
	if len(versions) > 0 {
		out["latest_version"] = versions[len(versions)-1]
	}
	data, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("encoding output: %w", err)
	}
	return &pluginsdk.ToolResult{
		Target: "subject/" + subject, TargetKind: kindSubject,
		Summary: fmt.Sprintf("Compatibility level of Schema Registry subject %s: %s", subject, out["compatibility"]),
		Output:  data,
		// Subject names are chosen by producers.
		Untrusted: true,
	}, nil
}

func (s *session) planSubjectCompat(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	subject := req.StringParam("subject")
	if !matches(s.config.Tools.Subjects, subject) {
		return nil, outOfScope("tools.subjects does not let tools change Schema Registry subject %s", subject)
	}
	level := req.StringParam("level")
	useGlobal := req.BoolParam("use_global_default")
	switch {
	case useGlobal && level != "":
		return nil, refuse("give either use_global_default or level, not both")
	case !useGlobal && level == "":
		return nil, refuse("give level, or use_global_default")
	}
	if _, err := s.subjectVersions(ctx, subject); err != nil {
		return nil, err
	}
	own, err := s.subjectLevel(ctx, subject)
	if err != nil {
		return nil, err
	}
	global, err := s.globalLevel(ctx)
	if err != nil {
		return nil, err
	}
	if useGlobal && own == "" {
		return nil, refuse("subject %s already uses the global compatibility level", subject)
	}
	if !useGlobal && own == level {
		return nil, refuse("subject %s already has compatibility level %s", subject, level)
	}

	describe := func(l string) map[string]any {
		if l == "" {
			return map[string]any{"compatibility": global, "source": "global"}
		}
		return map[string]any{"compatibility": l, "source": "subject"}
	}
	text := func(l string) string {
		if l == "" {
			return "the global level (" + global + ")"
		}
		return l
	}
	want := level
	if useGlobal {
		want = ""
	}
	var warnings []string
	if (want == "" && global == "NONE") || want == "NONE" {
		warnings = append(warnings, "with level NONE the registry accepts any new schema version, including ones existing consumers cannot read")
	}
	undo := map[string]any{"subject": subject}
	if own == "" {
		undo["use_global_default"] = true
	} else {
		undo["level"] = own
	}
	summary := fmt.Sprintf("Set the compatibility level of Schema Registry subject %s to %s", subject, text(want))
	target := "subject/" + subject
	before, after := describe(own), describe(want)
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindSubject, Summary: summary,
			Before: raw(before), After: raw(after),
			Diff:         fmt.Sprintf("- compatibility: %s\n+ compatibility: %s\n", text(own), text(want)),
			Precondition: precondition(map[string]any{"tool": toolSetSubjectCompat, "subject": subject, "subject_level": own}),
			Warnings:     warnings,
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			var res sr.CompatibilityResult
			if want == "" {
				res = s.schemaRegistry.ResetCompatibility(ctx, subject)[0]
			} else {
				var l sr.CompatibilityLevel
				if err := l.UnmarshalText([]byte(want)); err != nil {
					return nil, err
				}
				res = s.schemaRegistry.SetCompatibility(ctx, sr.SetCompatibility{Level: l}, subject)[0]
			}
			if res.Err != nil {
				return nil, fmt.Errorf("setting the compatibility level of subject %s: %w", subject, res.Err)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindSubject, Summary: summary, Before: raw(before), After: raw(after), Warnings: warnings,
				Undo: &pluginsdk.ToolRequest{Tool: toolSetSubjectCompat, Params: undo},
			}, nil
		},
	}, nil
}
