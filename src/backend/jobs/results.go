package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"
	"typonamer/lookup/lookupinfo"
)

func Retryable(status string) bool {
	return status == "error" || status == "timeout" || status == "unknown"
}
func ValidStatus(status string) bool {
	return status == "registered" || status == "not_found" || Retryable(status)
}

// Results advances by input index and also bounds each page by encoded bytes.
func (s *Store) Results(ctx context.Context, id string, offset, limit int, includeRaw ...bool) (Page, error) {
	t, err := s.Get(ctx, id)
	if err != nil {
		return Page{}, err
	}
	return s.ReadPage(ctx, t, offset, limit, len(includeRaw) == 0 || includeRaw[0], nil)
}

func (s *Store) ReadPage(ctx context.Context, t Task, offset, limit int, raw bool, statuses []string) (Page, error) {
	if t.State == "completed" {
		if err := s.VerifyCompleted(ctx, t); err != nil {
			return Page{}, err
		}
	}
	return s.readSlots(ctx, t, offset, limit, raw, statuses, t.State == "completed")
}

func (s *Store) VerifyCompleted(ctx context.Context, t Task) error {
	pipe := s.Redis.Pipeline()
	names := pipe.LLen(ctx, s.key(t.ID, "input"))
	rows := pipe.HLen(ctx, s.key(t.ID, "results"))
	if _, err := pipe.Exec(ctx); err != nil {
		return err
	}
	if t.State != "completed" || t.Completed != t.Total || names.Val() != int64(t.Total) || rows.Val() != int64(t.Total) {
		return fmt.Errorf("%w: expected %d, counted %d, inputs %d, results %d", ErrInconsistent, t.Total, t.Completed, names.Val(), rows.Val())
	}
	return nil
}

// Permit recovery of an individually verified record even when other slots are missing.
func (s *Store) Result(ctx context.Context, id string, index int) (lookupinfo.QueryResult, error) {
	t, err := s.Get(ctx, id)
	if err != nil {
		return lookupinfo.QueryResult{}, err
	}
	p, err := s.readSlots(ctx, t, index, 1, true, nil, t.State == "completed")
	if err != nil {
		return lookupinfo.QueryResult{}, err
	}
	if len(p.Items) == 0 {
		return lookupinfo.QueryResult{}, ErrNotFound
	}
	return p.Items[0], nil
}

func (s *Store) readSlots(ctx context.Context, t Task, offset, limit int, raw bool, statuses []string, verifyInput bool) (Page, error) {
	p := Page{Items: []lookupinfo.QueryResult{}, Offset: offset, NextOffset: -1, Total: t.Total, Statuses: statuses}
	if offset < 0 || limit < 1 || limit > 1000 {
		return p, ErrInvalidRequest
	}
	scan := limit
	if len(statuses) > 0 {
		scan = 1000
		total := 0
		for _, status := range statuses {
			total += t.Counts[status]
		}
		p.MatchedTotal = &total
	}
	if offset >= t.Total {
		return p, nil
	}
	end := offset + min(scan, t.Total-offset)
	var names []string
	if verifyInput {
		var err error
		names, err = s.Redis.LRange(ctx, s.key(t.ID, "input"), int64(offset), int64(end-1)).Result()
		if err != nil {
			return p, err
		}
		if len(names) != end-offset {
			return p, ErrInconsistent
		}
	}
	const pageBudget = 8 * 1024 * 1024
	const recordLimit = 16 * 1024 * 1024
	maxRaw := recordLimit
	if !raw {
		maxRaw = 0
	} // large legacy evidence may still have a small summary
	used, scanned := 1024, 0
	started := time.Now()
	for base := offset; base < end; {
		if err := ctx.Err(); err != nil {
			return p, err
		}
		if len(statuses) > 0 && base > offset && (scanned >= 16<<20 || time.Since(started) > time.Second) {
			p.NextOffset = base
			return p, nil
		}
		vals, err := s.Redis.Eval(ctx, resultChunk, []string{s.key(t.ID, "results")}, base, min(base+100, end), pageBudget, maxRaw).Slice()
		if err != nil {
			return p, err
		}
		if len(vals) == 0 {
			return p, ErrInconsistent
		}
		for i, v := range vals {
			index := base + i
			if v == nil {
				if t.State == "completed" {
					return p, fmt.Errorf("%w: missing slot %d", ErrInconsistent, index)
				}
				continue
			}
			str, ok := v.(string)
			if !ok {
				if len(p.Items) == 0 {
					return p, ErrResultTooLarge
				}
				p.NextOffset = index
				return p, nil
			}
			scanned += len(str)
			data := []byte(str)
			var row lookupinfo.QueryResult
			if err := json.Unmarshal(data, &row); err != nil {
				return p, fmt.Errorf("%w: invalid slot %d", ErrInconsistent, index)
			}
			if verifyInput && (row.Order != index || row.Domain != names[index-offset] || !ValidStatus(row.Status)) {
				return p, fmt.Errorf("%w: mismatched slot %d", ErrInconsistent, index)
			}
			if len(statuses) > 0 && !slices.Contains(statuses, row.Status) {
				continue
			}
			if !raw {
				row.RawResponseAvailable = row.RawResponse != ""
				row.RawResponse = ""
				data, _ = json.Marshal(row)
			}
			if used+len(data) > pageBudget && len(p.Items) > 0 {
				p.NextOffset = index
				return p, nil
			}
			if len(data) > recordLimit {
				return p, ErrResultTooLarge
			}
			p.Items = append(p.Items, row)
			used += len(data)
			if len(p.Items) == limit {
				if index+1 < t.Total {
					p.NextOffset = index + 1
				}
				return p, nil
			}
		}
		base += len(vals)
	}
	if end < t.Total {
		p.NextOffset = end
	}
	return p, nil
}
