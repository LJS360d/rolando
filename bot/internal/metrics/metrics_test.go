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
	t.Cleanup(Close)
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

	rollup(Fine, Coarse, base, base+Coarse)
	var v int64
	db.Raw(`SELECT value FROM series WHERE res = ? AND name = ? AND ts = ?`, Coarse, "msg_recv", base).Scan(&v)
	if v != 9 {
		t.Fatalf("rolled up %d, want 9", v)
	}
	rollup(Fine, Coarse, base, base+Coarse)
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

func TestHourlyTierAndTopGuildEdges(t *testing.T) {
	open(t)
	now := time.Now()
	day := now.Unix() - now.Unix()%Day - 2*Day
	for i := range int64(4) {
		wdb.Exec(`INSERT INTO series (res, name, ts, value) VALUES (?, 'msg_recv', ?, 5)`, Coarse, day+i*Coarse)
	}
	rollup(Coarse, Hourly, day, day+Hourly)
	var v int64
	db.Raw(`SELECT value FROM series WHERE res = ? AND name = 'msg_recv' AND ts = ?`, Hourly, day).Scan(&v)
	if v != 20 {
		t.Fatalf("hourly %d, want 20", v)
	}

	q, err := NewQuery("messages", "", "", now.Unix()-30*Day, now.Unix(), 0, now)
	if err != nil || q.Res != Hourly || q.Step%Hourly != 0 || !q.Valid() {
		t.Fatalf("30d query %+v %v", q, err)
	}

	GuildInc("g", GuildRecv)
	flushGuilds(day + 23*Hourly)
	GuildInc("g", GuildRecv)
	GuildInc("g", GuildRecv)
	flushGuilds(day + Day + Hourly)
	cases := []struct {
		from, to int64
		want     int64
	}{
		{day, day + 2*Day, 3},
		{day + 12*Hourly, day + Day + 2*Hourly, 3},
		{day + Day, day + 2*Day, 2},
		{day + 23*Hourly + Coarse, day + Day + Hourly, 0},
	}
	for _, c := range cases {
		rows, err := queryTopGuilds(Query{From: c.from, To: c.to})
		var got int64
		if len(rows) > 0 {
			got = rows[0].Recv
		}
		if err != nil || got != c.want {
			t.Errorf("[%d, %d): recv %d (%v), want %d", c.from-day, c.to-day, got, err, c.want)
		}
	}
}

func TestMaintainCatchesUpSkippedWindows(t *testing.T) {
	open(t)
	now := time.Now().Unix()
	base := now - now%Hourly - Hourly
	rolled[0].Store(base)
	rolled[1].Store(base)
	t.Cleanup(func() { rolled[0].Store(0); rolled[1].Store(0) })
	for i := range int64(3) {
		Inc(MsgRecv)
		flush(base + i*Coarse)
	}
	maintain(base + 3*Coarse + Fine)
	var n int64
	db.Raw(`SELECT count(*) FROM series WHERE res = ? AND name = 'msg_recv' AND ts >= ?`, Coarse, base).Scan(&n)
	if n != 3 || rolled[0].Load() != base+3*Coarse {
		t.Fatalf("rolled %d windows up to %d", n, rolled[0].Load()-base)
	}
}

func TestNewQueryIsValidForPeers(t *testing.T) {
	now := time.Now()
	for _, chart := range []struct{ name, kind, by string }{
		{"messages", "", ""}, {"latency", "gen", ""}, {"guild-events", "", ""}, {"top-guilds", "", "recv"},
	} {
		for _, r := range []int64{3600, Day, 3 * Day, 7 * Day, 30 * Day, 90 * Day} {
			q, err := NewQuery(chart.name, chart.kind, chart.by, now.Unix()-r, now.Unix(), 0, now)
			if err != nil || !q.Valid() {
				t.Errorf("%s over %ds: %+v valid=%v err=%v", chart.name, r, q, q.Valid(), err)
			}
		}
	}
}
