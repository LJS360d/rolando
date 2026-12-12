package metrics

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"rolando/internal/logger"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// Resolutions (seconds per bucket) and how long each is kept.
const (
	Fine         = 10
	Coarse       = 300
	Hourly       = 3600
	Day          = 86400
	FineTTL      = 48 * 3600
	GuildFineTTL = 8 * Day // 5min guild rows, for exact top-guilds edges within a week
	TTL          = 90 * Day
)

// db serves chart reads; wdb is the single writer, so a slow read never
// delays a flush.
var db, wdb *gorm.DB

// rolled[i] is the end of what has been rolled up into Coarse (0) and
// Hourly (1); reads take the finer tier past it.
var rolled [2]atomic.Int64

var schema = []string{
	`CREATE TABLE IF NOT EXISTS series (res INTEGER NOT NULL, name TEXT NOT NULL, ts INTEGER NOT NULL, value INTEGER NOT NULL, PRIMARY KEY (res, name, ts)) WITHOUT ROWID`,
	`CREATE TABLE IF NOT EXISTS hist (res INTEGER NOT NULL, name TEXT NOT NULL, ts INTEGER NOT NULL, bucket INTEGER NOT NULL, count INTEGER NOT NULL, PRIMARY KEY (res, name, ts, bucket)) WITHOUT ROWID`,
	`CREATE TABLE IF NOT EXISTS guild_counts (ts INTEGER NOT NULL, guild_id TEXT NOT NULL, recv INTEGER NOT NULL, replies INTEGER NOT NULL, commands INTEGER NOT NULL, PRIMARY KEY (ts, guild_id)) WITHOUT ROWID`,
	`CREATE TABLE IF NOT EXISTS guild_days (day INTEGER NOT NULL, guild_id TEXT NOT NULL, recv INTEGER NOT NULL, replies INTEGER NOT NULL, commands INTEGER NOT NULL, PRIMARY KEY (day, guild_id)) WITHOUT ROWID`,
	`CREATE TABLE IF NOT EXISTS guild_events (ts INTEGER NOT NULL, guild_id TEXT NOT NULL, name TEXT NOT NULL, kind TEXT NOT NULL)`,
	`CREATE INDEX IF NOT EXISTS guild_events_ts ON guild_events (ts)`,
}

func openDB(path string, conns int) (*gorm.DB, error) {
	d, err := gorm.Open(sqlite.Open(path+"?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(10000)&_pragma=journal_size_limit(16777216)"),
		&gorm.Config{SkipDefaultTransaction: true, Logger: gormlogger.NewSlogLogger(slog.Default(), gormlogger.Config{
			LogLevel: gormlogger.Warn, SlowThreshold: time.Second})})
	if err != nil {
		return nil, err
	}
	if sqlDB, err := d.DB(); err == nil {
		sqlDB.SetMaxOpenConns(conns)
	}
	return d, nil
}

// Open opens (creating if needed) dir/metrics.db. Until it is called,
// recording works but nothing is persisted.
func Open(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(dir, "metrics.db")
	w, err := openDB(path, 1)
	if err != nil {
		return err
	}
	for _, s := range schema {
		if err := w.Exec(s).Error; err != nil {
			return err
		}
	}
	r, err := openDB(path, 4)
	if err != nil {
		return err
	}
	db, wdb = r, w
	return nil
}

func Close() {
	for _, d := range []*gorm.DB{db, wdb} {
		if d == nil {
			continue
		}
		if sqlDB, err := d.DB(); err == nil {
			sqlDB.Close()
		}
	}
	db, wdb = nil, nil
}

// Run flushes every 10s bucket as it closes, keeps the rollups and prune
// current (catching up on any boundary a slow iteration skipped), and
// flushes what's pending when ctx ends.
func Run(ctx context.Context) {
	now := time.Now().Unix()
	catchUp(now)
	prune(now)
	lastPrune := now
	for {
		next := (time.Now().Unix()/Fine + 1) * Fine
		t := time.NewTimer(time.Until(time.Unix(next, 0)))
		select {
		case <-ctx.Done():
			t.Stop()
			now := time.Now().Unix()
			flush(now - now%Fine)
			flushGuilds(now - now%Coarse)
			Close()
			return
		case <-t.C:
		}
		flush(next - Fine)
		maintain(next)
		if next-lastPrune >= Hourly {
			prune(next)
			lastPrune = next
		}
	}
}

