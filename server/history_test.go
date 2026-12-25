package server

import (
	"bytes"
	"fmt"
	"math"
	"math/rand"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

func TestAdminHistoryTemplatesRender(t *testing.T) {
	pages := []interface{}{
		historyPageData{BasePath: "/admin", View: "day", Title: "Historique par jour"},
		historyDetailPageData{BasePath: "/admin", Date: "2026-08-24", Label: "24/08/2026"},
	}
	for _, page := range pages {
		var output bytes.Buffer
		if err := adminHistoryTemplate.Execute(&output, page); err != nil {
			t.Fatalf("history template did not render: %v", err)
		}
	}
}

func TestAggregateHistoryUsesParisDays(t *testing.T) {
	location, err := time.LoadLocation("Europe/Paris")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, time.August, 23, 23, 30, 0, 0, location).UTC()
	end := time.Date(2026, time.August, 24, 1, 30, 0, 0, location).UTC()
	connections := []historyConnection{{Started: start, Ended: end, IP: "192.0.2.10"}}

	periods := aggregateHistory("day", connections, nil, end, location)
	if len(periods) != 2 {
		t.Fatalf("expected two daily periods, got %d", len(periods))
	}
	if periods[0].Key != "2026-08-24" || periods[0].DurationSeconds != 5400 {
		t.Fatalf("unexpected second day: key=%s duration=%v", periods[0].Key, periods[0].DurationSeconds)
	}
	if periods[1].Key != "2026-08-23" || periods[1].DurationSeconds != 1800 {
		t.Fatalf("unexpected first day: key=%s duration=%v", periods[1].Key, periods[1].DurationSeconds)
	}
	if periods[0].TotalConnections != 1 || periods[1].TotalConnections != 1 {
		t.Fatal("the connection should be counted in both days it occupied")
	}
}

