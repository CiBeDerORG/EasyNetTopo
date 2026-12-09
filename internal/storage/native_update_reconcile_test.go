package storage

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestCompleteNativeUpdatesBeforeScopesAndPreservesNewTasks(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "native-reconcile.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err := NewTaskStore(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	add := func(host, source, app, state string) Task {
		t.Helper()
		tasks, err := store.Enqueue(ctx, "github_actions", []TaskTarget{{HostID: host, SourceID: source, AppID: app, Action: "update"}})
		if err != nil {
			t.Fatal(err)
		}
		task := tasks[1]
		if state != "queued" {
			if err := store.SetState(ctx, task, "running", ""); err != nil {
				t.Fatal(err)
			}
			if state != "running" {
				if err := store.SetState(ctx, task, state, ""); err != nil {
					t.Fatal(err)
				}
			}
		}
		return task
	}
	first := add("A", NativeAgentSourceID, NativeAgentAppID, "interrupted")
	second := add("A", NativeAgentSourceID, NativeAgentAppID, "running")
	otherHost := add("B", NativeAgentSourceID, NativeAgentAppID, "running")
	otherApp := add("A", "git", "other", "running")
	queued := add("A", "git", "queued", "queued")
	stamp := time.Now().UTC().Add(-time.Minute)
	before := stamp.Add(-time.Second).Format(time.RFC3339Nano)
	for _, task := range []Task{first, second, otherHost, otherApp} {
		if _, err := db.db.ExecContext(ctx, "UPDATE execution_tasks SET started_at=? WHERE id=?", before, task.ID); err != nil {
			t.Fatal(err)
		}
	}
	// 第二个主机上的中断记录必须在无待执行任务时仍可被调度核对。
	if err := store.SetState(ctx, otherHost, "interrupted", ""); err != nil {
		t.Fatal(err)
	}
	hosts, err := store.PendingHosts(ctx)
	if err != nil || len(hosts) != 2 || hosts[1] != "B" {
		t.Fatalf("pending hosts: %v %v", hosts, err)
	}
	if n, err := store.CompleteNativeUpdatesBefore(ctx, "A", stamp); err != nil || n != 2 {
		t.Fatalf("completion count=%d err=%v", n, err)
	}
	for _, task := range []Task{first, second} {
		got, err := store.Get(ctx, task.ID)
		if err != nil || got.State != "succeeded" || got.FinishedAt != stamp.Format(time.RFC3339Nano) {
			t.Fatalf("task not reconciled: %+v %v", got, err)
		}
		parent, err := store.Get(ctx, task.ParentID)
		if err != nil || parent.State != "succeeded" {
			t.Fatalf("parent not reconciled: %+v %v", parent, err)
		}
		if err := store.SetState(ctx, task, "interrupted", "late worker"); !errors.Is(err, ErrTaskSuperseded) {
			t.Fatalf("late worker overwrote completed task: %v", err)
		}
	}
	for _, item := range []struct {
		task Task
		want string
	}{{otherHost, "interrupted"}, {otherApp, "running"}, {queued, "queued"}} {
		got, err := store.Get(ctx, item.task.ID)
		if err != nil || got.State != item.want {
			t.Fatalf("unrelated task changed: %+v %v", got, err)
		}
	}
	newer := add("A", NativeAgentSourceID, NativeAgentAppID, "running")
	if n, err := store.CompleteNativeUpdatesBefore(ctx, "A", stamp); err != nil || n != 0 {
		t.Fatalf("old marker completed newer task: %d %v", n, err)
	}
	got, err := store.Get(ctx, newer.ID)
	if err != nil || got.State != "running" {
		t.Fatalf("newer task changed: %+v %v", got, err)
	}
	if n, err := store.CompleteNativeUpdatesBefore(ctx, "A", time.Now().Add(time.Hour)); err != nil || n != 0 {
		t.Fatalf("future timestamp accepted: %d %v", n, err)
	}
}
