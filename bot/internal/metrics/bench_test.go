package metrics

import (
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"
)

// The stall/store tests and Store* benchmarks are skipped unless
// METRICS_STRESS=1; the store ones run against a seeded steady-state
// metrics.db (90 days of series/hist/guild_days, 8 days of guild_counts),
// cached in METRICS_BENCH_DIR (default $TMPDIR/rolando-metrics-bench) and
// reused while younger than an hour.

func resetRecorder() {
	for c := range numCounters {
		counters[c].Store(0)
	}
	for h := range numHists {
		for b := range numBuckets {
			hists[h][b].Store(0)
		}
	}
	trains.Store(0)
	trainsPeak.Store(0)
	mu.Lock()
	guilds = map[string]*guildCounts{}
	eventsQueue = nil
	mu.Unlock()
}

func guildIDs(n int) []string {
	ids := make([]string, n)
	for i := range ids {
		ids[i] = strconv.FormatUint(1_000_000_000_000_000_000+uint64(i)*7919, 10)
	}
	return ids
}

func openTemp(tb testing.TB) {
	tb.Helper()
	if err := Open(tb.TempDir()); err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(Close)
}

func stressEnabled(tb testing.TB) {
	tb.Helper()
	if os.Getenv("METRICS_STRESS") != "1" {
		tb.Skip("set METRICS_STRESS=1 to run stress tests and store benchmarks")
	}
}

func fillGuilds(ids []string) {
	for _, id := range ids {
		GuildInc(id, GuildRecv)
		GuildInc(id, GuildReplies)
	}
}

func BenchmarkRecorder(b *testing.B) {
	parallel := func(name string, op func()) {
		b.Run(name, func(b *testing.B) {
			resetRecorder()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					op()
				}
			})
		})
	}
	parallel("Inc", func() { Inc(MsgRecv) })
	parallel("Add", func() { Add(MsgStored, 3) })
	parallel("Observe", func() { Observe(LatStored, 37*time.Millisecond) })
	parallel("TrainStartedEnded", func() { TrainStarted(); TrainEnded() })
	for _, n := range []int{1, 100, 10_000} {
		ids := guildIDs(n)
		b.Run(fmt.Sprintf("GuildInc/ids=%d", n), func(b *testing.B) {
			resetRecorder()
			b.RunParallel(func(pb *testing.PB) {
				for i := rand.IntN(n); pb.Next(); i = (i + 1) % n {
					GuildInc(ids[i], GuildRecv)
				}
			})
		})
	}
	// Right after flushGuilds swaps in an empty map, every call is a first touch.
	b.Run("GuildInc/cold-map", func(b *testing.B) {
		resetRecorder()
		ids := guildIDs(b.N)
		b.ResetTimer()
		for i := range b.N {
			GuildInc(ids[i], GuildRecv)
		}
	})
	// One Discord message that is stored and answered, as on-message.go records it.
	ids := guildIDs(10_000)
	b.Run("MessagePath/ids=10000", func(b *testing.B) {
		resetRecorder()
		b.RunParallel(func(pb *testing.PB) {
			for i := rand.IntN(len(ids)); pb.Next(); i = (i + 1) % len(ids) {
				Inc(MsgRecv)
				GuildInc(ids[i], GuildRecv)
				Observe(LatStored, 3*time.Millisecond)
				Add(MsgStored, 1)
				Observe(LatGen, 40*time.Millisecond)
				Inc(ReplySent)
				GuildInc(ids[i], GuildReplies)
			}
		})
	})
}

func fillRecorder(events int) {
	for c := range numCounters {
		counters[c].Store(int64(c) + 1)
	}
	for h := range numHists {
		for bk := range numBuckets {
			hists[h][bk].Store(int64(bk) + 1)
		}
	}
	trainsPeak.Store(2)
	mu.Lock()
	for i := range events {
		eventsQueue = append(eventsQueue, Event{TS: 1, GuildID: strconv.Itoa(i), Name: "some guild name", Kind: "join"})
	}
	mu.Unlock()
}

func BenchmarkFlush(b *testing.B) {
	for _, events := range []int{0, 1_000, 10_000} {
		b.Run(fmt.Sprintf("all-nonzero/events=%d", events), func(b *testing.B) {
			openTemp(b)
			resetRecorder()
			ts := time.Now().Unix() / Fine * Fine
			for i := range b.N {
				b.StopTimer()
				fillRecorder(events)
				b.StartTimer()
				flush(ts + int64(i)*Fine)
			}
		})
	}
}

