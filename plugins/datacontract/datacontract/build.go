package datacontract

import (
	"errors"
	"fmt"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/rs/zerolog/log"
)

// Providers and asset types of what the plugin itself catalogs.
const (
	contractProvider = "ODCS"
	productProvider  = "ODPS"
	contractType     = "DataContract"
	productType      = "DataProduct"
)

// Lineage edge types: a contract depends on each dataset it governs, an input port's contract feeds a product and a product produces its output ports' contracts.
const (
	edgeGoverns  = "DEPENDS_ON"
	edgeInput    = "FEEDS"
	edgeProduces = "PRODUCES"
)

// errNotADocument marks a file that is neither a data contract nor a data product, which is skipped without failing the run.
var errNotADocument = errors.New("not a data contract or data product")

// collector builds the run's assets and lineage from the documents read so far.
type collector struct {
	config  *Config
	assets  []pluginsdk.Asset
	lineage []pluginsdk.LineageEdge
	// owner is the file each asset MRN came from, so a second file describing the same contract, product or dataset fails with both names.
	owner map[string]string
	edges map[string]bool
	read  int
}

func newCollector(config *Config) *collector {
	return &collector{config: config, owner: map[string]string{}, edges: map[string]bool{}}
}

// pending is what one file adds, kept apart until the whole file is read so a file skipped under lenient adds nothing.
type pending struct {
	assets  []pluginsdk.Asset
	lineage []pluginsdk.LineageEdge
}

// addFile reads one file. A file that is not a contract or product returns errNotADocument; any other error names the file and, where it can, the line.
func (c *collector) addFile(f sourceFile) error {
	d, err := parseDocument(f.name, f.data)
	if err != nil {
		return err
	}
	kind, apiVersion := d.kindOf()
	if kind != kindContract && kind != kindProduct {
		if m, ok := d.value.(map[string]any); ok {
			if _, legacy := m["dataContractSpecification"]; legacy {
				log.Warn().Str("file", f.name).Msg("Skipping a datacontract.com specification file; convert it to the Open Data Contract Standard, for example with `datacontract export --format odcs`")
			}
		}
		return errNotADocument
	}
	if err := validate(d, kind, apiVersion); err != nil {
		return err
	}
	var p pending
	if kind == kindContract {
		var ct contract
		if err := d.decode(&ct); err != nil {
			return err
		}
		p, err = c.contract(f, d, &ct)
	} else {
		var pr product
		if err := d.decode(&pr); err != nil {
			return err
		}
		p, err = c.product(f, d, &pr)
	}
	if err != nil {
		return err
	}
	for _, a := range p.assets {
		c.owner[*a.MRN] = f.name
	}
	c.assets = append(c.assets, p.assets...)
	for _, e := range p.lineage {
		key := e.Type + " " + e.Source + " " + e.Target
		if !c.edges[key] {
			c.edges[key] = true
			c.lineage = append(c.lineage, e)
		}
	}
	c.read++
	return nil
}

// claim checks that no earlier file, and no earlier part of this one, described the asset at m.
func (c *collector) claim(d *document, pointer, m, what string, p *pending) error {
	if other, ok := c.owner[m]; ok {
		return d.errorf(pointer, "%s %s is also described in %s", what, m, other)
	}
	for _, a := range p.assets {
		if *a.MRN == m {
			return d.errorf(pointer, "%s %s is described twice in this file", what, m)
		}
	}
	return nil
}

func contractMRN(id string) string { return mrn.Asset(contractType, contractProvider, id).String() }

