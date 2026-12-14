package server

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

type trafficTotals struct {
	Requests          int64   `json:"requests"`
	ErrorRatePct      float64 `json:"error_rate_pct"`
	AvgLatencyMS      float64 `json:"avg_latency_ms"`
	HTTPIngressBytes  int64   `json:"http_ingress_bytes"`
	HTTPEgressBytes   int64   `json:"http_egress_bytes"`
	MeshRxBytesPerSec float64 `json:"mesh_rx_bytes_per_sec"`
	MeshTxBytesPerSec float64 `json:"mesh_tx_bytes_per_sec"`
}

type trafficEndpointRow struct {
	Service      string  `json:"service"`
	Subdomain    string  `json:"subdomain"`
	Requests     int64   `json:"requests"`
	Errors4xx5xx int64   `json:"errors_4xx_5xx"`
	ErrorRatePct float64 `json:"error_rate_pct"`
	AvgLatencyMS float64 `json:"avg_latency_ms"`
	IngressBytes int64   `json:"ingress_bytes"`
	EgressBytes  int64   `json:"egress_bytes"`
}

type trafficTimelinePoint struct {
	Timestamp         string  `json:"timestamp"`
	RequestsPerSec    float64 `json:"requests_per_sec"`
	ErrorsPerSec      float64 `json:"errors_per_sec"`
	AvgLatencyMS      float64 `json:"avg_latency_ms"`
	IngressBytesPerS  float64 `json:"ingress_bytes_per_sec"`
	EgressBytesPerS   float64 `json:"egress_bytes_per_sec"`
	MeshRxBytesPerSec float64 `json:"mesh_rx_bytes_per_sec"`
	MeshTxBytesPerSec float64 `json:"mesh_tx_bytes_per_sec"`
	HostRxBytesPerSec float64 `json:"host_rx_bytes_per_sec"`
	HostTxBytesPerSec float64 `json:"host_tx_bytes_per_sec"`
}

type trafficFilters struct {
	Services   []string `json:"services"`
	Subdomains []string `json:"subdomains"`
}

type trafficDashboardResponse struct {
	Window      string                 `json:"window"`
	Since       string                 `json:"since"`
	GeneratedAt string                 `json:"generated_at"`
	Totals      trafficTotals          `json:"totals"`
	ByEndpoint  []trafficEndpointRow   `json:"by_endpoint"`
	Timeline    []trafficTimelinePoint `json:"timeline"`
	Filters     trafficFilters         `json:"filters"`
}

func registerTrafficTelemetryRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/telemetry/traffic", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		q := r.URL.Query()
		now := time.Now().UTC()
		winLabel, winDur, bucketDur := telemetry.ParseMachineWindow(q.Get("window"))
		since := now.Add(-winDur)
		serviceFilter := strings.TrimSpace(q.Get("service"))
		subdomainFilter := strings.TrimSpace(q.Get("subdomain"))

		resp := trafficDashboardResponse{
			Window:      winLabel,
			Since:       since.Format(time.RFC3339),
			GeneratedAt: now.Format(time.RFC3339),
			ByEndpoint:  []trafficEndpointRow{},
			Timeline:    []trafficTimelinePoint{},
			Filters:     trafficFilters{Services: []string{}, Subdomains: []string{}},
		}
		cli, ok := newObsQueryClient(fleet)
		if !ok {
			writeJSONForRequest(w, r, http.StatusOK, resp)
			return nil
		}

		winExpr := winLabel
		allRows, err := queryTrafficEndpoints(r.Context(), cli, winExpr)
		if err != nil {
			return &core.FleetError{Msg: "query traffic telemetry: " + err.Error(), Status: http.StatusBadGateway}
		}
		resp.Filters = collectTrafficFilters(allRows)
		filteredRows := filterTrafficRows(allRows, serviceFilter, subdomainFilter)
		resp.ByEndpoint = filteredRows
		resp.Totals = summarizeTrafficTotals(filteredRows)
		resp.Timeline = queryTrafficTimeline(r.Context(), cli, serviceFilter, subdomainFilter, since, now, max(bucketDur, time.Minute))
		if n := len(resp.Timeline); n > 0 {
			resp.Totals.MeshRxBytesPerSec = resp.Timeline[n-1].MeshRxBytesPerSec
			resp.Totals.MeshTxBytesPerSec = resp.Timeline[n-1].MeshTxBytesPerSec
		}
		writeJSONForRequest(w, r, http.StatusOK, resp)
		return nil
	}))
}