func BenchmarkFlushGuilds(b *testing.B) {
	for _, n := range []int{100, 10_000, 50_000} {
		ids := guildIDs(n)
		b.Run(fmt.Sprintf("guilds=%d", n), func(b *testing.B) {
			openTemp(b)
			resetRecorder()
			ts := time.Now().Unix() / Coarse * Coarse
			for i := range b.N {
				b.StopTimer()
				fillGuilds(ids)
				b.StartTimer()
				flushGuilds(ts + int64(i)*Coarse)
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(n), "ns/guild")
		})
	}
}

type latencyStats struct {
	calls, over100us, over1ms int64
	max, elapsed              time.Duration
}

func (s latencyStats) String() string {
	return fmt.Sprintf("calls=%d (%.1fM/s) max=%v >100µs=%d >1ms=%d",
		s.calls, float64(s.calls)/s.elapsed.Seconds()/1e6, s.max, s.over100us, s.over1ms)
}

// hammer runs GuildInc from `workers` goroutines while op runs and
// reports per-call latency seen by the callers.
func hammer(workers int, ids []string, op func()) latencyStats {
	var stop atomic.Bool
	var wg sync.WaitGroup
	stats := make([]latencyStats, workers)
	for w := range workers {
		wg.Go(func() {
			s := &stats[w]
			for i := rand.IntN(len(ids)); !stop.Load(); i = (i + 1) % len(ids) {
				t := time.Now()
				GuildInc(ids[i], GuildRecv)
				d := time.Since(t)
				s.calls++
				s.max = max(s.max, d)
				if d > 100*time.Microsecond {
					s.over100us++
				}
				if d > time.Millisecond {
					s.over1ms++
				}
			}
		})
	}
	start := time.Now()
	op()
	stop.Store(true)
	wg.Wait()
	out := latencyStats{elapsed: time.Since(start)}
	for _, s := range stats {
		out.calls += s.calls
		out.max = max(out.max, s.max)
		out.over100us += s.over100us
		out.over1ms += s.over1ms
	}
	return out
}

// TestGuildIncStall measures how long GuildInc callers block while
// flushGuilds and a top-guilds Local query touch the shared map.
func TestGuildIncStall(t *testing.T) {
	stressEnabled(t)
	openTemp(t)
	defer resetRecorder()
	for _, n := range []int{10_000, 50_000} {
		ids := guildIDs(n)
		fill := func() { resetRecorder(); fillGuilds(ids) }
		fill()
		t.Logf("guilds=%d baseline (200ms): %v", n, hammer(4, ids, func() { time.Sleep(200 * time.Millisecond) }))

		var swap, copyOut time.Duration
		for range 10 {
			fill()
			s := time.Now()
			pendingGuilds()
			copyOut = max(copyOut, time.Since(s))
			s = time.Now()
			takeGuilds()
			swap = max(swap, time.Since(s))
		}
		t.Logf("guilds=%d max of 10: takeGuilds %v, pendingGuilds (mu held) %v", n, swap, copyOut)

		fill()
		ts := time.Now().Unix() / Coarse * Coarse
		var d time.Duration
		st := hammer(4, ids, func() {
			s := time.Now()
			flushGuilds(ts)
			d = time.Since(s)
		})
		t.Logf("guilds=%d during flushGuilds (%v): %v", n, d, st)

		fill()
		q, _ := NewQuery("top-guilds", "", "recv", time.Now().Unix()-3600, 0, 0, time.Now())
		st = hammer(4, ids, func() {
			s := time.Now()
			for range 10 {
				if _, err := Local(q); err != nil {
					t.Error(err)
				}
			}
			d = time.Since(s) / 10
		})
		t.Logf("guilds=%d during 10x Local(top-guilds 1h) (%v each): %v", n, d, st)
	}
}

func seriesResult(points int, start, step int64, keys ...string) Result {
	r := Result{Series: map[string]map[int64]int64{}}
	for _, k := range keys {
		m := make(map[int64]int64, points)
		for i := range points {
			m[start+int64(i)*step] = int64(i%97 + 1)
		}
		r.Series[k] = m
	}
	return r
}

