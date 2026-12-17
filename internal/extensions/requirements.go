package extensions

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
)

// Requirements separates dependencies managed by the project's native build
// from tools provisioned by Core under the approved manifest policy.
type Requirements struct {
	Runtime    map[string]string        `json:"runtime,omitempty"`
	Native     map[string]string        `json:"native,omitempty"`
	Toolchains map[string]ToolchainSpec `json:"toolchains,omitempty"`
}

var dependencyName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/@+-]{0,127}$`)

var dependencyVersion = regexp.MustCompile(`^[[:graph:]]{1,128}$`)

func (p Package) requirements(action string, native map[string]string) (Requirements, error) {
	var r Requirements
	if len(native) > 128 {
		return r, fmt.Errorf("too many native requirements")
	}
	for name, version := range native {
		if !dependencyName.MatchString(name) || !dependencyVersion.MatchString(version) {
			return r, fmt.Errorf("invalid native requirement %q", name)
		}
	}
	r.Native = native
	if p.Integration != nil {
		for id, policy := range p.Integration.Toolchains {
			if slices.Contains(policy.Actions, action) {
				if r.Toolchains == nil {
					r.Toolchains = make(map[string]ToolchainSpec)
				}
				r.Toolchains[id] = policy
			}
		}
	}
	return r, nil
}

func (r Requirements) Providers() []string { return slices.Sorted(maps.Keys(r.Toolchains)) }
