package repository

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
	"logan/servergo/internal/maintenance"
)

var errDetailCandidateChanged = errors.New("detail retention candidate changed")

// PruneDetails invalidates only parsed caches. Source rows and object ownership
// remain intact. A subsequent task-level query creates a fresh durable job.
// The source update_time is advanced atomically when status becomes analyzed.
// For legacy sources it is a conservative last-update retention clock.
func (r *Maintenance) PruneDetails(ctx context.Context, l maintenance.Lease, rawCutoff, detailCutoff int64, batch int, scope string) (int, error) {
	if err := r.checkScope(scope); err != nil {
		return 0, err
	}
	if detailCutoff < rawCutoff {
		return 0, errors.New("invalid detail retention cutoff")
	}
	var removed int
	var failure error
	for i, kind := range []string{"native", "web"} {
		remaining := 10 * time.Second
		if deadline, ok := ctx.Deadline(); ok {
			remaining = time.Until(deadline)
		}
		kindCtx, cancel := context.WithTimeout(ctx, max(time.Millisecond, remaining/time.Duration(2-i)))
		n, err := r.pruneDetailsKind(kindCtx, l, kind, rawCutoff, detailCutoff, batch)
		cancel()
		removed += n
		failure = errors.Join(failure, err)
		if ctx.Err() != nil {
			return removed, errors.Join(failure, ctx.Err())
		}
	}
	return removed, failure
}

func (r *Maintenance) pruneDetailsKind(ctx context.Context, l maintenance.Lease, kind string, rawCutoff, detailCutoff int64, batch int) (int, error) {
	table, detail := "logan_task", "logan_log_detail"
	if kind == "web" {
		table, detail = "web_task", "web_detail"
	}
	const expired = "status=1 AND add_time>=? AND update_time<FROM_UNIXTIME(? / 1000)"
	var ids []int64
	if err := r.db.WithContext(ctx).Raw("SELECT id FROM "+table+" WHERE "+expired+" ORDER BY update_time,id LIMIT ?", rawCutoff, detailCutoff, boundedBatch(batch)).Scan(&ids).Error; err != nil {
		return 0, err
	}
	removed := 0
	for _, id := range ids {
		var invalidated bool
		err := r.transaction(ctx, l, func(tx *gorm.DB) error {
			// Use the same job-then-source lock order as Ensure and publication.
			if err := tx.Exec("INSERT INTO logan_processing_job(kind,task_id,created_at,updated_at) VALUES (?,?,"+webNow+","+webNow+") ON DUPLICATE KEY UPDATE task_id=task_id", kind, id).Error; err != nil {
				return err
			}
			var job struct{ Active int }
			if err := tx.Raw("SELECT (state='running' AND lease_until>"+webNow+") AS active FROM logan_processing_job WHERE kind=? AND task_id=? FOR UPDATE", kind, id).Scan(&job).Error; err != nil {
				return err
			}
			if job.Active != 0 {
				return nil
			}
			var source int64
			q := tx.Raw("SELECT id FROM "+table+" WHERE id=? AND "+expired+" FOR UPDATE", id, rawCutoff, detailCutoff).Scan(&source)
			if q.Error != nil {
				return q.Error
			}
			if q.RowsAffected != 1 {
				// Roll back a possibly inserted placeholder when the source changed.
				return errDetailCandidateChanged
			}
			if err := clearPublicationDetails(tx, detail, id); err != nil {
				return err
			}
			if err := tx.Exec("UPDATE "+table+" SET status=0 WHERE id=?", id).Error; err != nil {
				return err
			}
			// Never enqueue here: cache eviction must not trigger eager rebuild.
			if err := tx.Exec("DELETE FROM logan_processing_job WHERE kind=? AND task_id=?", kind, id).Error; err != nil {
				return err
			}
			invalidated = true
			return nil
		})
		if errors.Is(err, errDetailCandidateChanged) {
			continue
		}
		if err != nil {
			return removed, err
		}
		if invalidated {
			removed++
		}
	}
	return removed, nil
}
