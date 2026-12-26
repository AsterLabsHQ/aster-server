package workitem

import "time"

type SprintStatusSpan struct {
	EnteredAt time.Time
	ExitedAt  *time.Time
	Category  string
	Synthetic bool
}

type sprintCounts struct {
	scope      int
	done       int
	terminated int
	remaining  int
}

func (c *sprintCounts) change(category string, n int) {
	switch category {
	case "done":
		c.done += n
	case "terminated":
		c.terminated += n
	case "todo", "in_progress":
		c.remaining += n
	}
}

// Use UTC only for calendar arithmetic. A local day can be 23 or 25 hours.
func sprintDate(at time.Time, loc *time.Location) time.Time {
	y, m, d := at.In(loc).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// AddDailyTrend needs every visible stay in record and sequence order, before the detail limit.
func (report *SprintReport) AddDailyTrend(loc *time.Location, now time.Time, through *time.Time, entries []SprintScopeEntry, history map[string][]SprintStatusSpan) {
	trend := &SprintTrend{TimeZone: loc.String(), DailyTrend: []SprintReportDay{}}
	report.SprintTrend = trend
	if report.Sprint.StartedAt == nil {
		return
	}
	end := now
	if report.Sprint.CompletedAt != nil {
		end = *report.Sprint.CompletedAt
	}
	start := sprintDate(*report.Sprint.StartedAt, loc)
	day := func(at time.Time) int {
		return int((sprintDate(at, loc).Unix() - start.Unix()) / 86400)
	}
	last := day(end)
	if last < 0 {
		return
	}
	covered := 0
	if through != nil {
		at := through.UTC()
		if !at.Before(end) {
			at = end.UTC()
			trend.HistoryComplete = true
		}
		trend.CurrentThrough = &at
		// A pending change at midnight still leaves yesterday's closing counts valid.
		covered = day(at)
	}
	trend.DailyTrend = make([]SprintReportDay, last+1)
	// Range deltas avoid multiplying every stay and status change by the day count.
	deltas := make([]sprintCounts, last+1)
	var spans []SprintStatusSpan
	for i, entry := range entries {
		if i == 0 || entries[i-1].Item.ID != entry.Item.ID {
			spans = history[entry.Item.ID]
		}
		removed := entry.Item.RemovedAt
		if removed != nil && removed.Before(*report.Sprint.StartedAt) || !entry.Initial && entry.AddedAt.After(end) {
			continue
		}
		from := day(entry.AddedAt)
		if entry.Initial {
			from = 0
		} else if from >= 0 {
			trend.DailyTrend[from].Added++
		} else {
			from = 0
		}
		deltas[from].scope++
		until := covered
		if removed != nil && !removed.After(end) {
			to := day(*removed)
			trend.DailyTrend[to].Removed++
			deltas[to].scope--
			until = min(until, to)
		} else {
			// The live or frozen endpoint is authoritative even when the worker lags.
			category := entry.Item.StatusCategory
			if report.Sprint.State == SprintStateCompleted {
				if entry.FinalCategory == nil {
					category = ""
				} else {
					category = *entry.FinalCategory
				}
			}
			deltas[last].change(category, 1)
		}

		for from < until && len(spans) > 0 {
			span := spans[0]
			begin := max(from, day(span.EnteredAt))
			stop := until
			if len(spans) > 1 {
				stop = min(stop, day(spans[1].EnteredAt))
			}
			if begin < stop {
				if span.Synthetic {
					trend.HistoryComplete = false
				}
				exit := stop
				if span.ExitedAt != nil {
					exit = max(begin, min(stop, day(*span.ExitedAt)))
				}
				deltas[begin].change(span.Category, 1)
				deltas[exit].change(span.Category, -1)
				// Termination closes a span. Resumption opens the next one.
				deltas[exit].change("terminated", 1)
				deltas[stop].change("terminated", -1)
			}
			if stop == until {
				break
			}
			spans = spans[1:]
		}
	}

	var counts sprintCounts
	for i, delta := range deltas {
		counts.scope += delta.scope
		counts.done += delta.done
		counts.terminated += delta.terminated
		counts.remaining += delta.remaining
		point := &trend.DailyTrend[i]
		point.Date = start.AddDate(0, 0, i).Format(time.DateOnly)
		point.InScope = counts.scope
		if counts.done+counts.terminated+counts.remaining != counts.scope {
			trend.HistoryComplete = false
			continue
		}
		done, terminated, remaining := counts.done, counts.terminated, counts.remaining
		point.Done, point.Terminated, point.Remaining = &done, &terminated, &remaining
	}
}