func histResult(points int, start, step int64) Result {
	r := Result{Hist: map[int64][]int64{}}
	for i := range points {
		h := make([]int64, numBuckets)
		for bk := 3; bk < 11; bk++ {
			h[bk] = int64(i%13 + bk)
		}
		r.Hist[start+int64(i)*step] = h
	}
	return r
}

func BenchmarkRenderMerge(b *testing.B) {
	now := time.Now()
	for _, tc := range []struct {
		name, chart string
		span, step  int64
	}{
		{"replies/720pts", "replies", 48 * 3600, 240},
		{"latency/720pts", "latency", 48 * 3600, 240},
		{"replies/17280pts-step10", "replies", 48 * 3600, Fine},
		{"latency/17280pts-step10", "latency", 48 * 3600, Fine},
	} {
		to := now.Unix() - now.Unix()%tc.step
		q := Query{Chart: tc.chart, Kind: "gen", From: to - tc.span, To: to, Step: tc.step, Res: Fine}
		points := int(tc.span / tc.step)
		r := histResult(points, q.From, q.Step)
		if tc.chart != "latency" {
			var keys []string
			for _, s := range charts[tc.chart] {
				keys = append(keys, s.key)
			}
			r = seriesResult(points, q.From, q.Step, keys...)
		}
		raw, _ := json.Marshal(r)
		rendered, _ := json.Marshal(Render(q, r))
		for _, op := range []struct {
			name  string
			bytes int
			f     func()
		}{
			{"Render", 0, func() { Render(q, r) }},
			{"Merge8nodes", 0, func() {
				var m Result
				for range 8 {
					m.Merge(r)
				}
			}},
			{"JSONResult", len(raw), func() { json.Marshal(r) }},
			{"JSONResultDecode", 0, func() { var out Result; json.Unmarshal(raw, &out) }},
			{"JSONRendered", len(rendered), func() { json.Marshal(Render(q, r)) }},
		} {
			b.Run(op.name+"/"+tc.name, func(b *testing.B) {
				b.ReportAllocs()
				if op.bytes > 0 {
					b.ReportMetric(float64(op.bytes), "bytes")
				}
				for range b.N {
					op.f()
				}
			})
		}
	}
	h := histResult(1, 0, 1).Hist[0]
	b.Run("Percentile", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			Percentile(h, 0.99)
		}
	})
}

// --- seeded store ---

const (
	seedVersion           = 2
	activeGuildsPerWindow = 500
	guildPool             = 20_000
	guildsPerDay          = 11_000 // distinct guilds a day with the 5min pattern below
)

func benchDir() string {
	if d := os.Getenv("METRICS_BENCH_DIR"); d != "" {
		return d
	}
	return filepath.Join(os.TempDir(), "rolando-metrics-bench")
}

