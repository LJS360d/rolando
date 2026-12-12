package httpapi

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"rolando/internal/cluster"
	"rolando/internal/config"
	"rolando/internal/metrics"

	"github.com/disgoorg/snowflake/v2"
)

// metrics serves one admin chart: the coordinator resolves the buckets,
// every node answers already bucketed, and the sum is rendered here.
func (s *Server) metrics(w http.ResponseWriter, r *http.Request) {
	if !requireOwner(w, r) {
		return
	}
	v := r.URL.Query()
	num := func(k string) int64 { n, _ := strconv.ParseInt(v.Get(k), 10, 64); return n }
	q, err := metrics.NewQuery(r.PathValue("chart"), v.Get("kind"), v.Get("by"), num("from"), num("to"), num("since"), time.Now())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	node := -1
	if v.Has("node") {
		if node, err = strconv.Atoi(v.Get("node")); err != nil || node < 0 || node >= config.NodeCount {
			http.Error(w, "bad node", http.StatusBadRequest)
			return
		}
	}

	nodeErrs := map[int]string{}
	var res metrics.Result
	if node < 0 || node == config.NodeIndex {
		local, err := s.localMetrics(q)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		res.Merge(local)
	}
	paths := map[int]string{}
	for n := range config.NodeCount {
		if n != config.NodeIndex && (node < 0 || n == node) {
			paths[n] = "/node/metrics?" + encodeQuery(q)
		}
	}
	if len(paths) > 0 {
		remote, errs := cluster.GetJSONEach[metrics.Result](r.Context(), paths)
		for _, rr := range remote {
			res.Merge(rr)
		}
		for n, err := range errs {
			nodeErrs[n] = err.Error()
		}
	}
	body := metrics.Render(q, res)
	body["nodes"] = config.NodeCount
	body["errors"] = nodeErrs
	writeJSON(w, body)
}

func (s *Server) nodeMetrics(w http.ResponseWriter, r *http.Request) {
	var q metrics.Query
	if err := json.Unmarshal([]byte(r.URL.Query().Get("q")), &q); err != nil || q.Step <= 0 {
		http.Error(w, "bad query", http.StatusBadRequest)
		return
	}
	res, err := s.localMetrics(q)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, res)
}

func encodeQuery(q metrics.Query) string {
	b, _ := json.Marshal(q)
	return url.Values{"q": {string(b)}}.Encode()
}

// localMetrics names this node's top guilds; only the owner node counts a guild.
func (s *Server) localMetrics(q metrics.Query) (metrics.Result, error) {
	res, err := metrics.Local(q)
	for i, g := range res.Guilds {
		res.Guilds[i].Name = s.guildName(g.GuildID)
	}
	return res, err
}

func (s *Server) guildName(id string) string {
	if sf, err := snowflake.Parse(id); err == nil {
		if g, ok := s.client.Caches.Guild(sf); ok {
			return g.Name
		}
	}
	if cfg, err := s.chains.Guilds.PeekConfig(id); err == nil && cfg.Name != "" {
		return cfg.Name
	}
	return id
}
