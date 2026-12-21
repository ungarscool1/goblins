package external

import (
	"context"
	"slices"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/sdk/protocol"
)

// tracker implements core.IssueTracker, for an allow-list of containers.
type tracker struct {
	*client
	containers []string
	agents     []string
}

// AllowedAgents implements core.AgentBoundary. It is the operator's, never the provider's.
func (t *tracker) AllowedAgents() []string { return t.agents }

// Serves implements core.ContainerScoped.
func (t *tracker) Serves(container string) bool { return slices.Contains(t.containers, container) }

func (t *tracker) check(container string) error {
	if !t.Serves(container) {
		return core.Errorf(core.KindForbidden, "external.tracker",
			"%q is not in the containers of provider %q", container, t.info.Name)
	}
	return nil
}

func wireRef(r core.IssueRef) protocol.IssueRef {
	return protocol.IssueRef{Container: r.Container, ID: r.ExternalID}
}

// GetIssue implements core.IssueTracker.
func (t *tracker) GetIssue(ctx context.Context, ref core.IssueRef) (core.Issue, error) {
	if err := t.check(ref.Container); err != nil {
		return core.Issue{}, err
	}
	in, err := get[protocol.Issue](ctx, t.client, protocol.MethodGetIssue,
		protocol.IssueParams{Issue: wireRef(ref)})
	if err != nil {
		return core.Issue{}, err
	}
	iss, err := issueFrom(in)
	if err == nil && iss.Ref != ref {
		err = errOtherIssue
	}
	if err != nil {
		return core.Issue{}, t.invalid(protocol.MethodGetIssue, err.Error())
	}
	return iss, nil
}

// ListIssues implements core.IssueTracker.
func (t *tracker) ListIssues(ctx context.Context, q core.IssueQuery) ([]core.Issue, error) {
	if err := t.check(q.Container); err != nil {
		return nil, err
	}
	in, _, err := getList[protocol.Issue](ctx, t.client, protocol.MethodListIssues,
		protocol.ListIssuesParams{Container: q.Container, UpdatedSince: q.UpdatedSince,
			OpenOnly: q.OpenOnly, Limit: q.Limit})
	if err != nil {
		return nil, err
	}
	out := make([]core.Issue, 0, len(in))
	for _, i := range in {
		iss, err := issueFrom(i)
		if err == nil && iss.Ref.Container != q.Container {
			err = errOtherIssue
		}
		if err != nil {
			return nil, t.invalid(protocol.MethodListIssues, err.Error())
		}
		out = append(out, iss)
	}
	if q.Limit > 0 && len(out) > q.Limit {
		out = out[:q.Limit]
	}
	return out, nil
}

// ListComments implements core.IssueTracker.
func (t *tracker) ListComments(ctx context.Context, ref core.IssueRef,
	since time.Time) ([]core.Comment, error) {
	if err := t.check(ref.Container); err != nil {
		return nil, err
	}
	in, _, err := getList[protocol.Comment](ctx, t.client, protocol.MethodListComments,
		protocol.ListCommentsParams{Issue: wireRef(ref), Since: since})
	if err != nil {
		return nil, err
	}
	out := make([]core.Comment, 0, len(in))
	for _, i := range in {
		c, err := commentFrom(i, ref)
		if err != nil {
			return nil, t.invalid(protocol.MethodListComments, err.Error())
		}
		out = append(out, c)
	}
	return out, nil
}

// PostComment implements core.IssueTracker.
func (t *tracker) PostComment(ctx context.Context, ref core.IssueRef,
	d core.CommentDraft) (core.Comment, error) {
	if err := t.require(core.CapTrackerCommentWrite); err != nil {
		return core.Comment{}, err
	}
	return t.comment(ctx, protocol.MethodPostComment, ref, protocol.CommentParams{
		Issue: wireRef(ref), IdempotencyKey: d.IdempotencyKey, Body: d.Body})
}

// UpdateComment implements core.IssueTracker.
func (t *tracker) UpdateComment(ctx context.Context, ref core.IssueRef, id string,
	d core.CommentDraft) (core.Comment, error) {
	if err := t.require(core.CapTrackerCommentEdit); err != nil {
		return core.Comment{}, err
	}
	return t.comment(ctx, protocol.MethodUpdateComment, ref, protocol.CommentParams{
		Issue: wireRef(ref), CommentID: id, IdempotencyKey: d.IdempotencyKey, Body: d.Body})
}

func (t *tracker) comment(ctx context.Context, method string, ref core.IssueRef,
	p protocol.CommentParams) (core.Comment, error) {
	if err := t.check(ref.Container); err != nil {
		return core.Comment{}, err
	}
	in, err := get[protocol.Comment](ctx, t.client, method, p)
	if err != nil {
		return core.Comment{}, err
	}
	c, err := commentFrom(in, ref)
	if err != nil {
		return core.Comment{}, t.invalid(method, err.Error())
	}
	return c, nil
}

// ActorPermission implements core.IssueTracker. A name it does not know counts as none.
func (t *tracker) ActorPermission(ctx context.Context, ref core.IssueRef,
	actor core.Actor) (core.Permission, error) {
	if err := t.require(core.CapTrackerPermissions); err != nil {
		return core.PermissionNone, err
	}
	if err := t.check(ref.Container); err != nil {
		return core.PermissionNone, err
	}
	res, err := get[protocol.PermissionResult](ctx, t.client, protocol.MethodActorPermission,
		protocol.PermissionParams{Issue: wireRef(ref), Actor: protocol.Actor{ID: actor.ID,
			Login: actor.Login, Type: string(actor.Type)}})
	if err != nil {
		return core.PermissionNone, err
	}
	return core.ParsePermission(res.Permission), nil
}

// SetLabels implements core.IssueTracker.
func (t *tracker) SetLabels(ctx context.Context, ref core.IssueRef, add, remove []string) error {
	if err := t.require(core.CapTrackerLabels); err != nil {
		return err
	}
	if err := t.check(ref.Container); err != nil {
		return err
	}
	_, err := t.call(ctx, protocol.MethodSetLabels, protocol.LabelsParams{Issue: wireRef(ref),
		Add: add, Remove: remove})
	return err
}

// Transition implements core.IssueTracker.
func (t *tracker) Transition(ctx context.Context, ref core.IssueRef, status string) error {
	if err := t.require(core.CapTrackerTransitions); err != nil {
		return err
	}
	if err := t.check(ref.Container); err != nil {
		return err
	}
	_, err := t.call(ctx, protocol.MethodTransition, protocol.TransitionParams{
		Issue: wireRef(ref), Status: status})
	return err
}
