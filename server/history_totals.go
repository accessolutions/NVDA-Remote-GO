package server

import (
	"database/sql"
	"sort"
	"time"
)

// The history pages show totals by day, month and year. A period which is over
// no longer changes, so its totals are computed once and stored: the pages then
// only read the raw data of the current day, however long the history is.

const (
	// Connections of a finished period may still be waiting to be written.
	historyTotalsDelay = time.Hour

	// Keys are only needed to understand something recent.
	historyKeyRetention = 90 * 24 * time.Hour
)

// historyLongConnection is two days, in nanoseconds, written in the queries as it
// is in the index they rely on.
const historyLongConnection = "172800000000000"

var historyViews = []string{"day", "month", "year"}

const historyTotalsSchema = `
CREATE TABLE IF NOT EXISTS history_totals (
	view TEXT NOT NULL,
	period_key TEXT NOT NULL,
	period_start INTEGER NOT NULL,
	period_end INTEGER NOT NULL,
	connections INTEGER NOT NULL,
	addresses INTEGER NOT NULL,
	duration REAL NOT NULL,
	system_cpu_sum REAL NOT NULL, system_cpu_max REAL NOT NULL, system_cpu_count INTEGER NOT NULL,
	process_cpu_sum REAL NOT NULL, process_cpu_max REAL NOT NULL, process_cpu_count INTEGER NOT NULL,
	memory_used_sum REAL NOT NULL, memory_used_max REAL NOT NULL, memory_used_count INTEGER NOT NULL,
	process_memory_sum REAL NOT NULL, process_memory_max REAL NOT NULL, process_memory_count INTEGER NOT NULL,
	PRIMARY KEY (view, period_key)
)`

func (p *historyPeriod) metrics() []*historyMetric {
	return []*historyMetric{&p.SystemCPU, &p.ProcessCPU, &p.MemoryUsed, &p.ProcessMemory}
}

func (p *historyPeriod) empty() bool {
	samples := 0
	for _, metric := range p.metrics() {
		samples += metric.count
	}
	return p.TotalConnections == 0 && samples == 0
}

func (m *historyMetric) merge(other historyMetric) {
	if other.count == 0 {
		return
	}
	if m.count == 0 || other.max > m.max {
		m.max = other.max
	}
	m.sum += other.sum
	m.count += other.count
}

// historyPeriods returns the periods of a view which hold something, the most
// recent first.
func (s *adminHistoryStore) historyPeriods(view string) ([]*historyPeriod, error) {
	return s.periodsAt(view, time.Now())
}

func (s *adminHistoryStore) periodsAt(view string, now time.Time) ([]*historyPeriod, error) {
	s.totalsMu.Lock()
	defer s.totalsMu.Unlock()
	if view != "month" && view != "year" {
		view = "day"
	}
	days, err := s.viewTotals("day", now, nil)
	if err != nil {
		return nil, err
	}
	periods := days
	if view != "day" {
		if periods, err = s.viewTotals(view, now, days); err != nil {
			return nil, err
		}
	}
	result := make([]*historyPeriod, 0, len(periods))
	for _, period := range periods {
		if period.empty() {
			continue
		}
		observed := period.End
		if observed.After(now) {
			observed = now
		}
		if observed.After(period.Start) {
			period.AverageConcurrence = period.DurationSeconds / observed.Sub(period.Start).Seconds()
		}
		result = append(result, period)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Start.After(result[j].Start) })
	return result, nil
}

// viewTotals returns every period of a view, reading the stored ones and storing
// those which are over. Longer periods are added up from the days, except for
// what cannot be: a connection or an address present on two days counts once.
func (s *adminHistoryStore) viewTotals(view string, now time.Time, days []*historyPeriod) ([]*historyPeriod, error) {
	stored, err := s.storedTotals(view)
	if err != nil {
		return nil, err
	}
	first, found, err := s.firstRecord()
	if err != nil {
		return nil, err
	}
	periods := make([]*historyPeriod, 0, len(stored)+1)
	for _, period := range stored {
		periods = append(periods, period)
	}
	if !found {
		return periods, nil
	}
	for at := first; !at.After(now); {
		key, label, start, end := historyPeriodBounds(at, view, s.location)
		at = end
		if stored[key] != nil {
			continue
		}
		period := newHistoryPeriod(key, label, start, end)
		if err := s.countConnections(period, now); err != nil {
			return nil, err
		}
		if view == "day" {
			if err := s.addSamples(period); err != nil {
				return nil, err
			}
		} else {
			for _, day := range days {
				if day.Start.Before(start) || !day.Start.Before(end) {
					continue
				}
				total := period.metrics()
				for i, metric := range day.metrics() {
					total[i].merge(*metric)
				}
			}
		}
		if now.Sub(end) > historyTotalsDelay {
			if err := s.storeTotals(view, period); err != nil {
				return nil, err
			}
		}
		periods = append(periods, period)
	}
	return periods, nil
}

