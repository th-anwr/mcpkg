package pipeline

import (
	"context"
	"database/sql"
	"encoding/json"
	"github.com/mcpkg/mcpkg/internal/model"
	"github.com/mcpkg/mcpkg/internal/queue"
	"github.com/mcpkg/mcpkg/internal/store"
	"time"
)

// FinishJob runs hooks before taking the queue lock, then commits every DB
// result, review item, successor job and completion under the same lease.
func (r *Runner) FinishJob(ctx context.Context, j queue.Job, stage string, t *model.Tool, res Result, durationMs int, worker string) error {
	if res.Err != nil {
		return res.Err
	}
	if res.Decision == "" {
		res.Decision = Continue
	}
	records := []store.StageRecord{}
	for _, h := range r.Hooks {
		if !h.Config.Enabled || h.Config.After != stage {
			continue
		}
		hr := h.Run(ctx, t, stage, res)
		res.Decision = Strictest(res.Decision, hr.Decision)
		res.Notes = append(res.Notes, hr.Notes...)
		if hr.Review != "" && res.Review == "" {
			res.Review = hr.Review
		}
		records = append(records, store.StageRecord{ToolID: t.ID, Stage: "hook:" + h.Config.Name,
			Decision: string(hr.Decision), Notes: hr.Notes, Result: hr.Data, DurationMs: hr.DurationMs, Worker: worker})
	}
	if res.Decision == Stop {
		if res.Fields == nil {
			res.Fields = map[string]any{}
		}
		if _, ok := res.Fields["visibility"]; !ok && res.Fields["status"] == "blocked" {
			res.Fields["visibility"] = "hidden"
		}
	}
	record := res.Record
	if record == nil {
		record = res.Fields[stage]
	}
	records = append(records, store.StageRecord{ToolID: t.ID, Stage: stage, Decision: string(res.Decision),
		Notes: res.Notes, Result: record, Fields: res.Fields, DurationMs: durationMs, Worker: worker})
	finishCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return r.Queue.Commit(finishCtx, j, func(tx *sql.Tx) error {
		for _, record := range records {
			if err := r.Store.SaveStageTx(finishCtx, tx, record); err != nil {
				return err
			}
		}
		if res.Review != "" {
			b, err := json.Marshal(map[string]any{"stage": stage, "notes": res.Notes})
			if err != nil {
				return err
			}
			_, err = tx.ExecContext(finishCtx, `INSERT INTO review_queue(tool_id,reason,details) VALUES($1,$2,$3::jsonb)
				ON CONFLICT(tool_id,reason) WHERE state='open' DO NOTHING`, t.ID, res.Review, string(b))
			if err != nil {
				return err
			}
		}
		if next := r.NextStage(stage, res.Decision); next != "" {
			_, err := tx.ExecContext(finishCtx, `INSERT INTO jobs(stage,tool_id,run_after,priority) VALUES($1,$2,now(),$3)
				ON CONFLICT(stage,tool_id) WHERE state IN ('queued','running') DO NOTHING`, next, t.ID, Priority(t, res.Fields))
			if err != nil {
				return err
			}
		}
		return nil
	})
}
