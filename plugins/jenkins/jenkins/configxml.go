package jenkins

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
)

// xmlNode is one element of a config.xml.
type xmlNode struct {
	Name     string
	Class    string
	Text     string
	Children []*xmlNode
}

// xmlDecl matches the declaration Jenkins writes, which says XML 1.1; Go's decoder reads only 1.0 and the files use nothing 1.1 adds.
var xmlDecl = regexp.MustCompile(`^\s*<\?xml[^>]*\?>`)

// parseXML reads a config.xml into a tree.
func parseXML(data []byte) (*xmlNode, error) {
	data = xmlDecl.ReplaceAll(data, nil)
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = true
	root := &xmlNode{}
	stack := []*xmlNode{root}
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("parsing config.xml: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			n := &xmlNode{Name: t.Name.Local}
			for _, a := range t.Attr {
				if a.Name.Local == "class" {
					n.Class = a.Value
				}
			}
			parent := stack[len(stack)-1]
			parent.Children = append(parent.Children, n)
			stack = append(stack, n)
		case xml.EndElement:
			if len(stack) > 1 {
				stack = stack[:len(stack)-1]
			}
		case xml.CharData:
			cur := stack[len(stack)-1]
			cur.Text += string(t)
		}
	}
	if len(root.Children) == 0 {
		return nil, fmt.Errorf("parsing config.xml: no root element")
	}
	return root.Children[0], nil
}