// maintain rolls up every closed window since the last one rolled; guild
// counts gathered across skipped windows land in the latest one.
func maintain(now int64) {
	if cw := now - now%Coarse; cw > rolled[0].Load() {
		flushGuilds(cw - Coarse)
		rollup(Fine, Coarse, rolled[0].Load(), cw)
		rolled[0].Store(cw)
	}
	if h := now - now%Hourly; h > rolled[1].Load() {
		rollup(Coarse, Hourly, rolled[1].Load(), h)
		rolled[1].Store(h)
	}
}

// catchUp redoes the rollups a restart may have missed (idempotent) and
// builds guild_days once for data written before that table existed.
func catchUp(now int64) {
	if wdb == nil {
		return
	}
	start := time.Now()
	cw, h := now-now%Coarse, now-now%Hourly
	rollup(Fine, Coarse, now-FineTTL, cw)
	rolled[0].Store(cw)
	var last *int64
	wdb.Raw(`SELECT max(ts) FROM series WHERE res = ?`, Hourly).Scan(&last)
	from := now - TTL
	if last != nil {
		from = min(*last+Hourly, now-FineTTL)
	}
	rollup(Coarse, Hourly, from, h)
	rolled[1].Store(h)
	var days, counts int64
	wdb.Raw(`SELECT count(*) FROM (SELECT 1 FROM guild_days LIMIT 1)`).Scan(&days)
	wdb.Raw(`SELECT count(*) FROM (SELECT 1 FROM guild_counts LIMIT 1)`).Scan(&counts)
	if days == 0 && counts > 0 {
		if err := wdb.Exec(`INSERT INTO guild_days (day, guild_id, recv, replies, commands)
			SELECT ts - ts % ?, guild_id, sum(recv), sum(replies), sum(commands) FROM guild_counts GROUP BY 1, 2`, Day).Error; err != nil {
			logger.Errorf("metrics guild_days backfill: %v", err)
		}
	}
	if d := time.Since(start); d > time.Second {
		logger.Infof("metrics catch-up took %s", d.Round(time.Millisecond))
	}
}

// flush writes the counters gathered since the last flush into bucket ts.
// Writes add to an existing row, so a restart within one bucket keeps both halves.
func flush(ts int64) {
	type row struct {
		name  string
		value int64
	}
	var rows []row
	for c := range numCounters {
		if v := counters[c].Swap(0); v != 0 {
			rows = append(rows, row{counterNames[c], v})
		}
	}
	type hrow struct {
		name          string
		bucket, count int64
	}
	var hrows []hrow
	for h := range numHists {
		for b := range numBuckets {
			if v := hists[h][b].Swap(0); v != 0 {
				hrows = append(hrows, hrow{histNames[h], int64(b), v})
			}
		}
	}
	peak := trainsPeak.Swap(trains.Load())
	mu.Lock()
	events := eventsQueue
	eventsQueue = nil
	mu.Unlock()
	if wdb == nil || len(rows)+len(hrows)+len(events) == 0 && peak == 0 {
		return
	}
	err := wdb.Transaction(func(tx *gorm.DB) error {
		for _, r := range rows {
			if err := tx.Exec(`INSERT INTO series (res, name, ts, value) VALUES (?, ?, ?, ?)
				ON CONFLICT DO UPDATE SET value = value + excluded.value`, Fine, r.name, ts, r.value).Error; err != nil {
				return err
			}
		}
		if peak > 0 {
			if err := tx.Exec(`INSERT INTO series (res, name, ts, value) VALUES (?, ?, ?, ?)
				ON CONFLICT DO UPDATE SET value = max(value, excluded.value)`, Fine, trainActive, ts, peak).Error; err != nil {
				return err
			}
		}
		for _, r := range hrows {
			if err := tx.Exec(`INSERT INTO hist (res, name, ts, bucket, count) VALUES (?, ?, ?, ?, ?)
				ON CONFLICT DO UPDATE SET count = count + excluded.count`, Fine, r.name, ts, r.bucket, r.count).Error; err != nil {
				return err
			}
		}
		if len(events) == 0 {
			return nil
		}
		b, err := json.Marshal(events)
		if err != nil {
			return err
		}
		return tx.Exec(`INSERT INTO guild_events (ts, guild_id, name, kind)
			SELECT value->>'ts', value->>'guild_id', value->>'name', value->>'kind' FROM json_each(?)`, string(b)).Error
	})
	if err != nil {
		logger.Errorf("metrics flush: %v", err)
	}
}

func takeGuilds() map[string]*guildCounts {
	mu.Lock()
	defer mu.Unlock()
	g := guilds
	guilds = map[string]*guildCounts{}
	return g
}

