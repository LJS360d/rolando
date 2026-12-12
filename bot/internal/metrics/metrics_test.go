package metrics

import (
	"testing"
	"time"
)

func open(t *testing.T) {
	t.Helper()
	if err := Open(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			sqlDB.Close()
		}
		db = nil
	})
}

func TestFlushQueryRollup(t *testing.T) {
	open(t)
	now := time.Now()
	base := now.Unix() - now.Unix()%Coarse - Coarse

	Add(MsgRecv, 3)
	Inc(MsgStored)
	flush(base)
	Inc(MsgRecv)
	flush(base)
	Add(MsgRecv, 5)
	flush(base + Fine)

	q, err := NewQuery("messages", "", "", base, base+2*Fine, 0, now)
	if err != nil {
		t.Fatal(err)
	}
	r, err := Local(q)
	if err != nil {
		t.Fatal(err)
	}
	out := Render(q, r)
	recv := out["series"].(map[string]any)["recv"].([]int64)
	if q.Step != Fine || recv[0] != 4 || recv[1] != 5 {
		t.Fatalf("step %d recv %v", q.Step, recv)
	}

	rollup(base, base+Coarse)
	var v int64
	db.Raw(`SELECT value FROM series WHERE res = ? AND name = ? AND ts = ?`, Coarse, "msg_recv", base).Scan(&v)
	if v != 9 {
		t.Fatalf("rolled up %d, want 9", v)
	}
	rollup(base, base+Coarse)
	db.Raw(`SELECT value FROM series WHERE res = ? AND name = ? AND ts = ?`, Coarse, "msg_recv", base).Scan(&v)
	if v != 9 {
		t.Fatalf("rollup not idempotent: %d", v)
	}
}

func TestTrainPeak(t *testing.T) {
	open(t)
	ts := time.Now().Unix() / Fine * Fine
	TrainStarted()
	TrainStarted()
	TrainEnded()
	TrainEnded()
	flush(ts)
	var v int64
	db.Raw(`SELECT value FROM series WHERE name = ? AND ts = ?`, trainActive, ts).Scan(&v)
	if v != 2 {
		t.Fatalf("peak %d, want 2", v)
	}
}

func TestMergeAndTopGuilds(t *testing.T) {
	a := Result{Series: map[string]map[int64]int64{"recv": {10: 1}}, Guilds: []GuildCount{{GuildID: "a", Recv: 5}}}
	b := Result{Series: map[string]map[int64]int64{"recv": {10: 2, 20: 1}}, Guilds: []GuildCount{{GuildID: "b", Recv: 9}}}
	a.Merge(b)
	if a.Series["recv"][10] != 3 || a.Series["recv"][20] != 1 {
		t.Fatalf("merge %v", a.Series)
	}
	rows := Render(Query{Chart: "top-guilds", By: "recv"}, a)["rows"].([]GuildCount)
	if len(rows) != 2 || rows[0].GuildID != "b" {
		t.Fatalf("top %v", rows)
	}
}

func TestPercentile(t *testing.T) {
	if Percentile(make([]int64, numBuckets), 0.5) != nil {
		t.Fatal("want nil without samples")
	}
	h := make([]int64, numBuckets)
	h[5] = 100 // (20, 50] ms
	if p := *Percentile(h, 0.5); p != 35 {
		t.Fatalf("p50 %v, want 35", p)
	}
	h[numBuckets-1] = 1000
	if p := *Percentile(h, 0.99); p != 30000 {
		t.Fatalf("overflow p99 %v", p)
	}
}

func TestObserveBucket(t *testing.T) {
	Observe(LatGen, 30*time.Millisecond)
	if hists[LatGen][5].Swap(0) != 1 {
		t.Fatal("30ms not in (20, 50] bucket")
	}
}
