// Package external runs providers as separate processes, over the protocol in sdk/protocol. It
// is the shim between that protocol and the core contracts: a program an operator configured
// looks like any other adapter, and its output is checked before anything trusts it.
//
// docs/adr/0012-out-of-process-providers.md records the decisions behind it.
package external

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/providers"
	"github.com/ungarscool1/goblins/sdk/protocol"
)

const typeName = "external"

// refused says why a kind cannot run out of process.
var refused = map[providers.Kind]string{
	providers.KindAgent: "it would hold the subscription login outside the workload that " +
		"confines it",
	providers.KindSCM:         "it hands out Git credentials and can merge",
	providers.KindRuntime:     "it is what enforces isolation",
	providers.KindReview:      "it needs the execution runtime",
	providers.KindValidation:  "it is a gate, and needs the execution runtime",
	providers.KindEnvironment: "it holds deployment credentials",
	providers.KindKnowledge:   "it is not implemented yet",
}

// kindCaps lists what a kind can offer. Anything else a provider advertises is ignored, so a
// newer one still works.
var kindCaps = map[providers.Kind][]core.Capability{
	providers.KindNotification: nil,
	providers.KindTracker: {core.CapTrackerCommentWrite, core.CapTrackerCommentEdit,
		core.CapTrackerLabels, core.CapTrackerTransitions, core.CapTrackerPermissions,
		core.CapTrackerCollapsible},
	providers.KindEventSource: {core.CapEventsWebhook, core.CapEventsPoll},
}

// Register adds the external type to every kind: to those that support it, and to the others to
// refuse it by name rather than as a type nobody knows.
func Register(r *providers.Registry) {
	r.Register(providers.KindNotification, typeName, factory(providers.KindNotification,
		func(c *client, _ Options) any { return &notifier{c} }))
	r.Register(providers.KindTracker, typeName, factory(providers.KindTracker,
		func(c *client, o Options) any {
			return &tracker{client: c, containers: o.Containers, agents: o.Agents}
		}))
	r.Register(providers.KindEventSource, typeName, factory(providers.KindEventSource,
		func(c *client, o Options) any { return &source{client: c, containers: o.Containers} }))
	for kind, why := range refused {
		r.Register(kind, typeName, func(string, providers.Deps, providers.Options) (any, error) {
			return nil, core.Errorf(core.KindUnsupported, "external.config",
				"a provider of kind %s cannot be external: %s. Notifications, trackers and event "+
					"sources can (docs/adr/0012-out-of-process-providers.md)", kind, why)
		})
	}
}

func factory(kind providers.Kind, build func(*client, Options) any) providers.Factory {
	return func(name string, deps providers.Deps, raw providers.Options) (any, error) {
		o, err := parseOptions(kind, deps, raw)
		if err != nil {
			return nil, err
		}
		c, err := open(kind, name, deps.Log, o)
		if err != nil {
			return nil, err
		}
		return build(c, o), nil
	}
}

// open starts a provider and settles, for as long as Goblins runs, what it may do.
func open(kind providers.Kind, name string, log *slog.Logger, o Options) (*client, error) {
	if log == nil {
		log = slog.Default()
	}
	log = log.With("provider", name, "kind", string(kind))
	c := &client{o: o, log: log, starting: make(chan struct{}, 1),
		slots: make(chan struct{}, maxConcurrent),
		info: core.ProviderInfo{Kind: kind, Type: typeName, Name: name,
			ContractVersion: core.ContractVersion}}
	cn, hello, err := c.start()
	if err != nil {
		return nil, err
	}
	var effective, denied []core.Capability
	for _, capability := range kindCaps[kind] {
		offered := slices.Contains(hello.Capabilities, string(capability))
		switch {
		case offered && slices.Contains(o.Allow, capability):
			effective = append(effective, capability)
		case offered:
			denied = append(denied, capability)
		case slices.Contains(o.Allow, capability):
			log.Warn("an allowed capability is not offered by the provider",
				"capability", string(capability))
		}
	}
	if len(denied) > 0 {
		log.Warn("the provider offers more than its allow option permits", "denied", denied)
	}
	c.info.Capabilities = effective
	c.conn = cn
	log.Info("external provider started", "program", clean(hello.Name, 100),
		"version", clean(hello.Version, 100), "protocol", hello.ProtocolVersion,
		"capabilities", effective)
	return c, nil
}

// require refuses an operation whose capability is not effective, before the provider sees it.
func (c *client) require(capability core.Capability) error {
	if !c.info.Has(capability) {
		return core.Unsupported(c.info, capability)
	}
	return nil
}

// Info implements core.Provider.
func (c *client) Info() core.ProviderInfo { return c.info }

type notifier struct{ *client }

// Notify implements core.NotificationProvider.
func (n *notifier) Notify(ctx context.Context, note core.Notification) error {
	subject := note.Subject.ExternalID
	if note.Subject.Container != "" {
		subject = note.Subject.Container + "#" + subject
	}
	_, err := n.call(ctx, protocol.MethodNotify, protocol.Notification{
		IdempotencyKey: note.IdempotencyKey, Project: note.Project, Subject: subject,
		Severity: string(note.Severity), Title: note.Title, Body: note.Body})
	return err
}

// clean makes a provider's text fit for a log line or a message: one line, bounded.
func clean(s string, limit int) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f }), " ")
	if len(s) > limit {
		s = strings.ToValidUTF8(s[:limit], "") + "…"
	}
	return s
}
