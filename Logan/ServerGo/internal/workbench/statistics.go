package workbench

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

const eventSource = " FROM wb_event FORCE INDEX (event_page) WHERE "

func (m *MySQLStore) statistics(ctx context.Context, f eventFilter, attempts, adaptive bool) (Record, error) {
	tx, err := m.reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	where, args := f.condition(m.namespace)
	source := eventSource + where
	result := Record{"runId": f.run, "filterHash": f.hash}
	if attempts {
		rows, err := tx.QueryContext(ctx, "SELECT attempt_id, COUNT(*)"+source+" GROUP BY attempt_id", args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		matches := map[string]int{}
		total := 0
		for rows.Next() {
			var id string
			var n int
			if err := rows.Scan(&id, &n); err != nil {
				return nil, err
			}
			matches[id] = n
			total += n
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		// Evaluate outcomes in chronological order across the entire authorized run.
		rows, err = tx.QueryContext(ctx, "SELECT payload"+eventSource+"namespace=? AND project_id=? AND run_id=? AND attempt_id<>'' ORDER BY page_key", m.namespace, f.project, f.run)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var groups attemptGroups
		for rows.Next() {
			var data []byte
			var ev Record
			if err := rows.Scan(&data); err != nil {
				return nil, err
			}
			if err := json.Unmarshal(data, &ev); err != nil {
				return nil, err
			}
			groups.add(ev)
		}
		summaries := groups.results()
		for _, a := range summaries {
			a["matchingEventCount"] = matches[str(a["pageAttemptId"])]
		}
		result["attempts"], result["total"], result["summaryScope"] = summaries, total, "entire_run"
		return result, rows.Err()
	}
	buckets := []Record{}
	total, unknown := 0, 0
	if !adaptive {
		rows, err := tx.QueryContext(ctx, "SELECT LEFT(page_key,12) AS minute_key,COUNT(*)"+source+" GROUP BY minute_key ORDER BY minute_key", args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var key string
			var n int
			if err := rows.Scan(&key, &n); err != nil {
				return nil, err
			}
			total += n
			if key[0] == '~' {
				unknown += n
				continue
			}
			t, err := time.Parse("200601021504", key)
			if err != nil {
				return nil, err
			}
			buckets = append(buckets, Record{"time": t.Format(time.RFC3339), "count": n})
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	} else {
		var lo, hi sql.NullString
		err = tx.QueryRowContext(ctx, "SELECT COUNT(*),COUNT(IF(page_key>='~',1,NULL)),MIN(IF(page_key<'~',LEFT(page_key,24),NULL)),MAX(IF(page_key<'~',LEFT(page_key,24),NULL))"+source, args...).Scan(&total, &unknown, &lo, &hi)
		if err != nil {
			return nil, err
		}
		if lo.Valid {
			first, err := time.Parse("20060102150405.000000000", lo.String)
			if err != nil {
				return nil, err
			}
			last, err := time.Parse("20060102150405.000000000", hi.String)
			if err != nil {
				return nil, err
			}
			result["rangeStart"], result["rangeEnd"] = first.Format(time.RFC3339Nano), last.Format(time.RFC3339Nano)
			var width int64
			buckets, width = histogramBins(first, last)
			// UTC key prefix, truncated to milliseconds before subtraction just like UnixMilli.
			const query = `SELECT (TIMESTAMPDIFF(MICROSECOND,?,STR_TO_DATE(LEFT(page_key,18),'%Y%m%d%H%i%s.%f')) DIV 1000) DIV ? AS bin,
 COUNT(*),SUM(event_level IN ('ERROR','FATAL')),SUBSTRING_INDEX(MIN(page_key),'/',-1)`
			rows, err := tx.QueryContext(ctx, query+source+" AND page_key<'~' GROUP BY bin", append([]any{first.Format("2006-01-02 15:04:05.000"), width}, args...)...)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			for rows.Next() {
				var i, n, failures int
				var id string
				if err := rows.Scan(&i, &n, &failures, &id); err != nil {
					return nil, err
				}
				if i < 0 || i >= len(buckets) {
					return nil, sql.ErrNoRows
				}
				buckets[i]["count"], buckets[i]["errors"], buckets[i]["firstEventId"] = n, failures, id
			}
			if err := rows.Err(); err != nil {
				return nil, err
			}
		}
	}
	result["buckets"], result["total"], result["unknownTime"] = buckets, total, unknown
	return result, nil
}
