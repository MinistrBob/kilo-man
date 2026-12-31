package dispatch

import (
	"context"
	"fmt"
	"strings"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// statusPrefix names the labels of the status of a task on GitHub: status:ready, by which the
// task was issued, status:needs-human, which the dispatcher puts, and the labels put by hand,
// such as status:review. A task carries one of them at a time — the next status replaces the
// former one —, and the issue of a task that ended, done or unsuccessful, carries none.
const statusPrefix = "status:"

// otherStatusLabels names the labels of status the issue carries besides keep; a label of
// another kind — bug, enhancement — is not a status and stays out.
func otherStatusLabels(labels []string, keep string) []string {
	var others []string
	for _, label := range labels {
		if strings.HasPrefix(label, statusPrefix) && label != keep {
			others = append(others, label)
		}
	}
	return others
}

// toHumanLabel puts the label of the wait on the issue of the task and takes every other label
// of status off it: the issue shows the wait for the human alone, not the ready label the task
// was issued by or a label put by hand next to it. The label comes first, as before — while
// GitHub refuses, nothing is written —; then the labels of the issue are read and the other
// statuses leave. A refusal of any of the three requests comes back as the transition that is
// not saved, and the next step repeats them: the label is put idempotently, and a label that
// left already is no error to remove.
func (d *Dispatcher) toHumanLabel(ctx context.Context, task store.Task) error {
	const failed = "переход к ожиданию человека не сохранён, задача %d: %w"
	if err := d.github.AddLabels(ctx, d.config.Repo, task.Number, []string{store.LabelNeedsHuman}); err != nil {
		return fmt.Errorf(failed, task.ID, err)
	}
	labels, err := d.github.IssueLabels(ctx, d.config.Repo, task.Number)
	if err != nil {
		return fmt.Errorf(failed, task.ID, err)
	}
	if others := otherStatusLabels(labels, store.LabelNeedsHuman); len(others) > 0 {
		if err := d.github.RemoveLabels(ctx, d.config.Repo, task.Number, others); err != nil {
			return fmt.Errorf(failed, task.ID, err)
		}
	}
	return nil
}

// unlabel takes the label of the human off the issue of the task.
func (d *Dispatcher) unlabel(ctx context.Context, attempt store.Attempt) error {
	task, err := d.store.TaskByID(ctx, attempt.TaskID)
	if err != nil {
		return err
	}
	if err := d.github.RemoveLabels(ctx, d.config.Repo, task.Number, []string{store.LabelNeedsHuman}); err != nil {
		return fmt.Errorf("возврат из ожидания человека не сохранён, задача %d: %w", task.ID, err)
	}
	return nil
}

// clearStatus takes every label of status off the issue of a task whose attempt ended: the label
// of the wait as unlabel does — its request goes out even when the label is not there —, and
// then every other label of status the issue still carries, the ready label the task was issued
// by included. The issue of an ended task shows no status, so the lists by label and the panel
// do not show it as waiting. A refusal comes back as an error of the step, and the next step
// reads the issue again and goes on from what still stands.
func (d *Dispatcher) clearStatus(ctx context.Context, attempt store.Attempt) error {
	if err := d.unlabel(ctx, attempt); err != nil {
		return err
	}
	task, err := d.store.TaskByID(ctx, attempt.TaskID)
	if err != nil {
		return err
	}
	labels, err := d.github.IssueLabels(ctx, d.config.Repo, task.Number)
	if err != nil {
		return fmt.Errorf("снятие меток статуса не сохранено, задача %d: %w", task.ID, err)
	}
	if others := otherStatusLabels(labels, store.LabelNeedsHuman); len(others) > 0 {
		if err := d.github.RemoveLabels(ctx, d.config.Repo, task.Number, others); err != nil {
			return fmt.Errorf("снятие меток статуса не сохранено, задача %d: %w", task.ID, err)
		}
	}
	return nil
}
