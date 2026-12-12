package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Task 是 EasyNetTopo 的调度记录，不是远程 Agent 自己的任务 ID。
type Task struct {
	ID       string `json:"id"`
	ParentID string `json:"parent_id,omitempty"`
	Type     string `json:"type"`
	HostID   string `json:"host_id"`
	SourceID string `json:"source_id,omitempty"`
	AppID    string `json:"app_id,omitempty"`
	Revision string `json:"revision,omitempty"`
	// 仅在当前下发请求收到匹配的受理回执后保存，用于重启后继续核对同一包。
	AcceptedBundleSHA256 string `json:"-"`
	Action               string `json:"action"`
	TriggerSource        string `json:"trigger_source"`
	State                string `json:"state"`
	Message              string `json:"message,omitempty"`
	CreatedAt            string `json:"created_at"`
	StartedAt            string `json:"started_at,omitempty"`
	FinishedAt           string `json:"finished_at,omitempty"`
}

type TaskTarget struct {
	HostID   string
	SourceID string
	AppID    string
	Revision string
	Action   string
}

// Native Agent 使用保留的目标标识，复用现有主机/应用任务表和串行队列。
// 这不是应用源 ID，也不通过 Git 应用清单执行。
const NativeAgentSourceID = "native"
const NativeAgentAppID = "easyhostagent"

type TaskStore struct{ db *sql.DB }

var ErrTaskSuperseded = errors.New("任务已被更新任务替代")