func queryTrafficEndpoints(ctx context.Context, cli *obsQueryClient, winExpr string) ([]trafficEndpointRow, error) {
	type key struct {
		service   string
		subdomain string
	}
	type acc struct {
		reqs    float64
		errs    float64
		durSec  float64
		ingress float64
		egress  float64
	}
	byKey := map[key]*acc{}
	ensure := func(m map[string]string) *acc {
		k := key{
			service:   cmp.Or(strings.TrimSpace(m["service"]), "serve"),
			subdomain: cmp.Or(strings.TrimSpace(m["subdomain"]), "root"),
		}
		a := byKey[k]
		if a == nil {
			a = &acc{}
			byKey[k] = a
		}
		return a
	}

	reqsVec, err := cli.QueryVMInstant(ctx, fmt.Sprintf(`sum by (service, subdomain, status_class) (increase(fleet_http_requests_total[%s]))`, winExpr))
	if err != nil {
		return nil, err
	}
	for _, s := range reqsVec {
		a := ensure(s.Metric)
		a.reqs += s.Value
		sc := strings.TrimSpace(s.Metric["status_class"])
		if sc == "4xx" || sc == "5xx" {
			a.errs += s.Value
		}
	}
	if durVec, dErr := cli.QueryVMInstant(ctx, fmt.Sprintf(`sum by (service, subdomain) (increase(fleet_http_request_duration_seconds_sum[%s]))`, winExpr)); dErr == nil {
		for _, s := range durVec {
			ensure(s.Metric).durSec += s.Value
		}
	}
	if inVec, iErr := cli.QueryVMInstant(ctx, fmt.Sprintf(`sum by (service, subdomain) (increase(fleet_http_ingress_bytes_total[%s]))`, winExpr)); iErr == nil {
		for _, s := range inVec {
			ensure(s.Metric).ingress += s.Value
		}
	}
	if outVec, oErr := cli.QueryVMInstant(ctx, fmt.Sprintf(`sum by (service, subdomain) (increase(fleet_http_egress_bytes_total[%s]))`, winExpr)); oErr == nil {
		for _, s := range outVec {
			ensure(s.Metric).egress += s.Value
		}
	}

	rows := make([]trafficEndpointRow, 0, len(byKey))
	for k, a := range byKey {
		reqN := int64(math.Round(a.reqs))
		errN := int64(math.Round(a.errs))
		var errPct, avgLat float64
		if reqN > 0 {
			errPct = finiteFloat(math.Round(float64(errN)*1000/float64(reqN)) / 10)
			avgLat = finiteFloat(math.Round((a.durSec*1000/float64(reqN))*10) / 10)
		}
		rows = append(rows, trafficEndpointRow{
			Service:      k.service,
			Subdomain:    k.subdomain,
			Requests:     reqN,
			Errors4xx5xx: errN,
			ErrorRatePct: errPct,
			AvgLatencyMS: avgLat,
			IngressBytes: int64(math.Round(a.ingress)),
			EgressBytes:  int64(math.Round(a.egress)),
		})
	}
	slices.SortFunc(rows, func(a, b trafficEndpointRow) int {
		if a.Requests != b.Requests {
			return cmp.Compare(b.Requests, a.Requests)
		}
		if d := cmp.Compare(a.Service, b.Service); d != 0 {
			return d
		}
		return cmp.Compare(a.Subdomain, b.Subdomain)
	})
	return rows, nil
}

func collectTrafficFilters(rows []trafficEndpointRow) trafficFilters {
	svcSet := map[string]struct{}{}
	subSet := map[string]struct{}{}
	for _, r := range rows {
		svcSet[r.Service] = struct{}{}
		subSet[r.Subdomain] = struct{}{}
	}
	svcs := make([]string, 0, len(svcSet))
	for s := range svcSet {
		svcs = append(svcs, s)
	}
	subs := make([]string, 0, len(subSet))
	for s := range subSet {
		subs = append(subs, s)
	}
	slices.Sort(svcs)
	slices.Sort(subs)
	return trafficFilters{Services: svcs, Subdomains: subs}
}

func filterTrafficRows(rows []trafficEndpointRow, svc, sub string) []trafficEndpointRow {
	if svc == "" && sub == "" {
		return rows
	}
	out := make([]trafficEndpointRow, 0, len(rows))
	for _, r := range rows {
		if svc != "" && r.Service != svc {
			continue
		}
		if sub != "" && r.Subdomain != sub {
			continue
		}
		out = append(out, r)
	}
	return out
}

