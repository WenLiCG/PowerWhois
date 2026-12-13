package jobs

import (
	"context"
	"fmt"
	"maps"
	"os"
	"strconv"
	"testing"

	"github.com/redis/go-redis/v9"
)

// Opt in only against an isolated, quiescent restore. Do not call Run, ImportLegacy or save.
func TestPreflightBackup(t *testing.T) {
	addr := os.Getenv("POWERWHOIS_PREFLIGHT_ADDR")
	if addr == "" {
		t.Skip("set POWERWHOIS_PREFLIGHT_ADDR to check a restored Redis copy")
	}
	db := 0
	if value := os.Getenv("REDIS_DB"); value != "" {
		var err error
		if db, err = strconv.Atoi(value); err != nil || db < 0 {
			t.Fatal("invalid REDIS_DB")
		}
	}
	r := redis.NewClient(&redis.Options{Addr: addr, DB: db, Password: os.Getenv("REDIS_PASSWORD")})
	defer r.Close()
	checkBackup(t, New(r, "powerwhois:v1:"))
}

func checkBackup(t *testing.T, s *Store) {
	ctx := context.Background()
	queued, err := s.Redis.ZRange(ctx, s.Prefix+"queued", 0, -1).Result()
	if err != nil {
		t.Fatal(err)
	}
	pending := make(map[string]bool, len(queued))
	for _, id := range queued {
		pending[id] = true
	}
	checked := 0
	for off := 0; off >= 0; {
		page, err := s.ListPage(ctx, off, 100)
		if err != nil {
			t.Fatalf("history offset %d: %v", off, err)
		}
		for _, w := range page.Warnings {
			t.Errorf("task %s: %s", w.ID, w.Code)
		}
		for _, task := range page.Items {
			if (task.State == "queued") != pending[task.ID] {
				t.Errorf("task %s: queue/state mismatch", task.ID)
			}
			delete(pending, task.ID)
			if err := verifyBackupTask(ctx, s, task); err != nil {
				t.Errorf("task %s: %v", task.ID, err)
			}
			checked++
		}
		off = page.NextOffset
	}
	for id := range pending {
		t.Errorf("task %s: orphan queue member", id)
	}
	t.Logf("checked %d task(s)", checked)
}

func verifyBackupTask(ctx context.Context, s *Store, task Task) error {
	switch task.State {
	case "queued", "running", "paused", "completed", "canceled", "failed":
	default:
		return fmt.Errorf("invalid state")
	}
	names, err := s.Redis.LLen(ctx, s.key(task.ID, "input")).Result()
	if err != nil {
		return err
	}
	rows, err := s.Redis.HLen(ctx, s.key(task.ID, "results")).Result()
	if err != nil {
		return err
	}
	if int(names) != task.Total || int(rows) != task.Completed || task.Completed > task.Total || task.State == "completed" && task.Total != task.Completed {
		return ErrInconsistent
	}
	counts := map[string]int{}
	for off := 0; off >= 0; {
		p, err := s.readSlots(ctx, task, off, 1000, false, nil, true)
		if err != nil {
			return fmt.Errorf("offset %d: %w", off, err)
		}
		for _, row := range p.Items {
			counts[row.Status]++
		}
		off = p.NextOffset
	}
	if !maps.Equal(counts, task.Counts) {
		return fmt.Errorf("result/status count mismatch")
	}
	return nil
}
