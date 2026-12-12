package metrics

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

const (
	MaxPoints = 720
	maxEvents = 1000
	topGuilds = 10
)

type seriesKey struct{ key, name string }

var charts = map[string][]seriesKey{
	"messages":  {{"recv", "msg_recv"}, {"stored", "msg_stored"}},
	"replies":   {{"sent", "reply_sent"}, {"empty", "reply_empty"}, {"gen_error", "reply_gen_error"}, {"send_error", "reply_send_error"}},
	"reactions": {{"sent", "reaction_sent"}, {"error", "reaction_error"}},
	"commands":  {{"total", "cmd"}, {"errors", "cmd_error"}},
	"train":     {{"active", trainActive}},
}

var latencyKinds = map[string]string{"stored": "lat_stored", "gen": "lat_gen", "cmd": "lat_cmd"}

var guildSort = map[string]func(GuildCount) int64{
	"recv":     func(g GuildCount) int64 { return g.Recv },
	"replies":  func(g GuildCount) int64 { return g.Replies },
	"commands": func(g GuildCount) int64 { return g.Commands },
}

// Query is one chart request, resolved to buckets every node agrees on.
type Query struct {
	Chart string `json:"chart"`
	Kind  string `json:"kind,omitempty"`
	By    string `json:"by,omitempty"`
	From  int64  `json:"from"`
	To    int64  `json:"to"`
	Step  int64  `json:"step"`
	Res   int64  `json:"res"`
}

// NewQuery picks the resolution (10s while it's kept, else 5min, or hourly
// once the step allows) and a step giving at most MaxPoints buckets; since
// narrows From for polling.
func NewQuery(chart, kind, by string, from, to, since int64, now time.Time) (Query, error) {
	q := Query{Chart: chart, Kind: kind, By: by}
	switch chart {
	case "latency":
		if _, ok := latencyKinds[kind]; !ok {
			return q, errors.New("kind must be stored, gen or cmd")
		}
	case "top-guilds":
		if _, ok := guildSort[by]; !ok {
			return q, errors.New("by must be recv, replies or commands")
		}
	case "guild-events":
	default:
		if _, ok := charts[chart]; !ok {
			return q, fmt.Errorf("unknown chart %q", chart)
		}
	}
	if to <= 0 || to > now.Unix() {
		to = now.Unix()
	}
	if from <= 0 || from >= to {
		return q, errors.New("from must be before to")
	}
	from = max(from, now.Unix()-TTL)
	q.Res = Fine
	if from < now.Unix()-FineTTL {
		q.Res = Coarse
	}
	n := (to - from + q.Res - 1) / q.Res
	q.Step = q.Res * max(1, (n+MaxPoints-1)/MaxPoints)
	if q.Res == Coarse && q.Step >= Hourly {
		q.Res, q.Step = Hourly, (q.Step+Hourly-1)/Hourly*Hourly
	}
	switch chart {
	case "guild-events":
		q.Step = Day
	case "top-guilds":
		q.Res, q.Step = Coarse, Coarse
	}
	q.From = from - from%q.Step
	q.To = to - to%q.Step + q.Step
	if since > q.From {
		q.From = since - since%q.Step
	}
	return q, nil
}

type GuildCount struct {
	GuildID  string `json:"guild_id"`
	Name     string `json:"name"`
	Recv     int64  `json:"recv"`
	Replies  int64  `json:"replies"`
	Commands int64  `json:"commands"`
}

// Result is one node's answer, already bucketed by the query step so
// nodes merge by plain addition.
type Result struct {
	Series map[string]map[int64]int64 `json:"series,omitempty"`
	Hist   map[int64][]int64          `json:"hist,omitempty"`
	Events []Event                    `json:"events,omitempty"`
	Guilds []GuildCount               `json:"guilds,omitempty"`
}

// Valid reports whether a query (as received from a peer) has a known
// resolution and stays within MaxPoints; top-guilds has no points, only a
// 5min-aligned range.
func (q Query) Valid() bool {
	if q.Chart == "top-guilds" {
		return q.Res == Coarse && q.Step == Coarse && q.To > q.From
	}
	return (q.Res == Fine || q.Res == Coarse || q.Res == Hourly) && q.Step >= q.Res && q.Step%q.Res == 0 &&
		q.To > q.From && (q.To-q.From)/q.Step <= MaxPoints+2
}

// rolledTo is where tier i's rollups end; before Run tracks it, assume up to date.
func rolledTo(i int, res int64) int64 {
	if t := rolled[i].Load(); t > 0 {
		return t
	}
	now := time.Now().Unix()
	return now - now%res
}

