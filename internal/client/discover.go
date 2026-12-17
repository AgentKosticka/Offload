package client

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"offload.dev/offload/internal/extensions"
)

// The command inventory comes from the same specs as help and validation.
// Arguments are separate so a consumer never needs to interpret a shell line.
type discoveredCommand struct {
	Args        []string `json:"args"`
	Usage       string   `json:"usage"`
	Description string   `json:"description"`
	Required    []string `json:"required,omitempty"`
}

type discoveredExtension struct {
	Name    string                      `json:"name"`
	Version string                      `json:"version"`
	Actions []string                    `json:"actions"`
	Inputs  map[string]extensions.Input `json:"inputs,omitempty"`
}

type discovery struct {
	Servers      []string              `json:"servers,omitempty"`
	Default      string                `json:"defaultServer,omitempty"`
	Version      int                   `json:"version"`
	Capabilities []string              `json:"capabilities,omitempty"`
	Commands     []discoveredCommand   `json:"commands"`
	Installed    []string              `json:"installed"`
	Extensions   []discoveredExtension `json:"extensions"`
	Warnings     []string              `json:"warnings,omitempty"`
}

func commandInventory() []discoveredCommand {
	var commands []discoveredCommand
	add := func(prefix string, spec commandSpec) {
		verb, params, _ := strings.Cut(spec.usage, " ")
		commands = append(commands, discoveredCommand{
			Args:        strings.Fields(prefix + verb),
			Usage:       prefix + spec.usage,
			Description: spec.description,
			Required:    strings.Fields(params)[:spec.min],
		})
	}
	for _, spec := range single {
		add("", spec)
	}
	for group, specs := range groups {
		for _, spec := range specs {
			add(group+" ", spec)
		}
	}
	slices.SortFunc(commands, func(a, b discoveredCommand) int { return strings.Compare(a.Usage, b.Usage) })
	return commands
}

func (o *options) discover() error {
	store := o.store()
	d := discovery{
		Version: 1, Servers: slices.Sorted(maps.Keys(o.Servers)), Default: o.Default,
		Capabilities: []string{"pty", "stdin", "json-input"},
		Commands:     commandInventory(),
		Installed:    append([]string{}, store.List()...),
		Extensions:   []discoveredExtension{},
	}
	if err := d.match(store, o.extension); err != nil {
		d.Warnings = append(d.Warnings, err.Error())
	}
	return json.NewEncoder(os.Stdout).Encode(d)
}

// Discovery only reads metadata. In particular it must never call project
// (which records trust), build a plan, scan the workspace or contact a server.
func (d *discovery) match(store extensions.Store, explicit string) error {
	root, err := openProject()
	if err != nil {
		return err
	}
	defer root.Close()
	cfg, _, err := readProject(root)
	if err != nil {
		return err
	}
	if explicit == "" {
		explicit = cfg.Extension
	}
	names := d.Installed
	if explicit != "" {
		names = []string{explicit}
	}
	for _, name := range names {
		p, err := store.Load(name)
		if err == nil && explicit == "" {
			var matched bool
			matched, err = p.Matches(root)
			if err == nil && !matched {
				continue
			}
		}
		if err != nil {
			d.Warnings = append(d.Warnings, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		// Built-in verbs take precedence over identically named actions.
		var actions []string
		for action := range p.Actions {
			if _, builtin := single[action]; !builtin && groups[action] == nil && action != "plan" {
				actions = append(actions, action)
			}
		}
		if len(actions) > 0 {
			slices.Sort(actions)
			d.Extensions = append(d.Extensions, discoveredExtension{
				Name: name, Version: p.Metadata.Version, Actions: actions, Inputs: p.Inputs,
			})
		}
	}
	return nil
}
