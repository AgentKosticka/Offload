package model

import "testing"

func TestIsolation(t *testing.T) {
	valid := func() Plan {
		return Plan{API: API, Steps: []Step{{Argv: []string{"true"}}}, Environment: Environment{Image: "test"}}
	}
	for _, change := range []func(*Plan){
		func(p *Plan) { p.Network = "host" },
		func(p *Plan) { p.Environment.Image = "--privileged" },
		func(p *Plan) { p.Caches = []Cache{{ID: "a", Path: "/var/run"}} },
		func(p *Plan) { p.Artifacts = []Artifact{{From: "**", To: "../escape"}} },
		func(p *Plan) { p.Steps[0].Dir = "/etc" },
	} {
		p := valid()
		change(&p)
		if p.Validate() == nil {
			t.Fatal(p)
		}
	}
}