func summarizeTrafficTotals(rows []trafficEndpointRow) trafficTotals {
	var tot trafficTotals
	var errCount int64
	var weightedLat float64
	for _, r := range rows {
		tot.Requests += r.Requests
		errCount += r.Errors4xx5xx
		weightedLat += r.AvgLatencyMS * float64(r.Requests)
		tot.HTTPIngressBytes += r.IngressBytes
		tot.HTTPEgressBytes += r.EgressBytes
	}
	if tot.Requests > 0 {
		tot.ErrorRatePct = finiteFloat(math.Round(float64(errCount)*1000/float64(tot.Requests)) / 10)
		tot.AvgLatencyMS = finiteFloat(math.Round((weightedLat/float64(tot.Requests))*10) / 10)
	}
	return tot
}

func finiteFloat(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

func buildHTTPSelector(svc, sub string) string {
	var parts []string
	if svc != "" {
		parts = append(parts, fmt.Sprintf(`service=%q`, svc))
	}
	if sub != "" {
		parts = append(parts, fmt.Sprintf(`subdomain=%q`, sub))
	}
	if len(parts) == 0 {
		return ""
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func queryTrafficTimeline(ctx context.Context, cli *obsQueryClient, svc, sub string, since, now time.Time, step time.Duration) []trafficTimelinePoint {
	sel := buildHTTPSelector(svc, sub)
	errSel := `{status_class=~"4xx|5xx"`
	if svc != "" {
		errSel += fmt.Sprintf(`,service=%q`, svc)
	}
	if sub != "" {
		errSel += fmt.Sprintf(`,subdomain=%q`, sub)
	}
	errSel += "}"

	byTS := map[int64]*trafficTimelinePoint{}
	ensurePt := func(ts int64) *trafficTimelinePoint {
		pt := byTS[ts]
		if pt == nil {
			pt = &trafficTimelinePoint{Timestamp: time.Unix(ts, 0).UTC().Format(time.RFC3339)}
			byTS[ts] = pt
		}
		return pt
	}

	queries := []struct {
		kind string
		expr string
	}{
		{"reqs", fmt.Sprintf(`sum(rate(fleet_http_requests_total%s[5m]))`, sel)},
		{"errs", fmt.Sprintf(`sum(rate(fleet_http_requests_total%s[5m]))`, errSel)},
		{"dur", fmt.Sprintf(`sum(rate(fleet_http_request_duration_seconds_sum%s[5m]))`, sel)},
		{"in", fmt.Sprintf(`sum(rate(fleet_http_ingress_bytes_total%s[5m]))`, sel)},
		{"out", fmt.Sprintf(`sum(rate(fleet_http_egress_bytes_total%s[5m]))`, sel)},
		{"mesh_rx", `sum(rate(fleet_machine_mesh_net_rx_bytes_total[5m]))`},
		{"mesh_tx", `sum(rate(fleet_machine_mesh_net_tx_bytes_total[5m]))`},
		{"host_rx", `sum(rate(fleet_machine_net_rx_bytes_total[5m]))`},
		{"host_tx", `sum(rate(fleet_machine_net_tx_bytes_total[5m]))`},
	}

	durByTS := map[int64]float64{}
	for _, q := range queries {
		series, err := cli.QueryVMRange(ctx, q.expr, since, now, step)
		if err != nil {
			continue
		}
		for _, s := range series {
			for _, p := range s.Values {
				pt := ensurePt(p.ts)
				switch q.kind {
				case "reqs":
					pt.RequestsPerSec = p.val
				case "errs":
					pt.ErrorsPerSec = p.val
				case "dur":
					durByTS[p.ts] = p.val
				case "in":
					pt.IngressBytesPerS = p.val
				case "out":
					pt.EgressBytesPerS = p.val
				case "mesh_rx":
					pt.MeshRxBytesPerSec = p.val
				case "mesh_tx":
					pt.MeshTxBytesPerSec = p.val
				case "host_rx":
					pt.HostRxBytesPerSec = p.val
				case "host_tx":
					pt.HostTxBytesPerSec = p.val
				}
			}
		}
	}

	keys := make([]int64, 0, len(byTS))
	for ts, pt := range byTS {
		if pt.RequestsPerSec > 0 && durByTS[ts] > 0 {
			pt.AvgLatencyMS = finiteFloat(math.Round((durByTS[ts]*1000/pt.RequestsPerSec)*10) / 10)
		}
		keys = append(keys, ts)
	}
	slices.Sort(keys)
	out := make([]trafficTimelinePoint, 0, len(keys))
	for _, k := range keys {
		out = append(out, *byTS[k])
	}
	return out
}