// child returns the first direct child named name.
func (n *xmlNode) child(name string) *xmlNode {
	if n == nil {
		return nil
	}
	for _, c := range n.Children {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// childText returns the trimmed text of the first direct child named name.
func (n *xmlNode) childText(name string) string {
	if c := n.child(name); c != nil {
		return strings.TrimSpace(c.Text)
	}
	return ""
}

// walk visits every element below n, n included.
func (n *xmlNode) walk(visit func(*xmlNode)) {
	if n == nil {
		return
	}
	visit(n)
	for _, c := range n.Children {
		c.walk(visit)
	}
}

// is reports whether an element is of a class, written either as its element name or as a class attribute. XStream writes an underscore in an element name as two.
func (n *xmlNode) is(class string) bool {
	return n.Name == class || n.Class == class || n.Name == strings.ReplaceAll(class, "_", "__")
}

// jobConfig is what discovery takes from a config.xml. Nothing else in the file is read, since it may hold credentials IDs and encrypted secrets.
type jobConfig struct {
	SCMType    string
	Remotes    []repoRef
	Branches   []string
	ScriptPath string
	// Schedule and PollSchedule are the cron specs of the timer and SCM polling triggers.
	Schedule     string
	PollSchedule string
	// UpstreamRefs are the jobs a ReverseBuildTrigger watches, as written, relative to the job's folder.
	UpstreamRefs []string
	// BuildSteps are the jobs a pipeline script starts with the build step, as written.
	BuildSteps []string
	// SCMOwner is the account an organisation folder scans.
	SCMOwner string
}

// repoRef is one repository a job builds from: a URL, or a GitHub owner and name with the API it was read from.
type repoRef struct {
	URL   string
	Owner string
	Repo  string
	// APIURL is a GitHub branch source's API, empty for github.com.
	APIURL string
}

const (
	classGitSCM          = "hudson.plugins.git.GitSCM"
	classGitSource       = "jenkins.plugins.git.GitSCMSource"
	classGitHubSource    = "org.jenkinsci.plugins.github_branch_source.GitHubSCMSource"
	classGitHubNavigator = "org.jenkinsci.plugins.github_branch_source.GitHubSCMNavigator"
	classGitLabSource    = "io.jenkins.plugins.gitlabbranchsource.GitLabSCMSource"
	classGitLabNavigator = "io.jenkins.plugins.gitlabbranchsource.GitLabSCMNavigator"
	classCpsScript       = "org.jenkinsci.plugins.workflow.cps.CpsFlowDefinition"
	classCpsSCM          = "org.jenkinsci.plugins.workflow.cps.CpsScmFlowDefinition"
	classTimerTrigger    = "hudson.triggers.TimerTrigger"
	classSCMTrigger      = "hudson.triggers.SCMTrigger"
	classReverseTrigger  = "jenkins.triggers.ReverseBuildTrigger"
	classUserRemote      = "hudson.plugins.git.UserRemoteConfig"
	classBranchSpec      = "hudson.plugins.git.BranchSpec"
)

// buildStep matches a pipeline build step's job: build 'x', build job: 'x' and build(job: "x", ...).
var buildStep = regexp.MustCompile(`\bbuild\s*\(?\s*(?:job\s*:\s*)?(['"])([^'"\n\r]+)['"]`)

// readJobConfig picks the fields discovery uses out of a config.xml.
func readJobConfig(data []byte) (*jobConfig, error) {
	root, err := parseXML(data)
	if err != nil {
		return nil, err
	}
	cfg := &jobConfig{}
	seenRemote := map[repoRef]bool{}
	addRemote := func(r repoRef) {
		if (r.URL == "" && r.Repo == "") || seenRemote[r] {
			return
		}
		seenRemote[r] = true
		cfg.Remotes = append(cfg.Remotes, r)
	}
	root.walk(func(n *xmlNode) {
		switch {
		case n.Class == classGitSCM:
			setOnce(&cfg.SCMType, "git")
		case n.is(classUserRemote):
			addRemote(repoRef{URL: n.childText("url")})
		case n.is(classBranchSpec):
			if b := n.childText("name"); b != "" {
				cfg.Branches = appendUnique(cfg.Branches, b)
			}
		case n.Class == classGitSource:
			setOnce(&cfg.SCMType, "git")
			addRemote(repoRef{URL: n.childText("remote")})
		case n.Class == classGitHubSource:
			setOnce(&cfg.SCMType, "github")
			if u := n.childText("repositoryUrl"); u != "" {
				addRemote(repoRef{URL: u})
			} else {
				addRemote(repoRef{Owner: n.childText("repoOwner"), Repo: n.childText("repository"), APIURL: n.childText("apiUri")})
			}
		case n.Class == classGitLabSource:
			setOnce(&cfg.SCMType, "gitlab")
		case n.is(classGitHubNavigator):
			setOnce(&cfg.SCMType, "github")
			setOnce(&cfg.SCMOwner, n.childText("repoOwner"))
		case n.is(classGitLabNavigator):
			setOnce(&cfg.SCMType, "gitlab")
			setOnce(&cfg.SCMOwner, n.childText("projectOwner"))
		case n.Class == classCpsScript:
			for _, m := range buildStep.FindAllStringSubmatch(n.childText("script"), -1) {
				// A name built at run time cannot be resolved here.
				if !strings.Contains(m[2], "$") {
					cfg.BuildSteps = appendUnique(cfg.BuildSteps, strings.TrimSpace(m[2]))
				}
			}
		case n.Class == classCpsSCM:
			setOnce(&cfg.ScriptPath, n.childText("scriptPath"))
		case n.is(classTimerTrigger):
			setOnce(&cfg.Schedule, n.childText("spec"))
		case n.is(classSCMTrigger):
			setOnce(&cfg.PollSchedule, n.childText("spec"))
		case n.is(classReverseTrigger):
			for _, ref := range strings.Split(n.childText("upstreamProjects"), ",") {
				if ref = strings.TrimSpace(ref); ref != "" {
					cfg.UpstreamRefs = appendUnique(cfg.UpstreamRefs, ref)
				}
			}
		}
	})
	sort.Strings(cfg.BuildSteps)
	sort.Strings(cfg.UpstreamRefs)
	return cfg, nil
}

func setOnce(dst *string, v string) {
	if *dst == "" {
		*dst = strings.TrimSpace(v)
	}
}

func appendUnique(list []string, v string) []string {
	for _, x := range list {
		if x == v {
			return list
		}
	}
	return append(list, v)
}

// resolveJobRef turns a job reference written in a job in folder into a full name: a leading slash starts from the top, and .. climbs one folder.
func resolveJobRef(folder, ref string) string {
	ref = strings.TrimSpace(ref)
	var parts []string
	if strings.HasPrefix(ref, "/") {
		ref = strings.TrimPrefix(ref, "/")
	} else if folder != "" {
		parts = strings.Split(folder, "/")
	}
	for _, seg := range strings.Split(ref, "/") {
		switch seg {
		case "", ".":
		case "..":
			if len(parts) == 0 {
				return ""
			}
			parts = parts[:len(parts)-1]
		default:
			parts = append(parts, seg)
		}
	}
	return strings.Join(parts, "/")
}
