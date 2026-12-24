package sample

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/docs"
	"github.com/marmotdata/marmot/internal/core/glossary"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/team"
	"github.com/marmotdata/plugin-sdk/mrn"
)

const (
	pluginID = "postgresql"
	// madeBy is who the catalog says made the sample's things.
	madeBy = "Marmot"
	// runWait is how long the pipeline's one run may take, which includes the plugin's first start.
	runWait = 2 * time.Minute
)

// The kinds of thing a load makes by name.
const (
	kindTeam     = "team"
	kindTerm     = "term"
	kindAsset    = "asset"
	kindPipeline = "pipeline"
)

func (s *Sample) load(ctx context.Context, held pgx.Tx, r *record) error {
	c, err := readCatalog(*r.LoadedAt)
	if err != nil {
		return err
	}
	if s.Encryptor == nil {
		return errors.New("the sample's pipeline holds a password, so Marmot needs an encryption key")
	}
	if s.Plugins != nil {
		if err := s.Plugins.EnsureInstalled(ctx, pluginID, "pipeline", madeBy); err != nil {
			return fmt.Errorf("putting the PostgreSQL plugin in place: %w", err)
		}
	}
	password, err := s.Server.make(ctx, held, *r.LoadedAt)
	if err != nil {
		return fmt.Errorf("making the sample's database: %w", err)
	}
	if err := s.catalogue(ctx, r, password); err != nil {
		return err
	}
	l := loader{Sample: s, record: r, teams: map[string]string{}, terms: map[string]string{}, things: map[string]*asset.Asset{}}
	return l.describe(ctx, c)
}

// catalogue makes the pipeline that reads the sample's database, runs it once and waits for it.
func (s *Sample) catalogue(ctx context.Context, r *record, password string) error {
	config := map[string]any{
		"host": s.Server.Host, "port": s.Server.Port, "user": s.Server.reader(), "password": password, "ssl_mode": "disable", "query_database": s.Server.database(),
		"filter": map[string]any{"include": []string{"^" + s.Server.database() + "$", "^cinemas$", "^screens$", "^films$", "^members$", "^screenings$", "^bookings$", "^daily_takings$"}},
	}
	if err := runs.EncryptScheduleConfig(&runs.Schedule{PluginID: pluginID, Config: config}, s.Encryptor); err != nil {
		return err
	}
	about, manager := "An invented chain of cinemas to try Marmot on.", runs.ManagedBySample
	id, err := s.make(ctx, r, kindPipeline, Source, func() (string, error) {
		p, err := s.Pipelines.CreateScheduleWithDetails(ctx, Source, pluginID, config, "", true, true, false, nil, runs.ScheduleDetails{Description: &about, ManagedBy: &manager})
		if err != nil {
			return "", err
		}
		return p.ID, nil
	})
	if err != nil {
		return err
	}
	job, err := s.Pipelines.CreateJobRun(ctx, &id, "system")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, runWait)
	defer cancel()
	for {
		run, err := s.Pipelines.GetJobRun(ctx, job.ID)
		if err != nil {
			return err
		}
		switch run.Status {
		case runs.JobStatusSucceeded:
			ids, err := s.Assets.AssetIDsByWriter(ctx, "run:"+Source+"/*")
			if err != nil {
				return err
			}
			r.Assets = append(r.Assets, ids...)
			return s.write(ctx, r)
		case runs.JobStatusFailed, runs.JobStatusCancelled:
			why := ""
			if run.ErrorMessage != nil {
				why = *run.ErrorMessage
			}
			return fmt.Errorf("the sample's pipeline %s: %s", run.Status, why)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the sample's pipeline is still %s: %w", run.Status, ctx.Err())
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// make writes down that a thing is about to be made, makes it and writes down its id.
func (s *Sample) make(ctx context.Context, r *record, kind, name string, create func() (string, error)) (string, error) {
	r.Making = &making{Kind: kind, Name: name}
	if err := s.DB.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&r.Making.Since); err != nil {
		return "", err
	}
	if err := s.write(ctx, r); err != nil {
		return "", err
	}
	id, err := create()
	if err != nil {
		// What has the name is someone else's.
		if errors.Is(err, team.ErrTeamNameExists) || errors.Is(err, glossary.ErrTermExists) || errors.Is(err, glossary.ErrConflict) || errors.Is(err, asset.ErrAlreadyExists) || errors.Is(err, runs.ErrScheduleNameExists) {
			r.Making = nil
		}
		return "", fmt.Errorf("making the %s %s: %w", kind, name, err)
	}
	r.keep(kind, id)
	r.Making = nil
	return id, s.write(ctx, r)
}

func (r *record) keep(kind, id string) {
	switch kind {
	case kindTeam:
		r.Teams = append(r.Teams, id)
	case kindTerm:
		r.Terms = append(r.Terms, id)
	case kindAsset:
		r.Assets = append(r.Assets, id)
	case kindPipeline:
		r.Pipeline = id
	}
}

// loader looks up what the catalog file names.
type loader struct {
	*Sample
	record       *record
	teams, terms map[string]string
	things       map[string]*asset.Asset
}

func ids(names []string, among map[string]string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = among[n]
	}
	return out
}