// seed fills series/hist at every tier for its retention, countDays of
// 5min guild_counts (500 of 20k guilds active per window) and, if days,
// 90 days of guild_days directly.
func seed(now, countDays int64, days bool) error {
	return wdb.Transaction(func(tx *gorm.DB) error {
		exec := func(sql string, args ...any) error { return tx.Exec(sql, args...).Error }
		ticks := `WITH RECURSIVE t(ts) AS (SELECT ? UNION ALL SELECT ts + ? FROM t WHERE ts + ? < ?) `
		for _, r := range []struct{ res, ttl int64 }{{Fine, FineTTL}, {Coarse, TTL}, {Hourly, TTL}} {
			from := now - r.ttl - (now-r.ttl)%r.res
			for _, name := range seriesNames {
				if err := exec(ticks+`INSERT INTO series (res, name, ts, value) SELECT ?, ?, ts, 1 + abs(random()) % 100 FROM t`,
					from, r.res, r.res, now, r.res, name); err != nil {
					return err
				}
			}
			for _, name := range histNames {
				if err := exec(ticks+`INSERT INTO hist (res, name, ts, bucket, count)
					SELECT ?, ?, ts, b.value, 1 + abs(random()) % 50 FROM t, json_each('[3,4,5,6,7,8,9,10]') b ORDER BY ts, b.value`,
					from, r.res, r.res, now, r.res, name); err != nil {
					return err
				}
			}
		}
		for d := countDays; d > 0; d-- {
			from := now - d*Day
			if err := exec(ticks+`, j(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM j WHERE i + 1 < ?)
				INSERT INTO guild_counts (ts, guild_id, recv, replies, commands)
				SELECT ts, CAST(1000000000000000000 + (ts / 300 * 37) % ? + i AS TEXT),
					1 + abs(random()) % 40, abs(random()) % 8, abs(random()) % 2
				FROM t, j ORDER BY ts, i`,
				from, Coarse, Coarse, from+Day, activeGuildsPerWindow, guildPool-activeGuildsPerWindow); err != nil {
				return err
			}
		}
		if days {
			first := now - TTL - (now-TTL)%Day
			if err := exec(`WITH RECURSIVE t(ts) AS (SELECT ? UNION ALL SELECT ts + ? FROM t WHERE ts + ? <= ?),
				j(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM j WHERE i + 1 < ?)
				INSERT INTO guild_days (day, guild_id, recv, replies, commands)
				SELECT ts, CAST(1000000000000000000 + (ts / 86400 * 131) % ? + i AS TEXT),
					1 + abs(random()) % 300, abs(random()) % 60, abs(random()) % 10
				FROM t, j ORDER BY ts, i`,
				first, Day, Day, now, guildsPerDay, guildPool-guildsPerDay); err != nil {
				return err
			}
		}
		if err := exec(`WITH RECURSIVE e(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM e WHERE i + 1 < 5000)
			INSERT INTO guild_events (ts, guild_id, name, kind)
			SELECT ? - abs(random()) % ?, CAST(1000000000000000000 + abs(random()) % 100000 AS TEXT), 'guild ' || i,
				CASE WHEN random() % 3 = 0 THEN 'leave' ELSE 'join' END FROM e`, now, TTL); err != nil {
			return err
		}
		if err := exec(`CREATE TABLE bench_meta (now INTEGER, version INTEGER)`); err != nil {
			return err
		}
		return exec(`INSERT INTO bench_meta VALUES (?, ?)`, now, seedVersion)
	})
}

func seedNow() int64 {
	now := time.Now().Unix()
	return now - now%Coarse
}

var (
	seededOnce   sync.Once
	seededDB     [2]*gorm.DB
	seededAt     int64
	seededErr    error
	seedDuration time.Duration
)

// seeded opens the cached seeded DB (seeding it if missing or stale) as the
// package db for the benchmark.
func seeded(tb testing.TB) int64 {
	tb.Helper()
	stressEnabled(tb)
	seededOnce.Do(func() {
		dir := benchDir()
		if _, err := os.Stat(filepath.Join(dir, "metrics.db")); err == nil {
			if seededErr = Open(dir); seededErr != nil {
				return
			}
			var meta struct{ Now, Version int64 }
			db.Raw(`SELECT now, version FROM bench_meta`).Scan(&meta)
			if meta.Version == seedVersion && time.Now().Unix()-meta.Now < 3600 {
				seededDB, seededAt = [2]*gorm.DB{db, wdb}, meta.Now
				return
			}
			Close()
			os.RemoveAll(dir)
		}
		if seededErr = Open(dir); seededErr != nil {
			return
		}
		now, start := seedNow(), time.Now()
		if seededErr = seed(now, GuildFineTTL/Day, true); seededErr != nil {
			return
		}
		wdb.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
		seedDuration = time.Since(start)
		seededDB, seededAt = [2]*gorm.DB{db, wdb}, now
	})
	if seededErr != nil {
		tb.Fatal(seededErr)
	}
	db, wdb = seededDB[0], seededDB[1]
	tb.Cleanup(func() { db, wdb = nil, nil })
	return seededAt
}

