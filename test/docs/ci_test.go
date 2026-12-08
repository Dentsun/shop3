package docs_test

import (
	"slices"
	"testing"

	"go.yaml.in/yaml/v3"
)

// dockerGate is the condition ADR 0046 puts on the Docker jobs.
const dockerGate = "github.base_ref == 'main' || github.event_name == 'workflow_dispatch'"

type workflow struct {
	// A bare `workflow_dispatch:` is a null value, so the triggers are read as a map to tell present from absent.
	On map[string]yaml.Node `yaml:"on"`

	Jobs map[string]struct {
		If string `yaml:"if"`
	} `yaml:"jobs"`
}

// ADR 0046: the fast jobs run on every pull request into dev and main; the Docker suites only into main or on dispatch.
func TestCI_FastJobsOnDevAndDockerJobsGated(t *testing.T) {
	var wf workflow
	if err := yaml.Unmarshal([]byte(readDoc(t, ".github/workflows/ci.yml")), &wf); err != nil {
		t.Fatal(err)
	}

	var pr struct {
		Branches []string `yaml:"branches"`
	}
	prNode := wf.On["pull_request"]
	if err := prNode.Decode(&pr); err != nil {
		t.Fatal(err)
	}
	slices.Sort(pr.Branches)
	if !slices.Equal(pr.Branches, []string{"dev", "main"}) {
		t.Errorf("pull_request branches = %v, want [dev main]", pr.Branches)
	}
	if _, ok := wf.On["workflow_dispatch"]; !ok {
		t.Error("workflow_dispatch trigger is missing")
	}

	for _, job := range []string{"generated", "lint", "test"} {
		j, ok := wf.Jobs[job]
		if !ok {
			t.Errorf("job %q is missing", job)
		} else if j.If != "" {
			t.Errorf("fast job %q has a condition %q; it must run on every pull request", job, j.If)
		}
	}
	for _, job := range []string{"integration", "e2e"} {
		j, ok := wf.Jobs[job]
		if !ok {
			t.Errorf("job %q is missing", job)
		} else if j.If != dockerGate {
			t.Errorf("docker job %q condition = %q, want %q", job, j.If, dockerGate)
		}
	}
}
