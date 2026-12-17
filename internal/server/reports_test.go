package server

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/SadisticGG/switchyard/internal/usage/usagetest"
)

func TestUsageReports(t *testing.T) {
	env := newTestEnv(t, true)
	if err := env.usage.WriteEvents(context.Background(), usagetest.Fixture("key_a", "key_b")); err != nil {
		t.Fatal(err)
	}
	hour := url.Values{
		"since": {usagetest.T0.Format(time.RFC3339)},
		"until": {usagetest.T0.Add(time.Hour).Format(time.RFC3339)},
	}
	get := func(path string, v url.Values) *http.Response {
		t.Helper()
		return do(t, env.srv, http.MethodGet, path+"?"+v.Encode(), adminToken, "")
	}
	with := func(kv ...string) url.Values {
		v := url.Values{}
		for k, vs := range hour {
			v[k] = vs
		}
		for i := 0; i < len(kv); i += 2 {
			v.Set(kv[i], kv[i+1])
		}
		return v
	}

	summary := decode[struct {
		Totals struct {
			Requests     int64   `json:"requests"`
			CostUSD      float64 `json:"cost_usd"`
			LatencyP95Ms float64 `json:"latency_p95_ms"`
		} `json:"totals"`
	}](t, get("/admin/usage/summary", hour))
	if summary.Totals.Requests != 8 || summary.Totals.CostUSD != 0.0017 || summary.Totals.LatencyP95Ms != 575 {
		t.Errorf("summary = %+v", summary.Totals)
	}

	series := decode[struct {
		StepSeconds int `json:"step_seconds"`
		Buckets     []struct {
			Start    time.Time `json:"start"`
			Requests int64     `json:"requests"`
			CostUSD  float64   `json:"cost_usd"`
		} `json:"buckets"`
	}](t, get("/admin/usage/series", hour))
	if series.StepSeconds != 60 || len(series.Buckets) != 60 || series.Buckets[1].Requests != 1 || series.Buckets[1].CostUSD != 0.0003 {
		t.Errorf("auto step series: step %d, %d buckets, bucket 1 = %+v", series.StepSeconds, len(series.Buckets), series.Buckets[1])
	}
	quarter := decode[struct {
		Buckets []struct{ Requests int64 } `json:"buckets"`
	}](t, get("/admin/usage/series", with("step", "15m")))
	if len(quarter.Buckets) != 4 || quarter.Buckets[0].Requests != 3 {
		t.Errorf("15m series = %+v", quarter.Buckets)
	}

	breakdown := decode[struct {
		Groups []struct {
			Key      string  `json:"key"`
			SavedUSD float64 `json:"saved_usd"`
		} `json:"groups"`
	}](t, get("/admin/usage/breakdown", with("by", "provider", "cache", "hit")))
	if len(breakdown.Groups) != 1 || breakdown.Groups[0].Key != "cache" || breakdown.Groups[0].SavedUSD != 0.0004 {
		t.Errorf("breakdown of cache hits = %+v", breakdown.Groups)
	}

	type page struct {
		Data []struct {
			ID        int64  `json:"id"`
			Status    int    `json:"status"`
			LatencyMs int64  `json:"latency_ms"`
			KeyID     string `json:"key_id"`
		} `json:"data"`
		NextBefore *int64 `json:"next_before"`
	}
	first := decode[page](t, get("/admin/requests", with("limit", "5")))
	if len(first.Data) != 5 || first.Data[0].LatencyMs != 600 || first.NextBefore == nil || *first.NextBefore != first.Data[4].ID {
		t.Fatalf("first page = %+v", first)
	}
	last := decode[page](t, get("/admin/requests", with("limit", "5", "before", "4")))
	if len(last.Data) != 3 || last.NextBefore != nil {
		t.Errorf("last page = %+v", last)
	}
	errs := decode[page](t, get("/admin/requests", with("status", "error")))
	if len(errs.Data) != 1 || errs.Data[0].Status != 502 || errs.Data[0].KeyID != "key_b" {
		t.Errorf("errors = %+v", errs)
	}

	for _, bad := range []url.Values{
		with("since", "yesterday"),
		with("until", usagetest.T0.Add(-time.Hour).Format(time.RFC3339)),
		with("cache", "maybe"),
		with("status", "ok"),
		with("limit", "0"),
		with("before", "x"),
	} {
		if resp := get("/admin/requests", bad); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%v: status %d, want 400", bad, resp.StatusCode)
		}
	}
	if resp := get("/admin/usage/series", with("step", "1s")); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("1s step: %d", resp.StatusCode)
	}
	if resp := get("/admin/usage/breakdown", with("by", "colour")); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("bad dimension: %d", resp.StatusCode)
	}
	if resp := do(t, env.srv, http.MethodGet, "/admin/requests", "", ""); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("without admin token: %d", resp.StatusCode)
	}
}

func TestAutoStep(t *testing.T) {
	for span, want := range map[time.Duration]time.Duration{
		time.Hour:           time.Minute,
		6 * time.Hour:       15 * time.Minute,
		24 * time.Hour:      30 * time.Minute,
		7 * 24 * time.Hour:  3 * time.Hour,
		90 * 24 * time.Hour: 24 * time.Hour,
	} {
		if got := autoStep(span); got != want {
			t.Errorf("autoStep(%v) = %v, want %v", span, got, want)
		}
	}
}
