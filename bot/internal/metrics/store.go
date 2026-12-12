package metrics

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"rolando/internal/logger"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

const (
	Fine    = 10  // seconds per raw bucket
	Coarse  = 300 // seconds per rolled-up bucket
	FineTTL = 48 * 3600
	TTL     = 90 * 86400
)

var db *gorm.DB

var schema = []string{
	`CREATE TABLE IF NOT EXISTS series (res INTEGER NOT NULL, name TEXT NOT NULL, ts INTEGER NOT NULL, value INTEGER NOT NULL, PRIMARY KEY (res, name, ts)) WITHOUT ROWID`,
	`CREATE TABLE IF NOT EXISTS hist (res INTEGER NOT NULL, name TEXT NOT NULL, ts INTEGER NOT NULL, bucket INTEGER NOT NULL, count INTEGER NOT NULL, PRIMARY KEY (res, name, ts, bucket)) WITHOUT ROWID`,
	`CREATE TABLE IF NOT EXISTS guild_counts (ts INTEGER NOT NULL, guild_id TEXT NOT NULL, recv INTEGER NOT NULL, replies INTEGER NOT NULL, commands INTEGER NOT NULL, PRIMARY KEY (ts, guild_id)) WITHOUT ROWID`,
	`CREATE TABLE IF NOT EXISTS guild_events (ts INTEGER NOT NULL, guild_id TEXT NOT NULL, name TEXT NOT NULL, kind TEXT NOT NULL)`,
	`CREATE INDEX IF NOT EXISTS guild_events_ts ON guild_events (ts)`,
}

// Open opens (creating if needed) dir/metrics.db. Until it is called,
// recording works but nothing is persisted.
func Open(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	d, err := gorm.Open(sqlite.Open(filepath.Join(dir, "metrics.db")+"?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(10000)"),
		&gorm.Config{SkipDefaultTransaction: true, Logger: gormlogger.NewSlogLogger(slog.Default(), gormlogger.Config{
			LogLevel: gormlogger.Warn, SlowThreshold: time.Second})})
	if err != nil {
		return err
	}
	if sqlDB, err := d.DB(); err == nil {
		sqlDB.SetMaxOpenConns(2)
	}
	for _, s := range schema {
		if err := d.Exec(s).Error; err != nil {
			return err
		}
	}
	db = d
	return nil
}

// Run flushes every 10s bucket as it closes, rolls up and writes guild
// counts every 5min, prunes hourly, and flushes what's pending when ctx ends.
func Run(ctx context.Context) {
	now := time.Now().Unix()
	rollup(now-FineTTL, now-now%Coarse)
	prune(now)
	for {
		next := (time.Now().Unix()/Fine + 1) * Fine
		t := time.NewTimer(time.Until(time.Unix(next, 0)))
		select {
		case <-ctx.Done():
			t.Stop()
			now := time.Now().Unix()
			flush(now - now%Fine)
			flushGuilds(now - now%Coarse)
			if sqlDB, err := db.DB(); err == nil {
				sqlDB.Close()
			}
			return
		case <-t.C:
		}
		flush(next - Fine)
		if next%Coarse == 0 {
			rollup(next-Coarse, next)
			flushGuilds(next - Coarse)
		}
		if next%3600 == 0 {
			prune(next)
		}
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
	if db == nil || len(rows)+len(hrows)+len(events) == 0 && peak == 0 {
		return
	}
	err := db.Transaction(func(tx *gorm.DB) error {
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
		for _, e := range events {
			if err := tx.Exec(`INSERT INTO guild_events (ts, guild_id, name, kind) VALUES (?, ?, ?, ?)`,
				e.TS, e.GuildID, e.Name, e.Kind).Error; err != nil {
				return err
			}
		}
		return nil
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

func flushGuilds(ts int64) {
	g := takeGuilds()
	if db == nil || len(g) == 0 {
		return
	}
	err := db.Transaction(func(tx *gorm.DB) error {
		for id, c := range g {
			if err := tx.Exec(`INSERT INTO guild_counts (ts, guild_id, recv, replies, commands) VALUES (?, ?, ?, ?, ?)
				ON CONFLICT DO UPDATE SET recv = recv + excluded.recv, replies = replies + excluded.replies, commands = commands + excluded.commands`,
				ts, id, c[GuildRecv], c[GuildReplies], c[GuildCommands]).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		logger.Errorf("metrics guild flush: %v", err)
	}
}

// rollup recomputes the 5min rows of [from, to) from the 10s ones; it is
// idempotent, so startup reruns it to cover windows missed while down.
func rollup(from, to int64) {
	if db == nil {
		return
	}
	from -= from % Coarse
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`INSERT INTO series (res, name, ts, value)
			SELECT ?, name, ts - ts % ?, CASE WHEN name = ? THEN max(value) ELSE sum(value) END
			FROM series WHERE res = ? AND ts >= ? AND ts < ? GROUP BY name, ts - ts % ?
			ON CONFLICT DO UPDATE SET value = excluded.value`,
			Coarse, Coarse, trainActive, Fine, from, to, Coarse).Error; err != nil {
			return err
		}
		return tx.Exec(`INSERT INTO hist (res, name, ts, bucket, count)
			SELECT ?, name, ts - ts % ?, bucket, sum(count)
			FROM hist WHERE res = ? AND ts >= ? AND ts < ? GROUP BY name, ts - ts % ?, bucket
			ON CONFLICT DO UPDATE SET count = excluded.count`,
			Coarse, Coarse, Fine, from, to, Coarse).Error
	})
	if err != nil {
		logger.Errorf("metrics rollup: %v", err)
	}
}

func prune(now int64) {
	if db == nil {
		return
	}
	for _, q := range []struct {
		sql string
		arg []any
	}{
		{`DELETE FROM series WHERE (res = ? AND ts < ?) OR ts < ?`, []any{Fine, now - FineTTL, now - TTL}},
		{`DELETE FROM hist WHERE (res = ? AND ts < ?) OR ts < ?`, []any{Fine, now - FineTTL, now - TTL}},
		{`DELETE FROM guild_counts WHERE ts < ?`, []any{now - TTL}},
		{`DELETE FROM guild_events WHERE ts < ?`, []any{now - TTL}},
	} {
		if err := db.Exec(q.sql, q.arg...).Error; err != nil {
			logger.Errorf("metrics prune: %v", err)
		}
	}
}
