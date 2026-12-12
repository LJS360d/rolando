package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"rolando/internal/metrics"
)

func TestMetricsEndpoint(t *testing.T) {
	if err := metrics.Open(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	s := NewServer(nil, nil)
	w := httptest.NewRecorder()
	setSession(w, &Session{UserID: "1", Owner: true})
	cookie := w.Result().Cookies()[0]

	get := func(path string) (int, map[string]any) {
		r := httptest.NewRequest("GET", path, nil)
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		s.public().ServeHTTP(w, r)
		var body map[string]any
		json.Unmarshal(w.Body.Bytes(), &body)
		return w.Code, body
	}
	now := time.Now().Unix()
	code, body := get(fmt.Sprintf("/api/admin/metrics/messages?from=%d&to=%d", now-3600, now))
	if code != 200 || body["step"].(float64) != 10 || len(body["ts"].([]any)) < 360 {
		t.Fatalf("messages %d %v", code, body["step"])
	}
	if _, ok := body["series"].(map[string]any)["stored"]; !ok {
		t.Fatal("missing stored series")
	}
	code, body = get(fmt.Sprintf("/api/admin/metrics/latency?kind=gen&from=%d&to=%d", now-7*86400, now))
	if code != 200 || body["step"].(float64) != 900 {
		t.Fatalf("latency 7d %d step %v", code, body["step"])
	}
	if code, _ = get(fmt.Sprintf("/api/admin/metrics/latency?from=%d&to=%d", now-60, now)); code != 400 {
		t.Fatalf("latency without kind: %d", code)
	}
	if code, body = get(fmt.Sprintf("/api/admin/metrics/guild-events?from=%d&to=%d", now-7*86400, now)); code != 200 || len(body["days"].([]any)) < 7 {
		t.Fatalf("guild-events %d %v", code, body)
	}

	for _, chart := range []string{"top-guilds", "latency", "messages"} {
		q, err := metrics.NewQuery(chart, "gen", "recv", now-90*86400, now, 0, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		s.nodeMetrics(w, httptest.NewRequest("GET", "/node/metrics?"+encodeQuery(q), nil))
		if w.Code != 200 {
			t.Fatalf("peer %s 90d: %d %s", chart, w.Code, w.Body)
		}
	}
}