// firstRecord returns when the raw data begins.
func (s *adminHistoryStore) firstRecord() (time.Time, bool, error) {
	var first sql.NullInt64
	err := s.reader.QueryRow(`
SELECT min(at) FROM (
	SELECT min(started_at) AS at FROM connection_history
	UNION ALL SELECT min(sampled_at) FROM resource_samples)`).Scan(&first)
	return time.Unix(0, first.Int64), first.Valid, err
}

// countConnections reads what the connections of a period amount to. Those still
// open last until now. An index on the start finds the connections of a period at
// once, except those which began long before: the very long ones, and those still
// open, are few and have an index of their own.
func (s *adminHistoryStore) countConnections(period *historyPeriod, now time.Time) error {
	start, end, current := period.Start.UnixNano(), period.End.UnixNano(), now.UnixNano()
	return s.reader.QueryRow(`
WITH present AS (
	SELECT ip, max(started_at, ?1) AS since, min(ended_at, ?2) AS until
	FROM connection_history
	WHERE started_at > ?1 - `+historyLongConnection+` AND started_at < ?2
		AND ended_at > ?1 AND ended_at > started_at AND ended_at - started_at <= `+historyLongConnection+`
	UNION ALL
	SELECT ip, max(started_at, ?1), min(ended_at, ?2)
	FROM connection_history
	WHERE ended_at - started_at > `+historyLongConnection+` AND started_at < ?2 AND ended_at > ?1
	UNION ALL
	SELECT ip, max(started_at, ?1), min(?3, ?2)
	FROM connection_history WHERE ended_at IS NULL AND started_at < ?2 AND started_at < ?3 AND ?3 > ?1)
SELECT count(*), count(DISTINCT nullif(trim(ip), '')), coalesce(sum(until - since) / 1e9, 0) FROM present`,
		start, end, current).Scan(&period.TotalConnections, &period.Addresses, &period.DurationSeconds)
}

func (s *adminHistoryStore) addSamples(period *historyPeriod) error {
	m := period.metrics()
	return s.reader.QueryRow(`
SELECT total(system_cpu_pct), coalesce(max(system_cpu_pct), 0), count(system_cpu_pct),
	total(process_cpu_pct), coalesce(max(process_cpu_pct), 0), count(process_cpu_pct),
	total(memory_used_pct), coalesce(max(memory_used_pct), 0), count(memory_used_pct),
	total(process_memory_mb), coalesce(max(process_memory_mb), 0), count(process_memory_mb)
FROM resource_samples WHERE sampled_at >= ? AND sampled_at < ?`,
		period.Start.UnixNano(), period.End.UnixNano()).Scan(
		&m[0].sum, &m[0].max, &m[0].count, &m[1].sum, &m[1].max, &m[1].count,
		&m[2].sum, &m[2].max, &m[2].count, &m[3].sum, &m[3].max, &m[3].count)
}

func (s *adminHistoryStore) storedTotals(view string) (map[string]*historyPeriod, error) {
	rows, err := s.reader.Query(`
SELECT period_start, connections, addresses, duration,
	system_cpu_sum, system_cpu_max, system_cpu_count,
	process_cpu_sum, process_cpu_max, process_cpu_count,
	memory_used_sum, memory_used_max, memory_used_count,
	process_memory_sum, process_memory_max, process_memory_count
FROM history_totals WHERE view = ?`, view)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	totals := make(map[string]*historyPeriod)
	for rows.Next() {
		var start int64
		p := &historyPeriod{}
		m := p.metrics()
		if err := rows.Scan(&start, &p.TotalConnections, &p.Addresses, &p.DurationSeconds,
			&m[0].sum, &m[0].max, &m[0].count, &m[1].sum, &m[1].max, &m[1].count,
			&m[2].sum, &m[2].max, &m[2].count, &m[3].sum, &m[3].max, &m[3].count); err != nil {
			return nil, err
		}
		p.Key, p.Label, p.Start, p.End = historyPeriodBounds(time.Unix(0, start), view, s.location)
		totals[p.Key] = p
	}
	return totals, rows.Err()
}

func (s *adminHistoryStore) storeTotals(view string, p *historyPeriod) error {
	m := p.metrics()
	_, err := s.db.Exec(`
INSERT OR REPLACE INTO history_totals VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		view, p.Key, p.Start.UnixNano(), p.End.UnixNano(), p.TotalConnections, p.Addresses, p.DurationSeconds,
		m[0].sum, m[0].max, m[0].count, m[1].sum, m[1].max, m[1].count,
		m[2].sum, m[2].max, m[2].count, m[3].sum, m[3].max, m[3].count)
	return err
}

// prepareTotals stores the totals of the periods which are over, so that no page
// has to wait for them. It must run before the raw data is purged.
func (s *adminHistoryStore) prepareTotals(now time.Time) error {
	for _, view := range historyViews {
		if _, err := s.periodsAt(view, now); err != nil {
			return err
		}
	}
	return nil
}
