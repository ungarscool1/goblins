package config

import (
	"maps"
	gopath "path"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/ungarscool1/goblins/internal/core"
)

// Overlap settings: whether a task waits for another one changing the same areas.
const (
	OverlapWait  = "wait"
	OverlapAllow = "allow"
)

// Template is a workflow template of the operator's own, next to the built-in ones.
type Template struct {
	Steps        []core.Step `yaml:"steps"`
	Guidance     string      `yaml:"guidance,omitempty"`
	AllowedPaths []string    `yaml:"allowed_paths,omitempty"`
}

// Workflow says how a project's tickets become tasks, and what those wait for.
type Workflow struct {
	// Template names the project's template, and Labels gives tickets with a label another one.
	Template string          `yaml:"template,omitempty"`
	Labels   []TemplateLabel `yaml:"labels,omitempty"`
	Overlap  string          `yaml:"overlap,omitempty"`
	// DependsOnProjects are the other projects whose tickets this one's may wait for.
	DependsOnProjects []string `yaml:"depends_on_projects,omitempty"`
	// Requires are capabilities the project's providers must have, checked at startup.
	Requires []core.Capability `yaml:"requires,omitempty"`
}

// TemplateLabel maps a ticket label to a template.
type TemplateLabel struct {
	Label    string `yaml:"label"`
	Template string `yaml:"template"`
}

// Profile is a set of project settings that several projects share. It has no field for a
// tracker, an SCM or a repository, so any of them can be used with it.
type Profile struct {
	Validation    string        `yaml:"validation,omitempty"`
	Review        string        `yaml:"review,omitempty"`
	Notification  string        `yaml:"notification,omitempty"`
	Stages        Stages        `yaml:"stages,omitempty"`
	Policy        Policy        `yaml:"policy,omitempty"`
	Workflow      Workflow      `yaml:"workflow,omitempty"`
	Communication Communication `yaml:"communication,omitempty"`
}

// applyProfiles puts each project's own settings on top of its profile's. It works on what the
// file says, not on decoded values, so that a project can turn off what its profile turns on.
func (c *Config) applyProfiles(data []byte) error {
	if len(c.Profiles) == 0 {
		return nil
	}
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return core.Wrap(core.KindInvalid, "config.profiles", err)
	}
	var file struct {
		Profiles map[string]yaml.Node `yaml:"profiles"`
		Projects []yaml.Node          `yaml:"projects"`
	}
	if err := root.Decode(&file); err != nil {
		return core.Wrap(core.KindInvalid, "config.profiles", err)
	}
	for i := range c.Projects {
		profile, ok := file.Profiles[c.Projects[i].Profile]
		if !ok {
			continue
		}
		var merged Project
		for _, n := range []*yaml.Node{&profile, &file.Projects[i]} {
			if err := n.Decode(&merged); err != nil {
				return core.Wrap(core.KindInvalid, "config.profiles", err)
			}
		}
		c.Projects[i] = merged
	}
	return nil
}

// WorkflowTemplates returns the built-in templates and the operator's own.
func (c *Config) WorkflowTemplates() map[string]core.Template {
	out := core.BuiltinTemplates()
	for name, t := range c.Templates {
		out[name] = t.build(name)
	}
	return out
}

func (t Template) build(name string) core.Template {
	return core.Template{Name: name, Steps: t.Steps, Guidance: strings.TrimSpace(t.Guidance),
		AllowedPaths: t.AllowedPaths}
}

func (c *Config) validateTemplates(add func(string, ...any)) {
	builtin := core.BuiltinTemplates()
	for _, name := range slices.Sorted(maps.Keys(c.Templates)) {
		path := "templates." + name
		if !nameRE.MatchString(name) {
			add("%s: invalid name", path)
		}
		if _, ok := builtin[name]; ok {
			add("%s: this name is a built-in template, which cannot be changed", path)
		}
		if err := c.Templates[name].build(name).Check(); err != nil {
			add("%s: %s", path, core.UserMessage(err))
		}
		if slices.Contains(c.Templates[name].AllowedPaths, "") {
			add("%s.allowed_paths: cannot hold an empty path", path)
		}
	}
}

func (c *Config) validateWorkflow(path string, p Project, add func(string, ...any)) {
	if _, ok := c.Profiles[p.Profile]; !ok && p.Profile != "" {
		add("%s.profile: unknown profile %q", path, p.Profile)
	}
	path += ".workflow"
	w, templates := p.Workflow, c.WorkflowTemplates()
	own, ok := templates[w.Template]
	if !ok && w.Template != "" {
		add("%s.template: unknown template %q", path, w.Template)
	}
	seen := map[string]bool{}
	for i, l := range w.Labels {
		t, ok := templates[l.Template]
		switch {
		case l.Label == "" || seen[l.Label]:
			add("%s.labels[%d].label: required, and different from the others", path, i)
		case !ok:
			add("%s.labels[%d].template: unknown template %q", path, i, l.Template)
		case t.ReviewsOnly() || own.ReviewsOnly():
			add("%s.labels[%d]: labels are for tickets, which %s never works on", path, i,
				core.TemplateReview)
		}
		seen[l.Label] = true
	}
	if w.Overlap != "" && w.Overlap != OverlapWait && w.Overlap != OverlapAllow {
		add("%s.overlap: must be wait or allow", path)
	}
	for _, id := range w.DependsOnProjects {
		known := slices.ContainsFunc(c.Projects, func(o Project) bool { return o.ID == id })
		if !known || id == p.ID {
			add("%s.depends_on_projects: %q is not another project", path, id)
		}
	}
}

// plainRepoPath accepts a path that stays in the repository and needs no shell or git quoting.
func plainRepoPath(p string) bool {
	return p != "." && p != ".." && !strings.HasPrefix(p, "../") && !strings.HasPrefix(p, "/") &&
		!strings.HasPrefix(p, "-") && gopath.Clean(p) == p && !strings.ContainsAny(p, "\n:")
}