func (c *collector) contract(f sourceFile, d *document, ct *contract) (pending, error) {
	var p pending
	self := contractMRN(ct.ID)
	if err := c.claim(d, "/id", self, "data contract", &p); err != nil {
		return p, err
	}
	tm := parseTeam(ct.Team)
	desc := ct.Description
	if desc == nil {
		desc = &description{}
	}

	fields := ContractFields{
		ContractID:  ct.ID,
		Version:     ct.Version,
		Status:      ct.Status,
		APIVersion:  ct.APIVersion,
		Domain:      ct.Domain,
		Tenant:      ct.Tenant,
		DataProduct: ct.DataProduct,
		Team:        strings.TrimSpace(tm.Name),
		Owners:      tm.owners(),
		TeamMembers: tm.memberList(),
		SLA:         ct.sla(),
		Support:     supportList(ct.Support),
		Usage:       desc.Usage,
		Limitations: desc.Limitations,
		File:        f.name,
	}
	for _, s := range ct.Servers {
		fields.Servers = append(fields.Servers, serverLabel(s))
	}

	var datasets []pluginsdk.Asset
	seen := map[string]bool{}
	for i, obj := range ct.Schema {
		fields.QualityRules = append(fields.QualityRules, obj.rules()...)
		name := obj.objectName()
		if len(ct.Servers) == 0 {
			fields.UncatalogedDatasets = append(fields.UncatalogedDatasets, name+": the contract names no server")
			continue
		}
		for _, s := range ct.Servers {
			if !c.config.wantsEnvironment(s.Environment) {
				continue
			}
			t, ok, reason := resolve(s, name, obj.PhysicalType, c.config.ServerZones[s.Server])
			if !ok {
				fields.UncatalogedDatasets = append(fields.UncatalogedDatasets, fmt.Sprintf("%s on %s: %s", name, serverName(s), reason))
				continue
			}
			if seen[t.MRN] {
				continue
			}
			seen[t.MRN] = true
			fields.Datasets = append(fields.Datasets, datasetLabel(t, s))
			p.lineage = append(p.lineage, pluginsdk.LineageEdge{Source: self, Target: t.MRN, Type: edgeGoverns})
			if t.LineageOnly || !c.config.AttachToDatasets {
				continue
			}
			if err := c.claim(d, fmt.Sprintf("/schema/%d", i), t.MRN, "dataset", &p); err != nil {
				return p, err
			}
			datasets = append(datasets, c.dataset(f, ct, tm, obj, t, desc.Purpose))
		}
	}

	name := firstNonEmpty(ct.Name, ct.ID)
	a := pluginsdk.Asset{
		Name:          &name,
		MRN:           &self,
		Type:          contractType,
		Providers:     []string{contractProvider},
		Metadata:      toMetadata(fields),
		Tags:          mergeTags(ct.Tags),
		ExternalLinks: links(f, ct.AuthoritativeDefinitions),
	}
	if purpose := strings.TrimSpace(desc.Purpose); purpose != "" {
		a.Description = &purpose
	}
	p.assets = append(append(p.assets, a), datasets...)
	return p, nil
}

// dataset is what a contract says about one of its datasets, written onto the asset the dataset's own plugin catalogs.
func (c *collector) dataset(f sourceFile, ct *contract, tm team, obj schemaObject, t target, purpose string) pluginsdk.Asset {
	name := obj.objectName()
	m := t.MRN
	fields := DatasetFields{
		Owners:       tm.owners(),
		Domain:       ct.Domain,
		Contract:     ct.ID,
		Version:      ct.Version,
		Status:       ct.Status,
		SLA:          ct.sla(),
		QualityRules: obj.rules(),
		BusinessName: obj.BusinessName,
		Granularity:  obj.DataGranularityDescription,
		ContractFile: f.name,
	}
	a := pluginsdk.Asset{
		Name:      &name,
		MRN:       &m,
		Type:      t.Type,
		Providers: []string{t.Provider},
		Metadata:  toMetadata(fields),
		Tags:      mergeTags(ct.Tags, obj.Tags),
		// A contract describes a dataset another plugin owns, so it only adds to the asset that plugin catalogs and never creates a stand-in for one not yet cataloged.
		AttachOnly: true,
	}
	if d := firstNonEmpty(obj.Description, purpose); d != "" {
		a.Description = &d
	}
	if cols := obj.columns(); len(cols) > 0 {
		_ = pluginsdk.SetColumns(&a, cols)
	}
	if f.link != "" {
		a.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "Data contract", URL: f.link}}
	}
	return a
}