// resFilter reads q.Res rows where they exist and the finer tiers for the
// tail not rolled up yet.
func resFilter(q Query) (string, []any) {
	switch q.Res {
	case Fine:
		return "res = ?", []any{Fine}
	case Coarse:
		cw := rolledTo(0, Coarse)
		return "((res = ? AND ts < ?) OR (res = ? AND ts >= ?))", []any{Coarse, cw, Fine, cw}
	}
	cw, h := rolledTo(0, Coarse), rolledTo(1, Hourly)
	return "((res = ? AND ts < ?) OR (res = ? AND ts >= ? AND ts < ?) OR (res = ? AND ts >= ?))",
		[]any{Hourly, h, Coarse, h, cw, Fine, cw}
}

// queryTopGuilds sums whole days from guild_days and the partial-day edges from
// the 5min rows; past their retention the edges round out to whole days.
func queryTopGuilds(q Query) ([]GuildCount, error) {
	from, to := q.From, q.To
	now := time.Now().Unix()
	lo, hi := (from+Day-1)/Day*Day, to-to%Day
	if from < now-GuildFineTTL {
		lo = from - from%Day
	}
	type part struct {
		table, col string
		from, to   int64
	}
	parts := []part{{"guild_counts", "ts", from, to}}
	if lo < hi {
		parts = []part{{"guild_days", "day", lo, hi}, {"guild_counts", "ts", from, lo}, {"guild_counts", "ts", hi, to}}
	}
	var branches []string
	var args []any
	for _, p := range parts {
		if p.from < p.to {
			branches = append(branches, `SELECT guild_id, recv, replies, commands FROM `+p.table+` WHERE `+p.col+` >= ? AND `+p.col+` < ?`)
			args = append(args, p.from, p.to)
		}
	}
	if len(branches) == 0 {
		return nil, nil
	}
	src := branches[0]
	if len(branches) > 1 {
		src = strings.Join(branches, " UNION ALL ")
	}
	var rows []GuildCount
	err := db.Raw(`SELECT guild_id, sum(recv) AS recv, sum(replies) AS replies, sum(commands) AS commands FROM (`+src+`) GROUP BY guild_id`, args...).Scan(&rows).Error
	return rows, err
}

type pendingGuild struct {
	id string
	c  guildCounts
}

// pendingGuilds copies the counts not flushed yet, so merging them doesn't
// hold the recorder's lock.
func pendingGuilds() []pendingGuild {
	mu.Lock()
	defer mu.Unlock()
	out := make([]pendingGuild, 0, len(guilds))
	for id, c := range guilds {
		out = append(out, pendingGuild{id, *c})
	}
	return out
}

func Local(q Query) (Result, error) {
	var r Result
	if db == nil {
		return r, errors.New("metrics not open")
	}
	rf, rargs := resFilter(q)
	switch q.Chart {
	case "latency":
		var rows []struct{ B, Bucket, N int64 }
		err := db.Raw(`SELECT ts - ts % ? AS b, bucket, sum(count) AS n FROM hist
			WHERE name = ? AND ts >= ? AND ts < ? AND `+rf+` GROUP BY b, bucket`,
			append([]any{q.Step, latencyKinds[q.Kind], q.From, q.To}, rargs...)...).Scan(&rows).Error
		r.Hist = map[int64][]int64{}
		for _, row := range rows {
			if row.Bucket < 0 || row.Bucket >= int64(numBuckets) {
				continue
			}
			if r.Hist[row.B] == nil {
				r.Hist[row.B] = make([]int64, numBuckets)
			}
			r.Hist[row.B][row.Bucket] += row.N
		}
		return r, err
	case "guild-events":
		err := db.Raw(`SELECT ts, guild_id, name, kind FROM guild_events WHERE ts >= ? AND ts < ? ORDER BY ts DESC LIMIT ?`,
			q.From, q.To, maxEvents).Scan(&r.Events).Error
		return r, err
	case "top-guilds":
		rows, err := queryTopGuilds(q)
		if err != nil {
			return r, err
		}
		if now := time.Now().Unix(); q.To > now-now%Coarse {
			byID := make(map[string]int, len(rows))
			for i, g := range rows {
				byID[g.GuildID] = i
			}
			for _, p := range pendingGuilds() {
				i, ok := byID[p.id]
				if !ok {
					i = len(rows)
					rows = append(rows, GuildCount{GuildID: p.id})
				}
				rows[i].Recv += p.c[GuildRecv]
				rows[i].Replies += p.c[GuildReplies]
				rows[i].Commands += p.c[GuildCommands]
			}
		}
		r.Guilds = top(rows, q.By)
		return r, nil
	}
	names := map[string]string{}
	args := []any{q.Step, trainActive}
	in := ""
	for _, s := range charts[q.Chart] {
		names[s.name] = s.key
		if in != "" {
			in += ", "
		}
		in += "?"
		args = append(args, s.name)
	}
	var rows []struct {
		Name string
		B, V int64
	}
	err := db.Raw(`SELECT name, ts - ts % ? AS b, CASE WHEN name = ? THEN max(value) ELSE sum(value) END AS v FROM series
		WHERE name IN (`+in+`) AND ts >= ? AND ts < ? AND `+rf+` GROUP BY name, b`,
		append(append(args, q.From, q.To), rargs...)...).Scan(&rows).Error
	r.Series = map[string]map[int64]int64{}
	for _, row := range rows {
		k := names[row.Name]
		if r.Series[k] == nil {
			r.Series[k] = map[int64]int64{}
		}
		r.Series[k][row.B] = row.V
	}
	return r, err
}

