package jenkins

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	testUser  = "marmot"
	testToken = "token-e2e"
	testCrumb = "crumb-123"
)

// fake is an in-process Jenkins JSON API. Its shapes follow what a Jenkins 2.580 controller answers to the same tree queries (see test/e2e/plugins/jenkins), with the folder, pipeline, multibranch, organisation folder and git classes those plugins add. It holds a folder data with a pipeline from SCM, an inline pipeline and a multibranch project, a parameterised freestyle job deploy-api that builds from GitLab, and an organisation folder platform.
type fake struct {
	mu sync.Mutex
	t  *testing.T

	srv *httptest.Server
	// json answers GET <path>/api/json, keyed by path and the first field of the tree asked for: "jobs", "views", "computer", "builds", "item" or "build".
	json map[string]any
	// text answers other GETs, such as config.xml and consoleText.
	text map[string]string
	// fail answers a path with a status.
	fail map[string]int
	// posts records each POST as path?body.
	posts []string
	// noCrumbIssuer makes /crumbIssuer answer 404, as with CSRF protection off.
	noCrumbIssuer bool
}

func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{t: t, json: map[string]any{}, text: map[string]string{}, fail: map[string]int{}}
	f.seed()
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) seed() {
	folder := []any{}
	f.json["|jobs"] = map[string]any{"jobs": []any{
		map[string]any{"_class": "com.cloudbees.hudson.plugins.folder.Folder", "name": "data", "fullName": "data", "description": "Data team jobs", "jobs": []any{map[string]any{"name": "orders-etl"}}},
		map[string]any{
			"_class": "hudson.model.FreeStyleProject", "name": "deploy-api", "fullName": "deploy-api", "description": "Deploys the API.",
			"buildable": true, "disabled": false, "concurrentBuild": false, "labelExpression": "linux",
			"property": []any{map[string]any{"_class": "hudson.model.ParametersDefinitionProperty", "parameterDefinitions": []any{
				map[string]any{"_class": "hudson.model.ChoiceParameterDefinition", "name": "ENVIRONMENT", "type": "ChoiceParameterDefinition", "choices": []any{"staging", "production"}, "defaultParameterValue": map[string]any{"value": "staging"}},
				map[string]any{"_class": "hudson.model.StringParameterDefinition", "name": "VERSION", "type": "StringParameterDefinition", "defaultParameterValue": map[string]any{"value": "latest"}},
				map[string]any{"_class": "hudson.model.BooleanParameterDefinition", "name": "DRY_RUN", "type": "BooleanParameterDefinition", "defaultParameterValue": map[string]any{"value": false}},
				map[string]any{"_class": "hudson.model.PasswordParameterDefinition", "name": "TOKEN", "type": "PasswordParameterDefinition", "defaultParameterValue": map[string]any{"value": "should-never-appear"}},
			}}},
			"upstreamProjects": []any{}, "downstreamProjects": []any{},
			"lastCompletedBuild": map[string]any{"number": 7, "result": "SUCCESS"},
		},
		map[string]any{"_class": "jenkins.branch.OrganizationFolder", "name": "platform", "fullName": "platform", "jobs": folder},
	}}
	f.json["/job/data|jobs"] = map[string]any{"jobs": []any{
		map[string]any{
			"_class": "org.jenkinsci.plugins.workflow.job.WorkflowJob", "name": "orders-etl", "fullName": "data/orders-etl",
			"buildable": true, "disabled": false, "concurrentBuild": true,
			"property":           []any{map[string]any{"_class": "org.jenkinsci.plugins.workflow.job.properties.PipelineTriggersJobProperty"}},
			"lastCompletedBuild": map[string]any{"number": 12, "result": "FAILURE"},
		},
		map[string]any{
			"_class": "org.jenkinsci.plugins.workflow.job.WorkflowJob", "name": "report", "fullName": "data/report",
			"buildable": true, "disabled": false, "concurrentBuild": true,
		},
		map[string]any{"_class": "org.jenkinsci.plugins.workflow.multibranch.WorkflowMultiBranchProject", "name": "shop", "fullName": "data/shop", "jobs": []any{map[string]any{"name": "main"}}},
	}}
	f.json["/job/data/job/shop|jobs"] = map[string]any{"jobs": []any{
		map[string]any{"_class": "org.jenkinsci.plugins.workflow.job.WorkflowJob", "name": "main", "fullName": "data/shop/main", "buildable": true, "disabled": false, "concurrentBuild": false,
			"lastCompletedBuild": map[string]any{"number": 3, "result": "UNSTABLE"}},
	}}
	f.json["/job/platform|jobs"] = map[string]any{"jobs": []any{}}

	f.text["/job/deploy-api/config.xml"] = `<?xml version='1.1' encoding='UTF-8'?>
<project>
  <scm class="hudson.plugins.git.GitSCM" plugin="git@5.7.0">
    <userRemoteConfigs><hudson.plugins.git.UserRemoteConfig><url>git@gitlab.com:shop/platform/deploy.git</url><credentialsId>deploy-key</credentialsId></hudson.plugins.git.UserRemoteConfig></userRemoteConfigs>
    <branches><hudson.plugins.git.BranchSpec><name>*/release</name></hudson.plugins.git.BranchSpec></branches>
  </scm>
  <triggers><hudson.triggers.SCMTrigger><spec>H/5 * * * *</spec></hudson.triggers.SCMTrigger></triggers>
</project>`
	f.text["/job/data/job/orders-etl/config.xml"] = `<?xml version='1.1' encoding='UTF-8'?>
<flow-definition plugin="workflow-job@1400">
  <properties>
    <org.jenkinsci.plugins.workflow.job.properties.PipelineTriggersJobProperty>
      <triggers>
        <hudson.triggers.TimerTrigger><spec>H 3 * * *</spec></hudson.triggers.TimerTrigger>
        <jenkins.triggers.ReverseBuildTrigger><spec></spec><upstreamProjects>../deploy-api, missing-job</upstreamProjects></jenkins.triggers.ReverseBuildTrigger>
      </triggers>
    </org.jenkinsci.plugins.workflow.job.properties.PipelineTriggersJobProperty>
  </properties>
  <definition class="org.jenkinsci.plugins.workflow.cps.CpsScmFlowDefinition" plugin="workflow-cps@4000">
    <scm class="hudson.plugins.git.GitSCM" plugin="git@5.7.0">
      <userRemoteConfigs><hudson.plugins.git.UserRemoteConfig><url>https://ci:s3cret@github.com/shop/orders-etl.git</url></hudson.plugins.git.UserRemoteConfig></userRemoteConfigs>
      <branches><hudson.plugins.git.BranchSpec><name>*/main</name></hudson.plugins.git.BranchSpec></branches>
    </scm>
    <scriptPath>ci/Jenkinsfile</scriptPath>
  </definition>
</flow-definition>`
	f.text["/job/data/job/report/config.xml"] = `<?xml version='1.1' encoding='UTF-8'?>
<flow-definition>
  <definition class="org.jenkinsci.plugins.workflow.cps.CpsFlowDefinition">
    <script>pipeline {
  stages {
    stage('etl') { steps { build job: 'orders-etl', wait: false } }
    stage('deploy') { steps { build("../deploy-api") } }
    stage('dynamic') { steps { build job: "report-${env.REGION}" } }
  }
}</script>
    <sandbox>true</sandbox>
  </definition>
</flow-definition>`
	f.text["/job/data/job/shop/config.xml"] = `<?xml version='1.1' encoding='UTF-8'?>
<org.jenkinsci.plugins.workflow.multibranch.WorkflowMultiBranchProject>
  <sources class="jenkins.branch.MultiBranchProject$BranchSourceList">
    <data><jenkins.branch.BranchSource><source class="org.jenkinsci.plugins.github_branch_source.GitHubSCMSource">
      <id>1</id><apiUri>https://api.github.com</apiUri><credentialsId>gh-app</credentialsId><repoOwner>shop</repoOwner><repository>storefront</repository>
    </source></jenkins.branch.BranchSource></data>
  </sources>
  <factory class="org.jenkinsci.plugins.workflow.multibranch.WorkflowBranchProjectFactory"><scriptPath>Jenkinsfile</scriptPath></factory>
</org.jenkinsci.plugins.workflow.multibranch.WorkflowMultiBranchProject>`
	f.text["/job/data/job/shop/job/main/config.xml"] = `<?xml version='1.1' encoding='UTF-8'?>
<flow-definition><definition class="org.jenkinsci.plugins.workflow.multibranch.SCMBinder"><scriptPath>Jenkinsfile</scriptPath></definition></flow-definition>`
	f.text["/job/platform/config.xml"] = `<?xml version='1.1' encoding='UTF-8'?>
<jenkins.branch.OrganizationFolder>
  <navigators><org.jenkinsci.plugins.github__branch__source.GitHubSCMNavigator><repoOwner>shop</repoOwner></org.jenkinsci.plugins.github__branch__source.GitHubSCMNavigator></navigators>
</jenkins.branch.OrganizationFolder>`

	f.json["|views"] = map[string]any{"views": []any{
		map[string]any{"_class": "hudson.model.AllView", "name": "all", "jobs": []any{map[string]any{"fullName": "deploy-api"}}},
		map[string]any{"_class": "hudson.model.ListView", "name": "releases", "description": "Release jobs", "jobs": []any{map[string]any{"fullName": "deploy-api"}}},
	}}
	f.json["/computer|computer"] = map[string]any{"computer": []any{
		map[string]any{"_class": "hudson.model.Hudson$MasterComputer", "displayName": "Built-In Node", "numExecutors": 0, "assignedLabels": []any{map[string]any{"name": "built-in"}}},
		map[string]any{"_class": "hudson.slaves.SlaveComputer", "displayName": "agent-1", "description": "Linux agent", "numExecutors": 2, "assignedLabels": []any{map[string]any{"name": "agent-1"}, map[string]any{"name": "linux"}}},
	}}

	// What the tools read.
	f.json["/job/deploy-api|item"] = map[string]any{
		"_class": "hudson.model.FreeStyleProject", "fullName": "deploy-api", "buildable": true, "disabled": false, "inQueue": false, "nextBuildNumber": 8,
		"property": f.json["|jobs"].(map[string]any)["jobs"].([]any)[1].(map[string]any)["property"],
	}
	f.json["/job/data/job/orders-etl|item"] = map[string]any{
		"_class": "org.jenkinsci.plugins.workflow.job.WorkflowJob", "fullName": "data/orders-etl", "buildable": true, "disabled": false, "inQueue": false, "nextBuildNumber": 13,
		"lastCompletedBuild": map[string]any{"number": 12, "result": "FAILURE"},
	}
	f.json["/job/data|item"] = map[string]any{"_class": "com.cloudbees.hudson.plugins.folder.Folder", "fullName": "data", "jobs": []any{}}
	f.json["/job/deploy-api/7|build"] = map[string]any{
		"number": 7, "result": "SUCCESS", "building": false, "duration": 4200, "timestamp": 1797764102619, "displayName": "#7",
		"actions": []any{
			map[string]any{"causes": []any{map[string]any{"shortDescription": "Started by user admin"}}},
			map[string]any{"parameters": []any{
				map[string]any{"_class": "hudson.model.StringParameterValue", "name": "VERSION", "value": "1.4.0"},
				map[string]any{"_class": "hudson.model.PasswordParameterValue", "name": "TOKEN", "value": "should-never-appear"},
			}},
		},
	}
	f.json["/job/deploy-api/lastBuild|build"] = f.json["/job/deploy-api/7|build"]
	f.json["/job/deploy-api/8|build"] = map[string]any{"number": 8, "building": true, "displayName": "#8"}
	f.json["/job/deploy-api|builds"] = map[string]any{"builds": []any{
		map[string]any{"number": 8, "building": true, "timestamp": 1797764200000},
		map[string]any{"number": 7, "result": "SUCCESS", "duration": 4200, "timestamp": 1797764102619},
	}}
	f.text["/job/deploy-api/7/consoleText"] = strings.Repeat("compiling\n", 500) + "Finished: SUCCESS\n"
}