// seededCopy gives the caller a private copy of the seeded DB to mutate.
func seededCopy(tb testing.TB) int64 {
	tb.Helper()
	now := seeded(tb)
	wdb.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	dir := tb.TempDir()
	src, err := os.Open(filepath.Join(benchDir(), "metrics.db"))
	if err != nil {
		tb.Fatal(err)
	}
	defer src.Close()
	dst, err := os.Create(filepath.Join(dir, "metrics.db"))
	if err != nil {
		tb.Fatal(err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		tb.Fatal(err)
	}
	dst.Close()
	if err := Open(dir); err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(Close)
	return now
}

func BenchmarkStoreLocal(b *testing.B) {
	now := seeded(b)
	type chart struct{ chart, kind, by string }
	cs := []chart{{chart: "messages"}, {chart: "replies"}, {chart: "train"}}
	for _, k := range []string{"stored", "gen", "cmd"} {
		cs = append(cs, chart{chart: "latency", kind: k})
	}
	cs = append(cs, chart{chart: "top-guilds", by: "recv"}, chart{chart: "guild-events"})
	for _, c := range cs {
		name := c.chart
		if c.kind != "" {
			name += "-" + c.kind
		}
		for _, r := range []struct {
			name string
			secs int64
		}{{"1h", 3600}, {"24h", Day}, {"7d", 7 * Day}, {"30d", 30 * Day}, {"90d", 90 * Day}} {
			b.Run(name+"/"+r.name, func(b *testing.B) {
				db, wdb = seededDB[0], seededDB[1]
				q, err := NewQuery(c.chart, c.kind, c.by, now-r.secs, now, 0, time.Unix(now, 0))
				if err != nil {
					b.Fatal(err)
				}
				for range b.N {
					if _, err := Local(q); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

func BenchmarkStoreRollup(b *testing.B) {
	now := seeded(b)
	b.Cleanup(func() { rolled[0].Store(0); rolled[1].Store(0) })
	for _, c := range []struct {
		name string
		op   func()
	}{
		{"window5min", func() { rollup(Fine, Coarse, now-Coarse, now) }},
		{"hourly", func() { rollup(Coarse, Hourly, now-now%Hourly-Hourly, now-now%Hourly) }},
		{"catchUp", func() { catchUp(now) }},
	} {
		b.Run(c.name, func(b *testing.B) {
			db, wdb = seededDB[0], seededDB[1]
			for range b.N {
				c.op()
			}
		})
	}
}

// BenchmarkStorePrune: the first iteration deletes an hour past every TTL;
// the rest find nothing, which is the floor of every hourly prune.
func BenchmarkStorePrune(b *testing.B) {
	now := seededCopy(b)
	for i := range b.N {
		s := time.Now()
		prune(now + Hourly)
		if i == 0 {
			b.ReportMetric(float64(time.Since(s).Microseconds())/1000, "first-ms")
		}
	}
}

func BenchmarkStoreFlushGuilds(b *testing.B) {
	now := seededCopy(b)
	ids := guildIDs(50_000)
	defer resetRecorder()
	for i := range b.N {
		b.StopTimer()
		fillGuilds(ids)
		b.StartTimer()
		flushGuilds(now + int64(i)*Coarse)
	}
}

// TestStoreFlushBlockedByQueries checks that slow chart reads filling the
// read pool don't delay the 10s flush.
func TestStoreFlushBlockedByQueries(t *testing.T) {
	now := seeded(t)
	q, err := NewQuery("latency", "gen", "", now-90*Day, now, 0, time.Unix(now, 0))
	if err != nil {
		t.Fatal(err)
	}
	s := time.Now()
	Local(q)
	single := time.Since(s)
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			for range 3 {
				Local(q)
			}
		})
	}
	time.Sleep(20 * time.Millisecond)
	future := now + 365*Day
	fillRecorder(0)
	s = time.Now()
	flush(future)
	t.Logf("one latency 90d query: %v; flush behind 6 looping readers took %v", single, time.Since(s))
	wg.Wait()
	wdb.Exec(`DELETE FROM series WHERE ts = ?`, future)
	wdb.Exec(`DELETE FROM hist WHERE ts = ?`, future)
	resetRecorder()
}

func dbSize(dir string) float64 {
	var size int64
	for _, s := range []string{"", "-wal"} {
		if fi, err := os.Stat(filepath.Join(dir, "metrics.db"+s)); err == nil {
			size += fi.Size()
		}
	}
	return float64(size) / (1 << 20)
}

func rowCounts() string {
	var out []string
	for _, tbl := range []string{"series", "hist", "guild_counts", "guild_days", "guild_events"} {
		var n int64
		db.Raw(`SELECT count(*) FROM ` + tbl).Scan(&n)
		out = append(out, fmt.Sprintf("%s=%d", tbl, n))
	}
	return strings.Join(out, " ")
}

// TestStorePlans prints the size of the seeded DB and, for each store
// operation, its duration and the EXPLAIN QUERY PLAN of every statement.
func TestStorePlans(t *testing.T) {
	now := seededCopy(t)
	t.Cleanup(func() { rolled[0].Store(0); rolled[1].Store(0) })
	if seedDuration > 0 {
		t.Logf("seeded in %v", seedDuration)
	}
	t.Logf("seeded db: %.1f MiB, %s", dbSize(benchDir()), rowCounts())

	type captured struct {
		sql  string
		vars []any
	}
	var (
		capMu   sync.Mutex
		stmts   []captured
		capture bool
	)
	cb := func(tx *gorm.DB) {
		capMu.Lock()
		defer capMu.Unlock()
		if capture {
			stmts = append(stmts, captured{tx.Statement.SQL.String(), slices.Clone(tx.Statement.Vars)})
		}
	}
	for _, d := range []*gorm.DB{db, wdb} {
		d.Callback().Raw().Before("gorm:raw").Register("bench:capture", cb)
		d.Callback().Row().Before("gorm:row").Register("bench:capture", cb)
	}
	run := func(name string, op func()) {
		stmts, capture = nil, true
		s := time.Now()
		op()
		d := time.Since(s)
		capture = false
		var sb strings.Builder
		fmt.Fprintf(&sb, "%s: %v", name, d)
		seen := map[string]bool{}
		for _, st := range stmts {
			if seen[st.sql] || strings.HasPrefix(st.sql, "SAVEPOINT") || strings.HasPrefix(st.sql, "RELEASE") {
				continue
			}
			seen[st.sql] = true
			var plan []struct {
				ID, Parent, Notused int
				Detail              string
			}
			db.Raw("EXPLAIN QUERY PLAN "+st.sql, st.vars...).Scan(&plan)
			fmt.Fprintf(&sb, "\n    %s", strings.Join(strings.Fields(st.sql), " "))
			for _, p := range plan {
				fmt.Fprintf(&sb, "\n      | %s", p.Detail)
			}
		}
		t.Log(sb.String())
	}

	for _, c := range []struct {
		chart, kind, by string
		secs            int64
	}{
		{"messages", "", "", 3600},
		{"messages", "", "", 7 * Day},
		{"messages", "", "", 90 * Day},
		{"latency", "gen", "", 7 * Day},
		{"latency", "gen", "", 90 * Day},
		{"top-guilds", "", "recv", Day},
		{"top-guilds", "", "recv", 7 * Day},
		{"top-guilds", "", "recv", 90 * Day},
		{"guild-events", "", "", 90 * Day},
	} {
		q, err := NewQuery(c.chart, c.kind, c.by, now-c.secs, now, 0, time.Unix(now, 0))
		if err != nil {
			t.Fatal(err)
		}
		run(fmt.Sprintf("Local %s %s %dh res=%d step=%d", c.chart, c.kind, c.secs/3600, q.Res, q.Step), func() { Local(q) })
	}
	run("rollup 5min window", func() { rollup(Fine, Coarse, now-Coarse, now) })
	run("rollup hourly window", func() { rollup(Coarse, Hourly, now-now%Hourly-Hourly, now-now%Hourly) })
	run("catchUp", func() { catchUp(now) })
	run("prune +1h", func() { prune(now + Hourly) })
	run("prune again (nothing to delete)", func() { prune(now + Hourly) })
	fillGuilds(guildIDs(50_000))
	run("flushGuilds 50k into seeded db", func() { flushGuilds(now) })
	resetRecorder()
}

// TestStoreBackfill times catchUp's one-time guild_days build over 90 days
// of 5min guild_counts (the state of a DB written before guild_days existed).
func TestStoreBackfill(t *testing.T) {
	stressEnabled(t)
	openTemp(t)
	t.Cleanup(func() { rolled[0].Store(0); rolled[1].Store(0) })
	now := seedNow()
	s := time.Now()
	if err := seed(now, TTL/Day, false); err != nil {
		t.Fatal(err)
	}
	t.Logf("seeded 90d of guild_counts in %v: %s", time.Since(s), rowCounts())
	s = time.Now()
	catchUp(now)
	t.Logf("catchUp with guild_days backfill: %v; %s", time.Since(s), rowCounts())
	s = time.Now()
	prune(now)
	t.Logf("first prune (drops guild_counts past %dd): %v; %s", GuildFineTTL/Day, time.Since(s), rowCounts())
}
