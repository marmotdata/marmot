package jenkins

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadJobConfigFreestyle(t *testing.T) {
	cfg, err := readJobConfig([]byte(`<?xml version='1.1' encoding='UTF-8'?>
<project>
  <scm class="hudson.plugins.git.GitSCM"><userRemoteConfigs>
    <hudson.plugins.git.UserRemoteConfig><url>https://github.com/shop/a.git</url></hudson.plugins.git.UserRemoteConfig>
    <hudson.plugins.git.UserRemoteConfig><url>https://github.com/shop/b.git</url></hudson.plugins.git.UserRemoteConfig>
  </userRemoteConfigs><branches><hudson.plugins.git.BranchSpec><name>*/main</name></hudson.plugins.git.BranchSpec></branches></scm>
  <triggers>
    <hudson.triggers.TimerTrigger><spec>H 2 * * 1-5</spec></hudson.triggers.TimerTrigger>
    <jenkins.triggers.ReverseBuildTrigger><upstreamProjects>b, a,/top/c</upstreamProjects></jenkins.triggers.ReverseBuildTrigger>
  </triggers>
  <properties><hudson.model.ParametersDefinitionProperty><parameterDefinitions><hudson.model.PasswordParameterDefinition><name>P</name><defaultValue>{AQAAABAAAAAQ}</defaultValue></hudson.model.PasswordParameterDefinition></parameterDefinitions></hudson.model.ParametersDefinitionProperty></properties>
</project>`))
	require.NoError(t, err)
	assert.Equal(t, &jobConfig{
		SCMType:      "git",
		Remotes:      []repoRef{{URL: "https://github.com/shop/a.git"}, {URL: "https://github.com/shop/b.git"}},
		Branches:     []string{"*/main"},
		Schedule:     "H 2 * * 1-5",
		UpstreamRefs: []string{"/top/c", "a", "b"},
	}, cfg)
}

func TestReadJobConfigGitSourceAndGitLab(t *testing.T) {
	cfg, err := readJobConfig([]byte(`<org.jenkinsci.plugins.workflow.multibranch.WorkflowMultiBranchProject><sources><data><jenkins.branch.BranchSource>
  <source class="jenkins.plugins.git.GitSCMSource"><remote>https://gitlab.com/shop/etl.git</remote></source>
</jenkins.branch.BranchSource></data></sources></org.jenkinsci.plugins.workflow.multibranch.WorkflowMultiBranchProject>`))
	require.NoError(t, err)
	assert.Equal(t, "git", cfg.SCMType)
	assert.Equal(t, []repoRef{{URL: "https://gitlab.com/shop/etl.git"}}, cfg.Remotes)

	cfg, err = readJobConfig([]byte(`<x><sources><data><jenkins.branch.BranchSource><source class="io.jenkins.plugins.gitlabbranchsource.GitLabSCMSource"><serverName>default</serverName><projectPath>shop/etl</projectPath></source></jenkins.branch.BranchSource></data></sources></x>`))
	require.NoError(t, err)
	assert.Equal(t, "gitlab", cfg.SCMType)
	assert.Empty(t, cfg.Remotes, "a GitLab branch source names its server by an ID, so no repository is linked")
}

func TestReadJobConfigBuildSteps(t *testing.T) {
	cfg, err := readJobConfig([]byte(`<flow-definition><definition class="org.jenkinsci.plugins.workflow.cps.CpsFlowDefinition"><script>
build 'one'
build job: "two", parameters: [string(name: 'A', value: 'b')]
build(job: '../three', wait: false)
build job: "four-${x}"
echo 'build is not a step here'
</script></definition></flow-definition>`))
	require.NoError(t, err)
	assert.Equal(t, []string{"../three", "one", "two"}, cfg.BuildSteps)
}

func TestReadJobConfigRejectsBadXML(t *testing.T) {
	_, err := readJobConfig([]byte(`<project><scm></project>`))
	assert.Error(t, err)
	_, err = readJobConfig([]byte(``))
	assert.Error(t, err)
}

func TestResolveJobRef(t *testing.T) {
	for _, tc := range [][3]string{
		{"", "a", "a"},
		{"data", "a", "data/a"},
		{"data", "../a", "a"},
		{"data/x", "../../a", "a"},
		{"data", "../../a", ""},
		{"data", "/top/a", "top/a"},
		{"data", "./a/b", "data/a/b"},
	} {
		assert.Equal(t, tc[2], resolveJobRef(tc[0], tc[1]), tc)
	}
}
