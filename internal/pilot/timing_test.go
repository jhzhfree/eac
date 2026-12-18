package pilot

import (
	"context"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

// All hooks below belong to the synchronous test request, never to production.
type stageKey struct{}
type startKey struct{}
type stageTimes [6]time.Duration

const (
	poolStage = iota
	queryStage
	cacheStage
	issuerStage
	backendStage
	launchStage
)

func observe(ctx context.Context, stage int, start time.Time) {
	if v, ok := ctx.Value(stageKey{}).(*stageTimes); ok {
		v[stage] += time.Since(start)
	}
}

type dbTiming struct{}

func (dbTiming) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	return context.WithValue(ctx, startKey{}, time.Now())
}
func (dbTiming) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireEndData) {
	observe(ctx, poolStage, ctx.Value(startKey{}).(time.Time))
}
func (dbTiming) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, startKey{}, time.Now())
}
func (dbTiming) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	observe(ctx, queryStage, ctx.Value(startKey{}).(time.Time))
}

type cacheTiming struct{}

func (cacheTiming) DialHook(next redis.DialHook) redis.DialHook { return next }
func (cacheTiming) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
func (cacheTiming) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		defer observe(ctx, cacheStage, time.Now())
		return next(ctx, cmd)
	}
}

type issuerTiming struct{ http.RoundTripper }

func (h issuerTiming) RoundTrip(req *http.Request) (*http.Response, error) {
	defer observe(req.Context(), issuerStage, time.Now())
	return h.RoundTripper.RoundTrip(req)
}

func (s stageTimes) encode() string {
	var buf []byte
	for _, d := range s[:launchStage] {
		buf = strconv.AppendInt(buf, int64(d), 10)
		buf = append(buf, ' ')
	}
	return string(buf)
}

func decodeStages(raw string) (s stageTimes) {
	parts := strings.Fields(raw)
	if len(parts) != launchStage {
		return stageTimes{}
	}
	for i, p := range parts {
		n, err := strconv.ParseInt(p, 10, 64)
		if err != nil || n < 0 {
			return stageTimes{}
		}
		s[i] = time.Duration(n)
	}
	return s
}

func reportStages(t *testing.T, samples []sample) {
	values := make([]time.Duration, 0, len(samples))
	for i, name := range []string{"pool", "postgres", "redis", "issuer", "backend", "launch"} {
		values = values[:0]
		for _, v := range samples {
			if v.status == 200 {
				values = append(values, v.stages[i])
			}
		}
		sort.Slice(values, func(i, j int) bool { return values[i] < values[j] })
		if n := len(values); n > 0 {
			t.Logf("%s p95=%s p99=%s max=%s", name, values[(n*95-1)/100], values[(n*99-1)/100], values[n-1])
		}
	}
}

func TestStageTimings(t *testing.T) {
	want := stageTimes{1, 2, 3, 4, 5, 0}
	if got := decodeStages(want.encode()); got != want {
		t.Fatal(got)
	}
	for _, raw := range []string{"", "1 2", "0 0 -1 3 4", "2 3 4 5 bad"} {
		if got := decodeStages(raw); got != (stageTimes{}) {
			t.Fatalf("invalid trailer %q", raw)
		}
	}
}
