package dataform

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// lineageClient is the Data Lineage API for one project and location.
type lineageClient struct {
	*client
	project  string
	location string
}

func (l *lineageClient) parent() string {
	return "projects/" + l.project + "/locations/" + l.location
}

type entityReference struct {
	FullyQualifiedName string `json:"fullyQualifiedName"`
}

type lineageLink struct {
	Name   string          `json:"name"`
	Source entityReference `json:"source"`
	Target entityReference `json:"target"`
}

type lineageProcess struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
	Origin      *struct {
		SourceType string `json:"sourceType"`
		Name       string `json:"name"`
	} `json:"origin"`
}

// searchLinks returns the links into (upstream) or out of an entity, page by page, until budget links have been read.
func (l *lineageClient) searchLinks(ctx context.Context, fqn string, upstream bool, budget int, add func(lineageLink)) (int, error) {
	read := 0
	token := ""
	for {
		body := map[string]any{"pageSize": pageSize}
		if upstream {
			body["target"] = entityReference{FullyQualifiedName: fqn}
		} else {
			body["source"] = entityReference{FullyQualifiedName: fqn}
		}
		if token != "" {
			body["pageToken"] = token
		}
		var out struct {
			Links         []lineageLink `json:"links"`
			NextPageToken string        `json:"nextPageToken"`
		}
		if err := l.do(ctx, http.MethodPost, l.parent()+":searchLinks", nil, body, &out); err != nil {
			return read, err
		}
		for _, link := range out.Links {
			if read >= budget {
				return read, nil
			}
			add(link)
			read++
		}
		if out.NextPageToken == "" || read >= budget {
			return read, nil
		}
		token = out.NextPageToken
	}
}

// maxLinksPerProcessSearch is the most links batchSearchLinkProcesses takes in one request.
const maxLinksPerProcessSearch = 100

// linkProcesses returns the processes that created each link.
func (l *lineageClient) linkProcesses(ctx context.Context, links []string) (map[string][]string, error) {
	out := map[string][]string{}
	for start := 0; start < len(links); start += maxLinksPerProcessSearch {
		batch := links[start:min(start+maxLinksPerProcessSearch, len(links))]
		token := ""
		for {
			body := map[string]any{"links": batch, "pageSize": pageSize}
			if token != "" {
				body["pageToken"] = token
			}
			var resp struct {
				ProcessLinks []struct {
					Process string `json:"process"`
					Links   []struct {
						Link string `json:"link"`
					} `json:"links"`
				} `json:"processLinks"`
				NextPageToken string `json:"nextPageToken"`
			}
			if err := l.do(ctx, http.MethodPost, l.parent()+":batchSearchLinkProcesses", nil, body, &resp); err != nil {
				return nil, err
			}
			for _, pl := range resp.ProcessLinks {
				for _, link := range pl.Links {
					out[link.Link] = append(out[link.Link], pl.Process)
				}
			}
			if resp.NextPageToken == "" {
				break
			}
			token = resp.NextPageToken
		}
	}
	return out, nil
}

func (l *lineageClient) getProcess(ctx context.Context, name string) (*lineageProcess, error) {
	var out lineageProcess
	if err := l.do(ctx, http.MethodGet, name, nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// discoverDataLineage adds the links Data Lineage recorded into and out of every table this run catalogued, and into every table Dataform declares, as table to table edges run by the process that made them. It reads at most max_lineage_links links.
func (d *discovery) discoverDataLineage(ctx context.Context, lc *lineageClient) error {
	var entities []string
	for fqn := range d.tables {
		entities = append(entities, fqn)
	}
	sort.Strings(entities)
	var declared []string
	for fqn := range d.declared {
		if _, built := d.tables[fqn]; !built {
			declared = append(declared, fqn)
		}
	}
	sort.Strings(declared)

	type search struct {
		fqn      string
		upstream bool
	}
	var searches []search
	for _, fqn := range entities {
		searches = append(searches, search{fqn, true}, search{fqn, false})
	}
	for _, fqn := range declared {
		searches = append(searches, search{fqn, true})
	}

	budget := d.config.MaxLineageLinks
	seen := map[string]bool{}
	var links []lineageLink
	for _, s := range searches {
		if budget <= 0 {
			log.Warn().Int("max_lineage_links", d.config.MaxLineageLinks).Msg("Stopped reading Data Lineage links at max_lineage_links; raise it to read them all")
			break
		}
		read, err := lc.searchLinks(ctx, s.fqn, s.upstream, budget, func(link lineageLink) {
			if !seen[link.Name] {
				seen[link.Name] = true
				links = append(links, link)
			}
		})
		if err != nil {
			return fmt.Errorf("searching Data Lineage links of %s in %s: %w", s.fqn, lc.parent(), err)
		}
		budget -= read
	}
	if len(links) == 0 {
		return nil
	}

	names := make([]string, 0, len(links))
	for _, link := range links {
		names = append(names, link.Name)
	}
	processesOf, err := lc.linkProcesses(ctx, names)
	if err != nil {
		return fmt.Errorf("reading the processes of Data Lineage links in %s: %w", lc.parent(), err)
	}

	processMRNs := map[string]string{}
	jobOf := func(link string) (string, error) {
		procs := processesOf[link]
		if len(procs) == 0 {
			return "", nil
		}
		sort.Strings(procs)
		name := procs[0]
		if m, ok := processMRNs[name]; ok {
			return m, nil
		}
		p, err := lc.getProcess(ctx, name)
		if err != nil {
			return "", fmt.Errorf("reading Data Lineage process %s: %w", name, err)
		}
		m := d.addProcess(p)
		processMRNs[name] = m
		return m, nil
	}

	for _, link := range links {
		src, ok := d.lineageMRN(link.Source.FullyQualifiedName)
		if !ok {
			continue
		}
		dst, ok := d.lineageMRN(link.Target.FullyQualifiedName)
		if !ok {
			continue
		}
		job, err := jobOf(link.Name)
		if err != nil {
			return err
		}
		d.link(src, dst, "DEPENDS_ON", job)
	}
	return nil
}

// lineageMRN names a BigQuery table from Data Lineage. Entities outside BigQuery, such as Cloud Storage files, are left out.
func (d *discovery) lineageMRN(fqn string) (string, bool) {
	if ref, ok := d.tables[fqn]; ok {
		return ref.mrn, true
	}
	project, dataset, table, ok := parseBigQueryFQN(fqn)
	if !ok {
		return "", false
	}
	return bigQueryTableMRN(bigQueryTableType, d.config.BigQueryZone, project, dataset, table), true
}

// addProcess catalogues a Data Lineage process as the job of the edges it made.
func (d *discovery) addProcess(p *lineageProcess) string {
	// projects/<project>/locations/<location>/processes/<id>
	project, location := d.config.ProjectID, d.config.LineageLocation
	if parts := strings.Split(p.Name, "/"); len(parts) == 6 && parts[0] == "projects" && parts[2] == "locations" && parts[4] == "processes" {
		project, location = parts[1], parts[3]
	}
	id := lastSegment(p.Name)
	mrnValue := d.config.AssetMRN(processType, lineageProvider, project, location, id)
	name := id
	if p.DisplayName != "" {
		name = p.DisplayName
	}
	m := map[string]any{"process_id": id, "project_id": project, "location": location}
	if p.Origin != nil {
		setString(m, "origin_source_type", p.Origin.SourceType)
		setString(m, "origin_name", p.Origin.Name)
	}
	d.addAsset(pluginsdk.Asset{MRN: &mrnValue, Name: &name, Type: processType, Providers: []string{lineageProvider}, Metadata: m})
	return mrnValue
}
