package app

import (
	"context"
	"fmt"
	"log/slog"

	"flowlishapi/internal/core/domain"
	"flowlishapi/internal/core/ports"
)

type TaskServiceImpl struct {
	dictRepo ports.DictionaryRepository
	taskRepo ports.TaskRepository
}

func NewTaskService(dictRepo ports.DictionaryRepository, taskRepo ports.TaskRepository) ports.TaskService {
	return &TaskServiceImpl{
		dictRepo: dictRepo,
		taskRepo: taskRepo,
	}
}

func (s *TaskServiceImpl) PopulateQueue(ctx context.Context) (int, error) {
	slog.Info("Starting to populate generation queue...")
	totalTasksCreated := 0
	const minDialoguesPerSense = 2

	for _, level := range domain.AllLevels {
		words, err := s.dictRepo.GetWordsByLevel(ctx, level.String())
		if err != nil {
			return 0, fmt.Errorf("failed to get words for level %s: %w", level, err)
		}

		slog.Info("Scanning level...", "level", level, "words_found", len(words))

		for _, word := range words {
			for _, sense := range word.Senses {
				if len(sense.GeneratedContents) >= minDialoguesPerSense {
					continue
				}

				task := &domain.Task{
					Level:     level.String(),
					DocID:     word.DocID,
					Word:      word.Text,
					SenseHash: sense.Hash,
				}

				created, err := s.taskRepo.CreateTaskIfNotExists(ctx, task)
				if err != nil {
					slog.Error("Failed to create/check task", "word", word.Text, "hash", sense.Hash, "error", err)
					continue
				}
				if created {
					totalTasksCreated++
				}
			}
		}
	}

	slog.Info("Queue population finished.", "tasks_actually_created", totalTasksCreated)
	return totalTasksCreated, nil
}

func (s *TaskServiceImpl) FetchAndLockTask(ctx context.Context) (*domain.Task, error) {
	return s.taskRepo.FetchAndLockTask(ctx)
}

func (s *TaskServiceImpl) CompleteTask(ctx context.Context, taskID string) error {
	return s.taskRepo.DeleteTask(ctx, taskID)
}

func (s *TaskServiceImpl) FailTask(ctx context.Context, taskID string, reason string) error {
	return s.taskRepo.FailTaskAndUpdateStatus(ctx, taskID, reason)
}