func NewTaskStore(ctx context.Context, store *Store) (*TaskStore, error) {
	if _, err := store.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS execution_tasks (
		id TEXT PRIMARY KEY,
		parent_id TEXT NOT NULL DEFAULT '',
		type TEXT NOT NULL CHECK(type IN ('host','application')),
		host_id TEXT NOT NULL,
		source_id TEXT NOT NULL DEFAULT '',
		app_id TEXT NOT NULL DEFAULT '',
		action TEXT NOT NULL,
		trigger_source TEXT NOT NULL,
		state TEXT NOT NULL CHECK(state IN ('queued','preparing','running','succeeded','failed','interrupted','cancelled')),
		revision TEXT NOT NULL DEFAULT '',
		accepted_bundle_sha256 TEXT NOT NULL DEFAULT '',
		message TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL,
		started_at TEXT NOT NULL DEFAULT '',
		finished_at TEXT NOT NULL DEFAULT ''
	)`); err != nil {
		return nil, fmt.Errorf("初始化任务表: %w", err)
	}
	if err := migrateTaskCancellationState(ctx, store.db); err != nil {
		return nil, fmt.Errorf("迁移任务取消状态: %w", err)
	}
	if err := migrateUpdateTaskMetadata(ctx, store.db); err != nil {
		return nil, fmt.Errorf("迁移应用更新任务: %w", err)
	}
	for _, query := range []string{
		`CREATE INDEX IF NOT EXISTS idx_execution_tasks_queue ON execution_tasks(host_id,type,state,created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_execution_tasks_parent ON execution_tasks(parent_id)`,
	} {
		if _, err := store.db.ExecContext(ctx, query); err != nil {
			return nil, fmt.Errorf("初始化任务索引: %w", err)
		}
	}
	// 旧版本在同批还有待执行子任务时，会把已经阻塞的主机任务保留为 running。
	if _, err := store.db.ExecContext(ctx, `UPDATE execution_tasks SET state='interrupted'
		WHERE type='host' AND state='running' AND EXISTS (
			SELECT 1 FROM execution_tasks child WHERE child.parent_id=execution_tasks.id AND child.state='interrupted'
		)`); err != nil {
		return nil, fmt.Errorf("恢复中断的主机任务状态: %w", err)
	}
	return &TaskStore{db: store.db}, nil
}

// 旧版本任务表的 CHECK 约束不包含 cancelled；SQLite 需要重建表才能扩展状态集合。
func migrateTaskCancellationState(ctx context.Context, db *sql.DB) error {
	var schema string
	if err := db.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type='table' AND name='execution_tasks'`).Scan(&schema); err != nil {
		return err
	}
	if strings.Contains(schema, "'cancelled'") {
		return nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `ALTER TABLE execution_tasks RENAME TO execution_tasks_legacy`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE execution_tasks (
		id TEXT PRIMARY KEY,
		parent_id TEXT NOT NULL DEFAULT '',
		type TEXT NOT NULL CHECK(type IN ('host','application')),
		host_id TEXT NOT NULL,
		source_id TEXT NOT NULL DEFAULT '',
		app_id TEXT NOT NULL DEFAULT '',
		action TEXT NOT NULL,
		trigger_source TEXT NOT NULL,
		state TEXT NOT NULL CHECK(state IN ('queued','preparing','running','succeeded','failed','interrupted','cancelled')),
		message TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL,
		started_at TEXT NOT NULL DEFAULT '',
		finished_at TEXT NOT NULL DEFAULT ''
	)`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO execution_tasks
		(id,parent_id,type,host_id,source_id,app_id,action,trigger_source,state,message,created_at,started_at,finished_at)
		SELECT id,parent_id,type,host_id,source_id,app_id,action,trigger_source,state,message,created_at,started_at,finished_at
		FROM execution_tasks_legacy`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DROP TABLE execution_tasks_legacy`); err != nil {
		return err
	}
	return tx.Commit()
}

func migrateUpdateTaskMetadata(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var hasRevision, hasReceipt bool
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FILTER (WHERE name='revision'),
		COUNT(*) FILTER (WHERE name='accepted_bundle_sha256') FROM pragma_table_info('execution_tasks')`).Scan(&hasRevision, &hasReceipt); err != nil {
		return err
	}
	if !hasReceipt {
		if _, err := tx.ExecContext(ctx, "ALTER TABLE execution_tasks ADD COLUMN accepted_bundle_sha256 TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	if hasRevision {
		return tx.Commit()
	}
	if _, err := tx.ExecContext(ctx, "ALTER TABLE execution_tasks ADD COLUMN revision TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	// 老任务只保存了触发来源，无法区分手动更新与同名 Hook，也无法找回当时选定的版本。
	// 仅关闭尚未发出命令的此类应用更新，正在执行的任务继续按原方式核对远端结果。
	now := time.Now().UTC().Format(time.RFC3339Nano)
	rows, err := tx.QueryContext(ctx, `UPDATE execution_tasks SET state='failed',finished_at=?,
		message='旧任务未保存确认的 Git 版本，请重新提交更新'
		WHERE type='application' AND trigger_source='manual' AND state IN ('queued','preparing')
		  AND NOT (source_id=? AND app_id=?) RETURNING parent_id`, now, NativeAgentSourceID, NativeAgentAppID)
	if err != nil {
		return err
	}
	parents := make(map[string]bool)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		parents[id] = true
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for id := range parents {
		if err := updateParentSummary(ctx, tx, id, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Enqueue 原子地保存主机父任务及其全部应用子任务。
// 不联系远端主机，即使主机暂时离线也能立即返回。
func (s *TaskStore) Enqueue(ctx context.Context, trigger string, targets []TaskTarget) ([]Task, error) {
	if trigger == "" || len(targets) == 0 || len(targets) > 64 {
		return nil, errors.New("任务来源或目标数量无效")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	parents := make(map[string]string)
	result := make([]Task, 0, len(targets)*2)
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	insert := func(t Task) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO execution_tasks
			(id,parent_id,type,host_id,source_id,app_id,revision,action,trigger_source,state,message,created_at,started_at,finished_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			t.ID, t.ParentID, t.Type, t.HostID, t.SourceID, t.AppID, t.Revision, t.Action,
			t.TriggerSource, t.State, t.Message, t.CreatedAt, t.StartedAt, t.FinishedAt)
		return err
	}
	seen := make(map[string]bool)
	for _, target := range targets {
		validAction := target.Action == "update" ||
			(target.SourceID == NativeAgentSourceID && target.AppID == NativeAgentAppID && target.Action == "force-update")
		if target.HostID == "" || target.SourceID == "" || target.AppID == "" || !validAction {
			return nil, errors.New("不支持的任务目标")
		}
		key := target.HostID + "|" + target.SourceID + "|" + target.AppID
		if seen[key] {
			continue
		}
		seen[key] = true
		if err := cancelSupersededTasks(ctx, tx, target, stamp); err != nil {
			return nil, fmt.Errorf("取消同一应用的旧更新任务: %w", err)
		}
		parentID, ok := parents[target.HostID]
		if !ok {
			id, e := uuid()
			if e != nil {
				return nil, e
			}
			parentID = "HT-" + id
			parents[target.HostID] = parentID
			parent := Task{ID: parentID, Type: "host", HostID: target.HostID, Action: "update",
				TriggerSource: trigger, State: "queued", CreatedAt: stamp}
			if e := insert(parent); e != nil {
				return nil, e
			}
			result = append(result, parent)
		}
		id, e := uuid()
		if e != nil {
			return nil, e
		}
		task := Task{ID: "AT-" + id, ParentID: parentID, Type: "application", HostID: target.HostID,
			SourceID: target.SourceID, AppID: target.AppID, Revision: target.Revision, Action: target.Action,
			TriggerSource: trigger, State: "queued", CreatedAt: stamp}
		if e := insert(task); e != nil {
			return nil, e
		}
		result = append(result, task)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}

const taskColumns = "id,parent_id,type,host_id,source_id,app_id,revision,accepted_bundle_sha256,action,trigger_source,state,message,created_at,started_at,finished_at"

func scanTask(row interface{ Scan(...any) error }) (Task, error) {
	var t Task
	err := row.Scan(&t.ID, &t.ParentID, &t.Type, &t.HostID, &t.SourceID, &t.AppID, &t.Revision, &t.AcceptedBundleSHA256,
		&t.Action, &t.TriggerSource, &t.State, &t.Message, &t.CreatedAt, &t.StartedAt, &t.FinishedAt)
	return t, err
}

// ListLatest 包括最近完成记录与全部待执行任务，供 UI 查找当前任务与最近执行时间。
func (s *TaskStore) ListLatest(ctx context.Context) ([]Task, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+taskColumns+" FROM execution_tasks ORDER BY rowid DESC LIMIT 2000")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]Task, 0)
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, t)
	}
	return result, rows.Err()
}

func (s *TaskStore) PendingHosts(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT host_id FROM execution_tasks
		WHERE type='application' AND (state IN ('queued','preparing','running')
		OR (state='interrupted' AND source_id=? AND app_id=? AND action IN ('update','force-update')))
		ORDER BY host_id`, NativeAgentSourceID, NativeAgentAppID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var hosts []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		hosts = append(hosts, id)
	}
	return hosts, rows.Err()
}

// Next 优先恢复主机正在执行的任务，再按入队顺序执行其余任务。
// 如果存在中断任务，必须先人工核对，不能执行后续变更。
func (s *TaskStore) Next(ctx context.Context, hostID string) (Task, bool, error) {
	var interrupted int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM execution_tasks
		WHERE host_id=? AND type='application' AND state='interrupted'`, hostID).Scan(&interrupted); err != nil {
		return Task{}, false, err
	}
	if interrupted > 0 {
		return Task{}, false, nil
	}
	row := s.db.QueryRowContext(ctx, "SELECT "+taskColumns+` FROM execution_tasks
		WHERE host_id=? AND type='application' AND state IN ('queued','preparing','running')
		ORDER BY CASE WHEN state='running' THEN 0 WHEN state='preparing' THEN 1 ELSE 2 END, rowid LIMIT 1`, hostID)
	task, err := scanTask(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Task{}, false, nil
	}
	return task, err == nil, err
}