func top(rows []GuildCount, by string) []GuildCount {
	key := guildSort[by]
	slices.SortFunc(rows, func(a, b GuildCount) int { return cmp.Compare(key(b), key(a)) })
	return rows[:min(len(rows), topGuilds)]
}

// Merge adds other into r. A guild is only counted by its owner node, so
// concatenating per-node top lists keeps the cluster top exact.
func (r *Result) Merge(o Result) {
	for k, pts := range o.Series {
		if r.Series == nil {
			r.Series = map[string]map[int64]int64{}
		}
		if r.Series[k] == nil {
			r.Series[k] = map[int64]int64{}
		}
		for ts, v := range pts {
			r.Series[k][ts] += v
		}
	}
	for ts, counts := range o.Hist {
		if r.Hist == nil {
			r.Hist = map[int64][]int64{}
		}
		if r.Hist[ts] == nil {
			r.Hist[ts] = make([]int64, numBuckets)
		}
		for i := range min(len(counts), numBuckets) {
			r.Hist[ts][i] += counts[i]
		}
	}
	r.Events = append(r.Events, o.Events...)
	r.Guilds = append(r.Guilds, o.Guilds...)
}

// Render turns the merged result into the chart's JSON body.
func Render(q Query, r Result) map[string]any {
	switch q.Chart {
	case "guild-events":
		var days, joins, leaves []int64
		idx := map[int64]int{}
		for d := q.From; d < q.To; d += q.Step {
			idx[d] = len(days)
			days = append(days, d)
			joins = append(joins, 0)
			leaves = append(leaves, 0)
		}
		for _, e := range r.Events {
			i, ok := idx[e.TS-e.TS%q.Step]
			if !ok {
				continue
			}
			if e.Kind == "join" {
				joins[i]++
			} else {
				leaves[i]++
			}
		}
		slices.SortFunc(r.Events, func(a, b Event) int { return cmp.Compare(b.TS, a.TS) })
		events := r.Events[:min(len(r.Events), maxEvents)]
		if events == nil {
			events = []Event{}
		}
		return map[string]any{"days": days, "joins": joins, "leaves": leaves, "events": events}
	case "top-guilds":
		rows := top(r.Guilds, q.By)
		if rows == nil {
			rows = []GuildCount{}
		}
		return map[string]any{"rows": rows}
	}
	var ts []int64
	for t := q.From; t < q.To; t += q.Step {
		ts = append(ts, t)
	}
	series := map[string]any{}
	if q.Chart == "latency" {
		p50, p95, p99, count := make([]*float64, len(ts)), make([]*float64, len(ts)), make([]*float64, len(ts)), make([]int64, len(ts))
		for i, t := range ts {
			h := r.Hist[t]
			p50[i], p95[i], p99[i] = Percentile(h, 0.5), Percentile(h, 0.95), Percentile(h, 0.99)
			for _, n := range h {
				count[i] += n
			}
		}
		series["p50"], series["p95"], series["p99"], series["count"] = p50, p95, p99, count
	} else {
		for _, s := range charts[q.Chart] {
			vals := make([]int64, len(ts))
			for i, t := range ts {
				vals[i] = r.Series[s.key][t]
			}
			series[s.key] = vals
		}
	}
	if ts == nil {
		ts = []int64{}
	}
	return map[string]any{"step": q.Step, "ts": ts, "series": series}
}

// Percentile interpolates linearly inside the bucket holding quantile p;
// nil without samples. Overflow samples report the last bound.
func Percentile(h []int64, p float64) *float64 {
	var total int64
	for _, n := range h {
		total += n
	}
	if total == 0 {
		return nil
	}
	rank := p * float64(total)
	var seen float64
	for i, n := range h {
		if n == 0 || seen+float64(n) < rank {
			seen += float64(n)
			continue
		}
		if i >= len(bounds) {
			v := bounds[len(bounds)-1]
			return &v
		}
		lo := 0.0
		if i > 0 {
			lo = bounds[i-1]
		}
		v := lo + (bounds[i]-lo)*math.Max(0, rank-seen)/float64(n)
		v = math.Round(v*100) / 100
		return &v
	}
	v := bounds[len(bounds)-1]
	return &v
}
