package diff

import (
	"net/http"
	"testing"
	"time"
)

func TestCompareHeaders(t *testing.T) {
	c, err := Rules{IgnoreHeaders: []string{"x-served-by"}, Presets: []string{"uuid"}}.Compile()
	if err != nil {
		t.Fatal(err)
	}
	primary := http.Header{
		"Date": {"Mon"}, "Connection": {"close"}, "Content-Length": {"5"}, "X-Served-By": {"a"},
		"X-Request-Id": {"6f1c2a34-0000-4000-8000-000000000001"},
		"Same":         {"1", "2"}, "Changed": {"1", "2"}, "Gone": {"x"},
	}
	shadow := http.Header{
		"Date": {"Tue"}, "Keep-Alive": {"1"}, "Content-Length": {"6"}, "X-Served-By": {"b"},
		"X-Request-Id": {"6f1c2a34-0000-4000-8000-000000000002"},
		"Same":         {"1", "2"}, "Changed": {"2", "1"}, "New": {"x"},
	}
	if got, want := summary(c.Compare(Response{Header: primary}, Response{Header: shadow})), "changed Changed\nmissing Gone\nextra New"; got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestCompareLatency(t *testing.T) {
	const ms = time.Millisecond
	for _, tc := range []struct {
		name            string
		limits          Latency
		primary, shadow time.Duration
		want            string
	}{
		{"no limits", Latency{}, ms, time.Hour, ""},
		{"within delta", Latency{MaxDeltaMS: 50}, 10 * ms, 60 * ms, ""},
		{"over delta", Latency{MaxDeltaMS: 50}, 10 * ms, 61 * ms, "changed max_delta_ms"},
		{"within ratio", Latency{MaxRatio: 2}, 10 * ms, 20 * ms, ""},
		{"over ratio", Latency{MaxRatio: 2}, 10 * ms, 21 * ms, "changed max_ratio"},
		{"either limit counts", Latency{MaxDeltaMS: 50, MaxRatio: 2}, 10 * ms, 30 * ms, "changed max_ratio"},
		{"faster is fine", Latency{MaxDeltaMS: 1, MaxRatio: 1}, 100 * ms, ms, ""},
		{"unknown primary", Latency{MaxRatio: 2}, 0, ms, ""},
	} {
		c, err := Rules{Latency: tc.limits}.Compile()
		if err != nil {
			t.Fatal(err)
		}
		if got := summary(c.Compare(Response{Latency: tc.primary}, Response{Latency: tc.shadow})); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestInvalidLatencyLimits(t *testing.T) {
	for _, l := range []Latency{{MaxDeltaMS: -1}, {MaxRatio: 0.5}, {MaxRatio: -1}} {
		if _, err := (Rules{Latency: l}).Compile(); err == nil {
			t.Errorf("%+v was accepted", l)
		}
	}
}