// SetState 与父任务的汇总状态在同一事务提交。
func (s *TaskStore) SetState(ctx context.Context, task Task, state, message string) error {
	if task.Type != "application" {
		return errors.New("只能直接更新应用任务")
	}
	switch state {
	case "queued", "preparing", "running", "succeeded", "failed", "interrupted", "cancelled":
	default:
		return errors.New("未知任务状态")
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	finished := state == "succeeded" || state == "failed" || state == "interrupted" || state == "cancelled"
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	finishAt := ""
	if finished {
		finishAt = now
	}
	result, err := tx.ExecContext(ctx, `UPDATE execution_tasks SET state=?, message=?, accepted_bundle_sha256=?,
		started_at=CASE WHEN started_at='' AND ? IN ('preparing','running') THEN ? ELSE started_at END,
		finished_at=CASE WHEN ?='' THEN '' ELSE ? END WHERE id=? AND state!='cancelled'
		AND NOT (state='succeeded' AND message=?)`,
		state, message, task.AcceptedBundleSHA256, state, now, finishAt, finishAt, task.ID, nativeUpdateCompletedMessage)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		var current, currentMessage string
		if err := tx.QueryRowContext(ctx, `SELECT state, message FROM execution_tasks WHERE id=?`, task.ID).Scan(&current, &currentMessage); err != nil {
			return err
		}
		if current == "cancelled" || (current == "succeeded" && currentMessage == nativeUpdateCompletedMessage) {
			return ErrTaskSuperseded
		}
		return errors.New("任务状态已变化，拒绝覆盖")
	}
	if err := updateParentSummary(ctx, tx, task.ParentID, now); err != nil {
		return err
	}
	return tx.Commit()
}

