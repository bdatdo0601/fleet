package server

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/plugins"
)

type obsQueryClient struct {
	baseURL  string
	stateDir string
	client   *http.Client
}

func newObsQueryClient(fleet *core.Fleet) (*obsQueryClient, bool) {
	if fleet == nil || strings.TrimSpace(fleet.Root) == "" {
		return nil, false
	}
	upstream, ok := plugins.ResolveObservabilityEndpoints(fleet.Root)
	if !ok {
		return nil, false
	}
	return &obsQueryClient{
		baseURL:  strings.TrimRight(upstream, "/"),
		stateDir: fleet.Root,
		client:   &http.Client{Timeout: 8 * time.Second},
	}, true
}

func mintServiceIdentityToken(stateDir, sub string) string {
	if strings.TrimSpace(stateDir) == "" {
		return ""
	}
	priv, _, err := auth.LoadIdentityKey(stateDir)
	if err != nil || len(priv) == 0 {
		return ""
	}
	tok, err := auth.SignIdentityJWT(priv, auth.IdentityClaims{
		ActorType: "machine",
		Sub:       cmp.Or(strings.TrimSpace(sub), "fleet-serve"),
		Device: auth.DeviceClaims{
			Name:  "lighthouse",
			Group: "lighthouse",
		},
	}, time.Now().UTC())
	if err != nil {
		return ""
	}
	return tok
}

func (c *obsQueryClient) doGet(ctx context.Context, pathWithQuery string) ([]byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, c.baseURL+pathWithQuery, nil)
	if err != nil {
		return nil, err
	}
	if tok := mintServiceIdentityToken(c.stateDir, "fleet-serve"); tok != "" {
		req.Header.Set(auth.HeaderIdentity, tok)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("observability HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return body, nil
}

type vmSamplePair struct {
	ts  int64
	val float64
}

func parseVMPair(pair [2]any) (vmSamplePair, bool) {
	tsFloat, okTS := pair[0].(float64)
	valStr, okVal := pair[1].(string)
	if !okTS || !okVal {
		return vmSamplePair{}, false
	}
	v, err := strconv.ParseFloat(valStr, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return vmSamplePair{}, false
	}
	return vmSamplePair{ts: int64(tsFloat), val: v}, true
}

type vmVectorSample struct {
	Metric map[string]string
	Value  float64
}

type vmMatrixSeries struct {
	Metric map[string]string
	Values []vmSamplePair
}

func (c *obsQueryClient) QueryVMInstant(ctx context.Context, promql string) ([]vmVectorSample, error) {
	q := url.Values{}
	q.Set("query", promql)
	raw, err := c.doGet(ctx, "/api/v1/query?"+q.Encode())
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Data   struct {
			Result []struct {
				Metric map[string]string `json:"metric"`
				Value  [2]any            `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	if parsed.Status != "success" {
		return nil, fmt.Errorf("victoriametrics query error: %s", cmp.Or(parsed.Error, parsed.Status))
	}
	out := make([]vmVectorSample, 0, len(parsed.Data.Result))
	for _, r := range parsed.Data.Result {
		p, ok := parseVMPair(r.Value)
		if !ok {
			continue
		}
		out = append(out, vmVectorSample{Metric: r.Metric, Value: p.val})
	}
	return out, nil
}

func (c *obsQueryClient) QueryVMRange(ctx context.Context, promql string, start, end time.Time, step time.Duration) ([]vmMatrixSeries, error) {
	q := url.Values{}
	q.Set("query", promql)
	q.Set("start", strconv.FormatInt(start.UTC().Unix(), 10))
	q.Set("end", strconv.FormatInt(end.UTC().Unix(), 10))
	q.Set("step", strconv.FormatInt(max(int64(step.Seconds()), 10), 10)+"s")
	raw, err := c.doGet(ctx, "/api/v1/query_range?"+q.Encode())
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Data   struct {
			Result []struct {
				Metric map[string]string `json:"metric"`
				Values [][2]any          `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	if parsed.Status != "success" {
		return nil, fmt.Errorf("victoriametrics range error: %s", cmp.Or(parsed.Error, parsed.Status))
	}
	out := make([]vmMatrixSeries, 0, len(parsed.Data.Result))
	for _, r := range parsed.Data.Result {
		vals := make([]vmSamplePair, 0, len(r.Values))
		for _, rawPair := range r.Values {
			if p, ok := parseVMPair(rawPair); ok {
				vals = append(vals, p)
			}
		}
		out = append(out, vmMatrixSeries{Metric: r.Metric, Values: vals})
	}
	return out, nil
}

func (c *obsQueryClient) QueryVLLogs(ctx context.Context, logsql, start, end string, limit int) ([]map[string]any, error) {
	q := url.Values{}
	q.Set("query", cmp.Or(strings.TrimSpace(logsql), "*"))
	if strings.TrimSpace(start) != "" {
		q.Set("start", start)
	}
	if strings.TrimSpace(end) != "" {
		q.Set("end", end)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	raw, err := c.doGet(ctx, "/select/logsql/query?"+q.Encode())
	if err != nil {
		return nil, err
	}
	return parseNDJSONRows(raw), nil
}

func parseNDJSONRows(raw []byte) []map[string]any {
	rows := make([]map[string]any, 0)
	for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		var row map[string]any
		if json.Unmarshal([]byte(trimmed), &row) == nil && row != nil {
			rows = append(rows, row)
		}
	}
	return rows
}