func (c *collector) product(f sourceFile, d *document, pr *product) (pending, error) {
	var p pending
	self := mrn.Asset(productType, productProvider, pr.ID).String()
	if err := c.claim(d, "/id", self, "data product", &p); err != nil {
		return p, err
	}
	tm := parseTeam(pr.Team)
	desc := pr.Description
	if desc == nil {
		desc = &description{}
	}
	fields := ProductFields{
		ProductID:   pr.ID,
		Version:     pr.Version,
		Status:      pr.Status,
		APIVersion:  pr.APIVersion,
		Domain:      pr.Domain,
		ProductType: pr.Type,
		Tenant:      pr.Tenant,
		Team:        strings.TrimSpace(tm.Name),
		Owners:      tm.owners(),
		TeamMembers: tm.memberList(),
		Support:     supportList(pr.Support),
		Usage:       desc.Usage,
		Limitations: desc.Limitations,
		File:        f.name,
	}
	for _, in := range pr.InputPorts {
		fields.InputPorts = append(fields.InputPorts, in.label())
		if id := strings.TrimSpace(in.ContractID); id != "" {
			p.lineage = append(p.lineage, pluginsdk.LineageEdge{Source: contractMRN(id), Target: self, Type: edgeInput})
		}
	}
	for _, out := range pr.OutputPorts {
		fields.OutputPorts = append(fields.OutputPorts, out.label())
		if id := strings.TrimSpace(out.ContractID); id != "" {
			p.lineage = append(p.lineage, pluginsdk.LineageEdge{Source: self, Target: contractMRN(id), Type: edgeProduces})
		}
	}
	name := firstNonEmpty(pr.Name, pr.ID)
	a := pluginsdk.Asset{
		Name:          &name,
		MRN:           &self,
		Type:          productType,
		Providers:     []string{productProvider},
		Metadata:      toMetadata(fields),
		Tags:          mergeTags(pr.Tags),
		ExternalLinks: links(f, nil),
	}
	if purpose := strings.TrimSpace(desc.Purpose); purpose != "" {
		a.Description = &purpose
	}
	p.assets = append(p.assets, a)
	return p, nil
}

// links are the file's own link and every authoritative definition with a web URL, named by its type.
func links(f sourceFile, defs []authDef) []pluginsdk.AssetExternalLink {
	var out []pluginsdk.AssetExternalLink
	if f.link != "" {
		out = append(out, pluginsdk.AssetExternalLink{Name: "Source file", URL: f.link})
	}
	for _, def := range defs {
		u := strings.TrimSpace(def.URL)
		lower := strings.ToLower(u)
		if !strings.HasPrefix(lower, "https://") && !strings.HasPrefix(lower, "http://") {
			continue
		}
		out = append(out, pluginsdk.AssetExternalLink{Name: firstNonEmpty(def.Type, "Definition"), URL: u})
	}
	return out
}

func serverName(s server) string {
	return firstNonEmpty(s.Server, s.Type)
}

func serverLabel(s server) string {
	out := serverName(s)
	var parts []string
	for _, p := range []string{s.Environment, s.Type} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	if len(parts) > 0 {
		out += " (" + strings.Join(parts, ", ") + ")"
	}
	return out
}

// datasetLabel names a dataset by its qualified name and the contract server it is on, which reads better than an MRN whose zone Marmot has yet to resolve from the host.
func datasetLabel(t target, s server) string {
	name := t.MRN
	if m, err := mrn.ParseMRN(t.MRN); err == nil {
		name = m.Name
	}
	return name + " on " + serverName(s)
}