// flushGuilds adds the pending per-guild counts to window ts and to its
// day, each as one statement over a JSON payload: modernc parses SQL on
// every Exec, so a statement per guild costs ~30µs each.
func flushGuilds(ts int64) {
	g := takeGuilds()
	if wdb == nil || len(g) == 0 {
		return
	}
	b, err := json.Marshal(g)
	if err == nil {
		err = wdb.Transaction(func(tx *gorm.DB) error {
			if err := tx.Exec(`INSERT INTO guild_counts (ts, guild_id, recv, replies, commands)
				SELECT ?, key, value->>0, value->>1, value->>2 FROM json_each(?) WHERE true
				ON CONFLICT DO UPDATE SET recv = recv + excluded.recv, replies = replies + excluded.replies, commands = commands + excluded.commands`,
				ts, string(b)).Error; err != nil {
				return err
			}
			return tx.Exec(`INSERT INTO guild_days (day, guild_id, recv, replies, commands)
				SELECT ?, key, value->>0, value->>1, value->>2 FROM json_each(?) WHERE true
				ON CONFLICT DO UPDATE SET recv = recv + excluded.recv, replies = replies + excluded.replies, commands = commands + excluded.commands`,
				ts-ts%Day, string(b)).Error
		})
	}
	if err != nil {
		logger.Errorf("metrics guild flush: %v", err)
	}
}

func placeholders(names []string) (string, []any) {
	args := make([]any, len(names))
	for i, n := range names {
		args[i] = n
	}
	return strings.TrimSuffix(strings.Repeat("?, ", len(names)), ", "), args
}

var (
	seriesNames = append(counterNames[:], trainActive)
	histNameSl  = histNames[:]
)

// rollup recomputes the dst-resolution rows of [from, to) from the src ones.
// It is idempotent; filtering by name lets the (res, name, ts) key seek.
func rollup(src, dst, from, to int64) {
	if wdb == nil || from >= to {
		return
	}
	from -= from % dst
	sIn, sArgs := placeholders(seriesNames)
	hIn, hArgs := placeholders(histNameSl)
	err := wdb.Transaction(func(tx *gorm.DB) error {
		args := append([]any{dst, dst, trainActive, src}, sArgs...)
		if err := tx.Exec(`INSERT INTO series (res, name, ts, value)
			SELECT ?, name, ts - ts % ?, CASE WHEN name = ? THEN max(value) ELSE sum(value) END
			FROM series WHERE res = ? AND name IN (`+sIn+`) AND ts >= ? AND ts < ? GROUP BY name, ts - ts % ?
			ON CONFLICT DO UPDATE SET value = excluded.value`, append(args, from, to, dst)...).Error; err != nil {
			return err
		}
		args = append([]any{dst, dst, src}, hArgs...)
		return tx.Exec(`INSERT INTO hist (res, name, ts, bucket, count)
			SELECT ?, name, ts - ts % ?, bucket, sum(count)
			FROM hist WHERE res = ? AND name IN (`+hIn+`) AND ts >= ? AND ts < ? GROUP BY name, ts - ts % ?, bucket
			ON CONFLICT DO UPDATE SET count = excluded.count`, append(args, from, to, dst)...).Error
	})
	if err != nil {
		logger.Errorf("metrics rollup %d→%d: %v", src, dst, err)
	}
}

func prune(now int64) {
	if wdb == nil {
		return
	}
	sIn, sArgs := placeholders(seriesNames)
	hIn, hArgs := placeholders(histNameSl)
	type del struct {
		sql string
		arg []any
	}
	var dels []del
	for _, r := range []struct{ res, ttl int64 }{{Fine, FineTTL}, {Coarse, TTL}, {Hourly, TTL}} {
		dels = append(dels,
			del{`DELETE FROM series WHERE res = ? AND name IN (` + sIn + `) AND ts < ?`, append(append([]any{r.res}, sArgs...), now-r.ttl)},
			del{`DELETE FROM hist WHERE res = ? AND name IN (` + hIn + `) AND ts < ?`, append(append([]any{r.res}, hArgs...), now-r.ttl)})
	}
	dels = append(dels,
		del{`DELETE FROM guild_counts WHERE ts < ?`, []any{now - GuildFineTTL}},
		del{`DELETE FROM guild_days WHERE day < ?`, []any{now - TTL}},
		del{`DELETE FROM guild_events WHERE ts < ?`, []any{now - TTL}})
	for _, d := range dels {
		if err := wdb.Exec(d.sql, d.arg...).Error; err != nil {
			logger.Errorf("metrics prune: %v", err)
		}
	}
}