// 更新任务父记录的汇总状态；cancelled 子任务也属于已结束任务。
func updateParentSummary(ctx context.Context, tx *sql.Tx, parentID, now string) error {
	var total, done, failures, interruptions, cancellations, active int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*),
		COALESCE(SUM(CASE WHEN state IN ('succeeded','failed','interrupted','cancelled') THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN state='failed' THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN state='interrupted' THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN state='cancelled' THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN state IN ('running','preparing') THEN 1 ELSE 0 END),0)
		FROM execution_tasks WHERE parent_id=?`, parentID).
		Scan(&total, &done, &failures, &interruptions, &cancellations, &active)
	if err != nil {
		return err
	}
	if total == 0 {
		return nil
	}
	parentState, parentFinished := "queued", ""
	switch {
	case interruptions > 0:
		parentState = "interrupted"
	case done == total:
		parentState = "succeeded"
		if failures > 0 {
			parentState = "failed"
		} else if cancellations > 0 {
			parentState = "cancelled"
		}
	case active > 0 || done > 0:
		parentState = "running"
	}
	if done == total {
		parentFinished = now
	}
	_, err = tx.ExecContext(ctx, `UPDATE execution_tasks SET state=?,
		started_at=CASE WHEN started_at='' AND ?='running' THEN ? ELSE started_at END,
		finished_at=? WHERE id=?`,
		parentState, parentState, now, parentFinished, parentID)
	return err
}

// 新任务只替换同一主机、同一应用源和 app_id 的更新任务。
// 普通更新保留 interrupted 安全阻塞；原生 Agent force-update 会先取消旧远端任务，再解除其阻塞。
func cancelSupersededTasks(ctx context.Context, tx *sql.Tx, target TaskTarget, now string) error {
	nativeAgent := target.SourceID == NativeAgentSourceID && target.AppID == NativeAgentAppID
	actionFilter := "action=?"
	states := "'queued','preparing','running'"
	args := []any{target.HostID, target.SourceID, target.AppID, target.Action}
	if nativeAgent {
		// 原生 Agent 的普通/强制更新属于同一维护任务；强制更新还可以
		// 取代 interrupted 记录，因为它会在远端停止旧 systemd/launchd 任务。
		actionFilter = "action IN ('update','force-update')"
		args = []any{target.HostID, target.SourceID, target.AppID}
		if target.Action == "force-update" {
			states += ",'interrupted'"
		}
	}
	query := fmt.Sprintf(`SELECT DISTINCT parent_id FROM execution_tasks
		WHERE type='application' AND host_id=? AND source_id=? AND app_id=? AND %s
		AND state IN (%s)`, actionFilter, states)
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	parentIDs := make([]string, 0)
	seen := make(map[string]bool)
	for rows.Next() {
		var parentID string
		if err := rows.Scan(&parentID); err != nil {
			rows.Close()
			return err
		}
		if parentID != "" && !seen[parentID] {
			seen[parentID] = true
			parentIDs = append(parentIDs, parentID)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if len(parentIDs) == 0 {
		return nil
	}
	updateQuery := fmt.Sprintf(`UPDATE execution_tasks
		SET state='cancelled', message='已被更新任务替代', finished_at=?
		WHERE type='application' AND host_id=? AND source_id=? AND app_id=? AND %s
		AND state IN (%s)`, actionFilter, states)
	updateArgs := []any{now, target.HostID, target.SourceID, target.AppID}
	if !nativeAgent {
		updateArgs = append(updateArgs, target.Action)
	}
	if _, err := tx.ExecContext(ctx, updateQuery, updateArgs...); err != nil {
		return err
	}
	for _, parentID := range parentIDs {
		if err := updateParentSummary(ctx, tx, parentID, now); err != nil {
			return err
		}
	}
	return nil
}

// RecoverPreparation 仅回滚尚未向 Agent 发出更新命令的准备阶段。
func (s *TaskStore) RecoverPreparation(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE execution_tasks SET state='queued',message='服务重启后重新准备'
		WHERE type='application' AND state='preparing'`)
	return err
}

func (s *TaskStore) Get(ctx context.Context, id string) (Task, error) {
	return scanTask(s.db.QueryRowContext(ctx, "SELECT "+taskColumns+" FROM execution_tasks WHERE id=?", id))
}

// ResolveInterrupted 仅在管理员确认后把无法判定的远端任务关闭为失败。
// 它不把未确认的部署伪造成成功；后续排队任务才可恢复。
func (s *TaskStore) ResolveInterrupted(ctx context.Context, id string) error {
	task, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	if task.Type != "application" || task.State != "interrupted" {
		return errors.New("只有中断的应用任务可以人工关闭")
	}
	return s.SetState(ctx, task, "failed", "管理员确认远端已停止，关闭中断任务（未证明更新成功）")
}