func (f *fake) set(key string, v any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.json[key] = v
}

func (f *fake) failWith(path string, code int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail[path] = code
}

func (f *fake) postsMade() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.posts...)
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if u, p, ok := r.BasicAuth(); !ok || u != testUser || p != testToken {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	path := r.URL.EscapedPath()
	if code, ok := f.fail[path]; ok {
		w.WriteHeader(code)
		return
	}
	if path == "/crumbIssuer/api/json" {
		if f.noCrumbIssuer {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		writeJSON(w, map[string]any{"crumb": testCrumb, "crumbRequestField": "Jenkins-Crumb"})
		return
	}
	if r.Method == http.MethodPost {
		if !f.noCrumbIssuer && r.Header.Get("Jenkins-Crumb") != testCrumb {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		body, _ := io.ReadAll(r.Body)
		f.posts = append(f.posts, path+"?"+string(body))
		if strings.HasSuffix(path, "/build") || strings.HasSuffix(path, "/buildWithParameters") {
			w.Header().Set("Location", f.srv.URL+"/queue/item/41/")
			w.WriteHeader(http.StatusCreated)
			return
		}
		w.Header().Set("Location", f.srv.URL+"/")
		w.WriteHeader(http.StatusFound)
		return
	}
	if strings.HasSuffix(path, "/api/json") {
		tree := r.URL.Query().Get("tree")
		key := strings.TrimSuffix(path, "/api/json") + "|" + treeKind(tree)
		if v, ok := f.json[key]; ok {
			writeJSON(w, v)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if v, ok := f.text[path]; ok {
		_, _ = io.WriteString(w, v)
		return
	}
	w.WriteHeader(http.StatusNotFound)
}

func treeKind(tree string) string {
	for _, k := range []string{"jobs[", "views[", "computer[", "builds["} {
		if strings.HasPrefix(tree, k) {
			return strings.TrimSuffix(k, "[")
		}
	}
	if strings.HasPrefix(tree, "number,") {
		return "build"
	}
	return "item"
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fake) config(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"url": f.srv.URL, "username": testUser, "api_token": testToken}
	for k, v := range extra {
		c[k] = v
	}
	return c
}
