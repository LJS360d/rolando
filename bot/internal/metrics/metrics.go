// Package metrics records per-node activity counters in memory and flushes
// them every 10s to DATA_DIR/metrics.db (see store.go).
package metrics

import (
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

type Counter int

const (
	MsgRecv Counter = iota
	MsgStored
	ReplySent
	ReplyEmpty
	ReplyGenError
	ReplySendError
	ReactionSent
	ReactionError
	Commands
	CommandErrors
	numCounters
)

var counterNames = [numCounters]string{
	"msg_recv", "msg_stored",
	"reply_sent", "reply_empty", "reply_gen_error", "reply_send_error",
	"reaction_sent", "reaction_error",
	"cmd", "cmd_error",
}

const trainActive = "train_active"

type Hist int

const (
	LatStored Hist = iota
	LatGen
	LatCmd
	numHists
)

var histNames = [numHists]string{"lat_stored", "lat_gen", "lat_cmd"}

// bucket i counts samples in (bounds[i-1], bounds[i]] ms; the last one is overflow
var bounds = [...]float64{1, 2, 5, 10, 20, 50, 100, 200, 500, 1000, 2000, 5000, 10000, 30000}

const numBuckets = len(bounds) + 1

type GuildField int

const (
	GuildRecv GuildField = iota
	GuildReplies
	GuildCommands
	numGuildFields
)

type guildCounts [numGuildFields]int64

type Event struct {
	TS      int64  `json:"ts"`
	GuildID string `json:"guild_id"`
	Name    string `json:"name"`
	Kind    string `json:"kind"`
}

var (
	counters    [numCounters]atomic.Int64
	hists       [numHists][numBuckets]atomic.Int64
	trains      atomic.Int64
	trainsPeak  atomic.Int64
	mu          sync.Mutex
	guilds      = map[string]*guildCounts{}
	eventsQueue []Event
)

func Inc(c Counter) { counters[c].Add(1) }

func Add(c Counter, n int64) { counters[c].Add(n) }

func Observe(h Hist, d time.Duration) {
	hists[h][sort.SearchFloat64s(bounds[:], float64(d)/float64(time.Millisecond))].Add(1)
}

func Since(h Hist, start time.Time) { Observe(h, time.Since(start)) }

func GuildInc(id string, f GuildField) {
	mu.Lock()
	defer mu.Unlock()
	g := guilds[id]
	if g == nil {
		g = &guildCounts{}
		guilds[id] = g
	}
	g[f]++
}

// TrainStarted and TrainEnded track concurrent /train runs; each bucket
// keeps the peak so runs shorter than 10s still show.
func TrainStarted() {
	n := trains.Add(1)
	for {
		p := trainsPeak.Load()
		if n <= p || trainsPeak.CompareAndSwap(p, n) {
			return
		}
	}
}

func TrainEnded() { trains.Add(-1) }

func GuildJoined(id, name string) { event(id, name, "join") }

func GuildLeft(id, name string) { event(id, name, "leave") }

func event(id, name, kind string) {
	mu.Lock()
	defer mu.Unlock()
	eventsQueue = append(eventsQueue, Event{TS: time.Now().Unix(), GuildID: id, Name: name, Kind: kind})
}