func (l *loader) describe(ctx context.Context, c *catalog) error {
	for _, t := range c.Teams {
		id, err := l.make(ctx, l.record, kindTeam, t.Name, func() (string, error) {
			made, err := l.Teams.CreateTeam(ctx, t.Name, t.Description, nil)
			if err != nil {
				return "", err
			}
			return made.ID, nil
		})
		if err != nil {
			return err
		}
		l.teams[t.Name] = id
	}
	for _, t := range c.Terms {
		id, err := l.make(ctx, l.record, kindTerm, t.Name, func() (string, error) {
			made, err := l.Glossary.Create(ctx, glossary.CreateTermInput{Name: t.Name, Definition: t.Definition, Owners: []glossary.OwnerInput{{ID: l.teams[t.Owner], Type: "team"}}})
			if err != nil {
				return "", err
			}
			return made.ID, nil
		})
		if err != nil {
			return err
		}
		l.terms[t.Name] = id
	}

	found, err := l.Assets.GetByIDs(ctx, l.record.Assets)
	if err != nil {
		return err
	}
	for _, a := range found {
		if a.Name != nil && (a.Type == "Table" || a.Type == "View") {
			l.things[*a.Name] = a
		}
	}
	for _, t := range c.Tables {
		a := l.things[t.Name]
		if a == nil {
			return fmt.Errorf("the pipeline did not find the table %s", t.Name)
		}
		if err := l.own(ctx, a, t.Owners); err != nil {
			return err
		}
		// What the table's own comment says is better than what the plugin makes up.
		if about, _ := a.Metadata["comment"].(string); about != "" {
			if _, err := l.Assets.Contribute(ctx, a.ID, "marmot", asset.RoleManual, asset.ContributionFields{Description: &about}, false); err != nil {
				return err
			}
		}
		for _, tag := range t.Tags {
			if _, err := l.Assets.AddTag(ctx, a.ID, tag); err != nil {
				return err
			}
		}
		if len(t.Terms) > 0 {
			if err := l.Assets.AddTerms(ctx, a.ID, ids(t.Terms, l.terms), "manual", ""); err != nil {
				return err
			}
		}
		for _, col := range t.Columns {
			terms := ids(col.Terms, l.terms)
			if err := l.Details.SetFieldAnnotation(ctx, a.ID, assetdetail.FieldAnnotationInput{Schema: "columns", Path: col.Name, PII: &col.PII, TermIDs: &terms}, madeBy); err != nil {
				return err
			}
		}
	}
	for _, o := range c.Others {
		a, err := l.asset(ctx, o.Type, o.Provider, o.Name, o.Description)
		if err != nil {
			return err
		}
		if err := l.own(ctx, a, o.Owners); err != nil {
			return err
		}
	}
	for _, o := range c.Others {
		for _, from := range o.Reads {
			if err := l.feeds(ctx, from, o.Name); err != nil {
				return err
			}
		}
		for _, to := range o.Feeds {
			if err := l.feeds(ctx, o.Name, to); err != nil {
				return err
			}
		}
	}
	for _, k := range c.Knowledge {
		if err := l.know(ctx, k.Kind, k.Name, k.Description, k.Text, k.Fields, k.About, k.Owners); err != nil {
			return fmt.Errorf("%s: %w", k.Name, err)
		}
	}
	return nil
}

func (l *loader) asset(ctx context.Context, kind, provider, name, description string) (*asset.Asset, error) {
	at := mrn.Asset(kind, provider, name).String()
	var made *asset.Asset
	_, err := l.make(ctx, l.record, kindAsset, at, func() (string, error) {
		var err error
		made, err = l.Assets.Create(ctx, asset.CreateInput{Name: &name, MRN: &at, Type: kind, Providers: []string{provider}, Description: &description, CreatedBy: madeBy})
		if err != nil {
			return "", err
		}
		return made.ID, nil
	})
	l.things[name] = made
	return made, err
}

func (l *loader) own(ctx context.Context, a *asset.Asset, teams []string) error {
	for _, id := range ids(teams, l.teams) {
		if err := l.Teams.AddAssetOwner(ctx, a.ID, "team", id); err != nil {
			return err
		}
	}
	return nil
}

func (l *loader) feeds(ctx context.Context, from, to string) error {
	_, err := l.Lineage.CreateDirectLineage(ctx, *l.things[from].MRN, *l.things[to].MRN, "DIRECT", "")
	return err
}

func (l *loader) know(ctx context.Context, kindID, name, description, text string, fields map[string]any, about, owners []string) error {
	kind, ok := knowledge.KindByID(kindID)
	if !ok {
		return errors.New("there is no such kind of knowledge")
	}
	a, err := l.asset(ctx, kind.Type, knowledge.Provider, name, description)
	if err != nil {
		return err
	}
	if err := l.own(ctx, a, owners); err != nil {
		return err
	}
	links := make([]knowledge.LinkInput, len(about))
	for i, n := range about {
		links[i] = knowledge.LinkInput{TargetID: l.things[n].ID}
	}
	if _, err := l.Knowledge.Save(ctx, a.ID, knowledge.SaveInput{Status: kind.DefaultStatus, Fields: fields, Links: &links}, madeBy); err != nil {
		return err
	}
	text = strings.TrimSpace(text)
	_, err = l.Docs.CreatePage(ctx, docs.EntityTypeAsset, *a.MRN, docs.CreatePageInput{Title: name, Content: &text}, nil)
	return err
}