func TestAdminHistoryPersistsConnectionsAndSamples(t *testing.T) {
	path := filepath.Join(t.TempDir(), "admin-history.db")
	store, err := openAdminHistory(path)
	if err != nil {
		t.Fatal(err)
	}
	started := time.Date(2026, time.August, 24, 10, 0, 0, 0, time.UTC)
	ended := started.Add(15 * time.Minute)
	if _, err := store.db.Exec(`INSERT INTO connection_history
(client_id, ip, connection_type, channel, started_at, ended_at)
VALUES (?, ?, ?, ?, ?, ?)`, 4, "192.0.2.20", "master", "test", started.UnixNano(), ended.UnixNano()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`INSERT INTO resource_samples
(sampled_at, system_cpu_pct, process_cpu_pct, memory_used_pct, process_memory_mb)
VALUES (?, ?, ?, ?, ?)`, started.UnixNano(), 12.5, 3.25, 44.0, 8.5); err != nil {
		t.Fatal(err)
	}
	store.close()

	reopened, err := openAdminHistory(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.close()
	connections, err := reopened.loadConnections(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	samples, err := reopened.loadSamples(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(connections) != 1 || connections[0].ClientID != 4 || connections[0].Channel != "test" {
		t.Fatalf("connection was not persisted: %#v", connections)
	}
	if len(samples) != 1 || !samples[0].SystemCPUOK || samples[0].SystemCPU != 12.5 {
		t.Fatalf("sample was not persisted: %#v", samples)
	}
}

// aggregateHistory computes the totals from the raw data in the simplest way. It
// is the reference the stored totals are compared to.
func aggregateHistory(view string, connections []historyConnection, samples []historySample, now time.Time, location *time.Location) []*historyPeriod {
	periods := make(map[string]*historyPeriod)
	addresses := make(map[string]map[string]struct{})
	getPeriod := func(at time.Time) *historyPeriod {
		key, label, start, end := historyPeriodBounds(at, view, location)
		period := periods[key]
		if period == nil {
			period = newHistoryPeriod(key, label, start, end)
			periods[key] = period
		}
		return period
	}

	for _, connection := range connections {
		start := connection.Started
		end := connection.Ended
		if end.Before(start) {
			continue
		}
		cursor := start
		for cursor.Before(end) {
			period := getPeriod(cursor)
			_, _, _, periodEnd := historyPeriodBounds(cursor, view, location)
			segmentEnd := end
			if periodEnd.Before(segmentEnd) {
				segmentEnd = periodEnd
			}
			period.TotalConnections++
			if strings.TrimSpace(connection.IP) != "" {
				if addresses[period.Key] == nil {
					addresses[period.Key] = make(map[string]struct{})
				}
				addresses[period.Key][connection.IP] = struct{}{}
				period.Addresses = len(addresses[period.Key])
			}
			period.DurationSeconds += segmentEnd.Sub(cursor).Seconds()
			cursor = segmentEnd
		}
	}
	for _, sample := range samples {
		period := getPeriod(sample.At)
		period.SystemCPU.add(sample.SystemCPU, sample.SystemCPUOK)
		period.ProcessCPU.add(sample.ProcessCPU, sample.ProcessCPUOK)
		period.MemoryUsed.add(sample.MemoryUsed, sample.MemoryUsedOK)
		period.ProcessMemory.add(sample.ProcessMemoryMB, sample.ProcessMemoryOK)
	}

	nowLocal := now.In(location)
	result := make([]*historyPeriod, 0, len(periods))
	for _, period := range periods {
		observationEnd := period.End
		if observationEnd.After(nowLocal) {
			observationEnd = nowLocal
		}
		if observationEnd.After(period.Start) {
			period.AverageConcurrence = period.DurationSeconds / observationEnd.Sub(period.Start).Seconds()
		}
		result = append(result, period)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Start.After(result[j].Start) })
	return result
}

//nolint:gocyclo // Compares every field of every period.
func TestStoredTotalsMatchTheRawData(t *testing.T) {
	store, err := openAdminHistory(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.close()
	random := rand.New(rand.NewSource(1))
	// The period covers a clock change and a new year.
	begin := time.Date(2025, time.October, 20, 0, 0, 0, 0, time.UTC)
	now := begin.AddDate(0, 4, 3).Add(13 * time.Hour)
	tx, err := store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3000 {
		started := begin.Add(time.Duration(random.Int63n(int64(now.Sub(begin)))))
		length := time.Duration(random.ExpFloat64() * float64(5*time.Hour))
		if i%60 == 0 {
			length *= 30
		}
		var ended any = started.Add(length).UnixNano()
		switch {
		case i%50 == 0:
			ended = started.UnixNano()
		case started.Add(length).After(now) || i%700 == 0:
			ended = nil
		}
		ip := fmt.Sprintf("192.0.2.%d", random.Intn(80))
		if i%90 == 0 {
			ip = ""
		}
		if _, err := tx.Exec(`INSERT INTO connection_history (client_id, ip, channel, started_at, ended_at) VALUES (?, ?, ?, ?, ?)`, i, ip, fmt.Sprintf("%d-67", i), started.UnixNano(), ended); err != nil {
			t.Fatal(err)
		}
	}
	for at := begin; at.Before(now); at = at.Add(17 * time.Minute) {
		var cpu any = random.Float64() * 100
		if random.Intn(10) == 0 {
			cpu = nil
		}
		if _, err := tx.Exec(`INSERT INTO resource_samples VALUES (?, ?, ?, ?, ?)`, at.UnixNano(), cpu, random.Float64(), nil, 12.5); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	connections, err := store.loadConnections(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := range connections {
		if !connections[i].EndedKnown {
			connections[i].Ended = now
		}
	}
	samples, err := store.loadSamples(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	near := func(a, b float64) bool { return math.Abs(a-b) <= 1e-6*(1+math.Abs(b)) }
	for _, pass := range []string{"computed", "stored"} {
		for _, view := range historyViews {
			got, err := store.periodsAt(view, now)
			if err != nil {
				t.Fatal(err)
			}
			want := aggregateHistory(view, connections, samples, now, store.location)
			if len(got) != len(want) {
				t.Fatalf("%s %s: %d periods, want %d", pass, view, len(got), len(want))
			}
			for i := range want {
				g, w := got[i], want[i]
				if g.Key != w.Key || g.Label != w.Label || g.TotalConnections != w.TotalConnections || g.Addresses != w.Addresses ||
					!near(g.DurationSeconds, w.DurationSeconds) || !near(g.AverageConcurrence, w.AverageConcurrence) {
					t.Fatalf("%s %s: got %+v, want %+v", pass, view, *g, *w)
				}
				wanted := w.metrics()
				for j, metric := range g.metrics() {
					if metric.count != wanted[j].count || !near(metric.sum, wanted[j].sum) || !near(metric.max, wanted[j].max) {
						t.Fatalf("%s %s %s: metric %d is %+v, want %+v", pass, view, g.Key, j, *metric, *wanted[j])
					}
				}
			}
		}
	}

	// Hiding the old keys and purging leave the totals alone.
	before, _ := store.periodsAt("month", now)
	store.purge(now)
	after, _ := store.periodsAt("month", now)
	if len(before) != len(after) || before[0].TotalConnections != after[0].TotalConnections {
		t.Fatal("the purge changed the totals")
	}
	var hidden, kept int
	if err := store.reader.QueryRow(`SELECT count(*) FILTER (WHERE channel = '…67'), count(*) FILTER (WHERE channel LIKE '%-67') FROM connection_history`).Scan(&hidden, &kept); err != nil {
		t.Fatal(err)
	}
	if hidden == 0 || kept == 0 || hidden+kept != 3000 {
		t.Fatalf("%d keys hidden, %d kept", hidden, kept)
	}
	// A restart closes the connections left open.
	if _, err := store.db.Exec("UPDATE connection_history SET ended_at = started_at WHERE ended_at IS NULL"); err != nil {
		t.Fatal(err)
	}
	store.purge(now.Add(adminHistoryRetention + 400*24*time.Hour))
	left, err := store.periodsAt("day", now.Add(adminHistoryRetention+400*24*time.Hour))
	if err != nil || len(left) > 5 {
		t.Fatalf("%d days left after the retention, %v", len(left), err)
	}
}

func TestOnlyUnusedKeysAreHidden(t *testing.T) {
	store, err := openAdminHistory(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.close()
	now := time.Now()
	day := 24 * time.Hour
	add := func(channel string, started, ended time.Duration) {
		t.Helper()
		var end any
		if ended >= 0 {
			end = now.Add(-ended).UnixNano()
		}
		if _, err := store.db.Exec("INSERT INTO connection_history (client_id, ip, channel, started_at, ended_at) VALUES (1, '192.0.2.1', ?, ?, ?)",
			channel, now.Add(-started).UnixNano(), end); err != nil {
			t.Fatal(err)
		}
	}
	add("recent-key", 200*day, 199*day)
	add("recent-key", 89*day, 89*day)
	add("connected-key", 300*day, 299*day)
	add("connected-key", 100*day, -1)
	add("unused-key-42", 200*day, 199*day)
	add("unused-key-42", 91*day, 91*day)
	add("", 200*day, 199*day)
	store.purge(now)
	store.purge(now)
	var got string
	if err := store.db.QueryRow("SELECT group_concat(channel, ',') FROM (SELECT channel FROM connection_history ORDER BY id)").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := "recent-key,recent-key,connected-key,connected-key,…42,…42,"; got != want {
		t.Fatalf("keys %q, want %q", got, want)
	}
}
