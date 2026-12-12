package storage

import (
	"context"
	"time"
)

const nativeUpdateCompletedMessage = "已由后续 Agent 更新完成（宿主机更新时间核实）"

// NativeUpdateNeedsReconcile 使已中断的原生 Agent 更新也能自动恢复，不解除其他服务的安全阻塞。
func (s *TaskStore) NativeUpdateNeedsReconcile(ctx context.Context, hostID string) (bool, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM execution_tasks
		WHERE type='application' AND host_id=? AND source_id=? AND app_id=? AND action IN ('update','force-update')
		AND state IN ('running','interrupted')`, hostID, NativeAgentSourceID, NativeAgentAppID).Scan(&count)
	return count > 0, err
}

// CompleteNativeUpdatesBefore 仅核销同一主机、同一原生 Agent 服务的历史执行中或中断更新。
// 比较真实时间而非 RFC3339 字符串；不重发任务、不改其他应用和新排队任务。
func (s *TaskStore) CompleteNativeUpdatesBefore(ctx context.Context, hostID string, completed time.Time) (int, error) {
	if completed.IsZero() || completed.After(time.Now()) {
		return 0, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT id,parent_id,created_at,started_at FROM execution_tasks
		WHERE type='application' AND host_id=? AND source_id=? AND app_id=? AND action IN ('update','force-update')
		AND state IN ('running','interrupted')`, hostID, NativeAgentSourceID, NativeAgentAppID)
	if err != nil {
		return 0, err
	}
	type candidate struct {
		id, parent string
	}
	var eligible []candidate
	for rows.Next() {
		var c candidate
		var created, started string
		if err := rows.Scan(&c.id, &c.parent, &created, &started); err != nil {
			rows.Close()
			return 0, err
		}
		if started == "" {
			started = created
		}
		begin, err := time.Parse(time.RFC3339Nano, started)
		if err == nil && completed.After(begin) {
			eligible = append(eligible, c)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, err
	}
	parents := make(map[string]bool)
	count := 0
	stamp := completed.UTC().Format(time.RFC3339Nano)
	for _, c := range eligible {
		result, err := tx.ExecContext(ctx, `UPDATE execution_tasks SET state='succeeded',message=?,finished_at=?
			WHERE id=? AND state IN ('running','interrupted')`, nativeUpdateCompletedMessage, stamp, c.id)
		if err != nil {
			return 0, err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return 0, err
		}
		if n == 1 {
			count++
			parents[c.parent] = true
		}
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for parent := range parents {
		if err := updateParentSummary(ctx, tx, parent, now); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return count, nil
}
