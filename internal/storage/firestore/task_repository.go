package firestore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"flowlishapi/internal/core/domain"
	"flowlishapi/internal/core/ports"

	"cloud.google.com/go/firestore"
	"google.golang.org/api/iterator"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const TaskCollection = "generation_tasks"

type TaskRepository struct {
	client *firestore.Client
}

func NewTaskRepository(client *firestore.Client) (ports.TaskRepository, error) {
	if client == nil {
		return nil, errors.New("firestore client cannot be nil")
	}
	return &TaskRepository{client: client}, nil
}

func (r *TaskRepository) CreateTaskIfNotExists(ctx context.Context, task *domain.Task) (bool, error) {
	docID := fmt.Sprintf("%s_%s_%s", task.Level, task.DocID, task.SenseHash)
	docRef := r.client.Collection(TaskCollection).Doc(docID)
	var created bool

	err := r.client.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		doc, err := tx.Get(docRef)
		if err != nil && status.Code(err) != codes.NotFound {
			return fmt.Errorf("failed to check task existence: %w", err)
		}

		if doc.Exists() {
			created = false
			return nil
		}

		task.Status = domain.TaskStatusPending
		task.Attempts = 0
		now := time.Now().UTC()
		task.LastAttemptAt = &now

		created = true
		return tx.Set(docRef, task)
	})

	if err != nil {
		return false, fmt.Errorf("failed to create task %s: %w", docID, err)
	}
	return created, nil
}

// FetchAndLockTask finds one pending task and atomically locks it for processing.
func (r *TaskRepository) FetchAndLockTask(ctx context.Context) (*domain.Task, error) {
	var lockedTask *domain.Task

	query := r.client.Collection(TaskCollection).
		Where("status", "==", domain.TaskStatusPending).
		OrderBy("last_attempt_at", firestore.Asc). // prefer tasks that haven't been retried recently
		Limit(1)

	err := r.client.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		iter := tx.Documents(query)
		doc, err := iter.Next()
		if err == iterator.Done {
			return nil
		}
		if err != nil {
			return fmt.Errorf("failed to query for pending task: %w", err)
		}

		var task domain.Task
		if err := doc.DataTo(&task); err != nil {
			return fmt.Errorf("failed to parse task data: %w", err)
		}

		task.ID = doc.Ref.ID
		task.Status = domain.TaskStatusInProgress
		task.Attempts++
		now := time.Now().UTC()
		task.LastAttemptAt = &now

		if err := tx.Set(doc.Ref, task); err != nil {
			return fmt.Errorf("failed to lock task %s: %w", doc.Ref.ID, err)
		}

		lockedTask = &task
		return nil
	})

	if err != nil {
		return nil, err
	}

	return lockedTask, nil
}

// UpdateTask overwrites the stored task document.
func (r *TaskRepository) UpdateTask(ctx context.Context, task *domain.Task) error {
	docRef := r.client.Collection(TaskCollection).Doc(task.ID)
	if _, err := docRef.Set(ctx, task); err != nil {
		return fmt.Errorf("failed to update task %s: %w", task.ID, err)
	}
	return nil
}

// DeleteTask removes a task document after it completes successfully.
func (r *TaskRepository) DeleteTask(ctx context.Context, taskID string) error {
	docRef := r.client.Collection(TaskCollection).Doc(taskID)
	if _, err := docRef.Delete(ctx); err != nil {
		return fmt.Errorf("failed to delete task %s: %w", taskID, err)
	}
	return nil
}

// FailTaskAndUpdateStatus atomically records a failure and either re-queues the task or marks it permanently failed.
func (r *TaskRepository) FailTaskAndUpdateStatus(ctx context.Context, taskID string, reason string) error {
	const maxAttempts = 5
	docRef := r.client.Collection(TaskCollection).Doc(taskID)

	err := r.client.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		doc, err := tx.Get(docRef)
		if err != nil {
			return fmt.Errorf("failed to get task %s for failing: %w", taskID, err)
		}

		var task domain.Task
		if err := doc.DataTo(&task); err != nil {
			return fmt.Errorf("failed to parse task %s data for failing: %w", taskID, err)
		}

		if task.Attempts >= maxAttempts {
			slog.Error("Task failed permanently (max attempts reached)", "task_id", taskID)
			task.Status = domain.TaskStatusFailed
		} else {
			slog.Info("Task marked for retry", "task_id", taskID, "attempt_count", task.Attempts)
			task.Status = domain.TaskStatusPending
		}

		task.Error = reason
		now := time.Now().UTC()
		task.LastAttemptAt = &now

		return tx.Set(docRef, task)
	})

	if err != nil {
		return fmt.Errorf("transaction failed for FailTaskAndUpdateStatus %s: %w", taskID, err)
	}
	return nil
}
