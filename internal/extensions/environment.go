package extensions

import (
	"encoding/json"
	"fmt"
	"github.com/Masterminds/semver/v3"
	"maps"
	"offload.dev/offload/internal/model"
	"slices"
)

// The manifest is the authority for images. Discovering a requirement must
// never grant a plugin permission to run an arbitrary container.
func (m Manifest) environment(explicit string, server json.RawMessage, runtime map[string]string) (model.Environment, error) {
	var host struct{ Arch string }
	if len(server) > 0 {
		if err := json.Unmarshal(server, &host); err != nil {
			return model.Environment{}, err
		}
	}
	names := append([]string{""}, slices.Sorted(maps.Keys(m.Environments))...)
	if explicit != "" {
		if _, ok := m.Environments[explicit]; !ok {
			return model.Environment{}, fmt.Errorf("undeclared environment %q", explicit)
		}
		names = []string{explicit}
	}
	var last error
	for _, name := range names {
		env := m.Environment
		if name != "" {
			env = m.Environments[name]
		}
		if env.Arch != "" && host.Arch != "" && env.Arch != host.Arch {
			last = fmt.Errorf("requires %s worker, got %s", env.Arch, host.Arch)
			continue
		}
		if err := satisfies(env, m.Requires); err != nil {
			last = err
			continue
		}
		if err := satisfies(env, runtime); err != nil {
			last = err
			continue
		}
		return env, nil
	}
	return model.Environment{}, fmt.Errorf("no compatible worker environment: %w", last)
}
func satisfies(env model.Environment, required map[string]string) error {
	for _, id := range slices.Sorted(maps.Keys(required)) {
		rule, err := semver.NewConstraint(required[id])
		if err != nil {
			return fmt.Errorf("invalid constraint for %q: %w", id, err)
		}
		v, err := semver.NewVersion(env.Provides[id])
		if err != nil || !rule.Check(v) {
			return fmt.Errorf("requires %q %q, image provides %q", id, required[id], env.Provides[id])
		}
	}
	return nil
}
