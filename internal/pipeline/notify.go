package pipeline

import (
	"context"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/scheduler"
	"github.com/ungarscool1/goblins/internal/workflow"
)

// notify tells the operator, or the log when nobody is configured to be told.
func (p *Pipeline) notify(ctx context.Context, jc scheduler.JobContext) (any, error) {
	pr, err := p.project(jc.Task.Project)
	if err != nil {
		return nil, err
	}
	payload, err := decodePayload[workflow.NotifyPayload](jc.Job)
	if err != nil {
		return nil, err
	}
	if pr.Notification == nil {
		p.Log.Info("operator notification", "project", pr.ID, "task", jc.Task.ID,
			"severity", payload.Severity, "title", payload.Title, "body", payload.Body)
		return struct{}{}, nil
	}
	return struct{}{}, pr.Notification.Notify(ctx, core.Notification{
		IdempotencyKey: jc.Job.IdempotencyKey, Project: pr.ID, Subject: jc.Task.Subject,
		Severity: payload.Severity, Title: payload.Title, Body: payload.Body})
}
