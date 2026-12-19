package pilot

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jhzhfree/eac/internal/iam"
	"github.com/jhzhfree/eac/internal/ticket"
	eac "github.com/jhzhfree/eac/sdk/go"
	"github.com/redis/go-redis/v9"
)

type sample struct {
	stages            stageTimes
	elapsed, platform time.Duration
	status            int
}

// The three handlers have separate slots and caches, sharing the authoritative database.
func TestReplicaTraffic(t *testing.T) {
	cache := os.Getenv("EAC_TEST_REDIS")
	if cache == "" {
		t.Skip("requires isolated Redis")
	}
	ctx := t.Context()
	network := os.Getenv("EAC_NETWORK_BENCH") == "1"
	schema := "test_" + iam.ID()
	if network {
		schema = networkSchema(t)
	}
	db := isolatedSchema(t, schema)
	if _, err := db.Exec(ctx, ProductionSchema+"UPDATE eac_guard SET ready=true,epoch='capacity'"); err != nil {
		t.Fatal(err)
	}
	var writes atomic.Int32
	var backend *httptest.Server
	b := &Backend{Environment: "test", Zone: "test", Writes: true}
	if network {
		b.Endpoint = mockURL
	} else {
		backend = httptest.NewTLSServer(mockHandler(&writes))
		defer backend.Close()
		backend.Client().Transport.(*http.Transport).MaxIdleConnsPerHost = 48
		b.Endpoint, b.client = backend.URL, backend.Client()
	}
	accounts := map[string]ticket.Account{"desk": {Token: iam.ID(), Project: "it", Write: true}}
	var servers []string
	a := &App{DB: db, Backend: b}
	s, e := a.state(ctx)
	if e != nil {
		t.Fatal(e)
	}
	x := System{Code: "desk", Zone: b.Zone, Environment: "test"}
	s.Systems[x.Code] = x
	keys := make([]string, 12)
	for i := range keys {
		id := fmt.Sprintf("agent%d", i)
		d := Device{Credential: iam.Credential{PublicKey: "enrolled"}}
		keys[i] = d.Credential.Rotate(time.Now())
		s.Devices[id] = d
		for _, op := range []string{"create", "list"} {
			m := Manifest{System: "desk", Service: "desk", Tool: op, Operation: op}
			r := Release{Manifest: m, ID: a.revision(m, x), Status: "approved"}
			s.Active[r.key()] = r.ID
			s.Releases[r.ID] = r
			s.Grants[id+op] = Subscription{Grant: Grant{Instance: id, Account: "desk", Action: "both", Release: r.ID, Expires: time.Now().Unix() + 7200}, Status: "approved"}
		}
	}
	if _, e = db.Exec(ctx, "UPDATE control SET data=$1", s); e != nil {
		t.Fatal(e)
	}
	capacity := os.Getenv("EAC_CAPACITY") == "1"
	if network {
		if !capacity {
			t.Fatal("network mode requires load settings")
		}
		_, err := db.Exec(ctx, "GRANT USAGE ON SCHEMA "+schema+` TO bench_gateway;
        GRANT SELECT ON control,eac_guard TO bench_gateway;
        GRANT SELECT,INSERT,UPDATE ON calls TO bench_gateway;
        GRANT INSERT(actor,action,target,detail) ON events TO bench_gateway;
        GRANT USAGE ON SEQUENCE events_seq_seq TO bench_gateway`)
		if err != nil {
			t.Fatal(err)
		}
	}
	for i := range 3 {
		if network {
			servers = append(servers, fmt.Sprintf("https://gw%d:8443", i))
			continue
		}
		if capacity {
			cfg := replicaConfig{backend.URL, db.Config().ConnConfig.RuntimeParams["search_path"], backend.Certificate().Raw, accounts}
			servers = append(servers, cfg.start(t))
			continue
		}
		c := redis.NewClient(&redis.Options{Addr: cache})
		defer c.Close()
		app := &App{DB: db, Cache: c, Backend: b, Accounts: accounts}
		server := httptest.NewServer(app.Handler(t.TempDir()))
		defer server.Close()
		servers = append(servers, server.URL)
	}
	transport := &http.Transport{MaxIdleConnsPerHost: 48}
	if network {
		transport.TLSClientConfig = benchTLS(t)
	}
	defer transport.CloseIdleConnections()
	client := http.Client{Timeout: 4 * time.Second, Transport: transport}
	if network {
		probeNodes(t, &client, servers)
	}
	call := func(ctx context.Context, i, replica int, path, body string, stages *stageTimes) (int, []byte, time.Duration) {
		method := "GET"
		if body != "" {
			method = "POST"
		}
		req, _ := http.NewRequestWithContext(ctx, method, servers[replica]+path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+keys[i%len(keys)])
		res, e := client.Do(req)
		if e != nil {
			return -2, nil, 0
		}
		defer res.Body.Close()
		data, e := io.ReadAll(res.Body)
		if e != nil {
			return -2, nil, 0
		}
		if stages != nil {
			*stages = decodeStages(res.Trailer.Get("X-Test-Stages"))
		}
		ns, _ := strconv.ParseInt(res.Trailer.Get("X-Platform-Ns"), 10, 64)
		return res.StatusCode, data, time.Duration(ns)
	}
	if status, data, _ := call(ctx, 0, 0, "/v1/catalog/desk?limit=1&page=1", "", nil); status != 200 || !bytes.Contains(data, []byte(`"name":"list"`)) {
		t.Fatal("catalog page", status)
	}
	if status, _, _ := call(ctx, 0, 0, "/v1/catalog/desk?limit=201", "", nil); status != 400 {
		t.Fatal("pagination bound")
	}
	var wg sync.WaitGroup
	var bad atomic.Int32
	for i := range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequestWithContext(ctx, "POST", servers[i%3]+"/v1/call/desk/create", strings.NewReader(`{"key":"same","title":"test"}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+keys[0])
			resp, err := client.Do(req)
			if err != nil {
				bad.Add(1)
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != 200 && resp.StatusCode != 202 {
				bad.Add(1)
			}
		}()
	}
	wg.Wait()
	if network {
		writes.Store(remoteWrites(t, &client))
	}
	if writes.Load() != 1 || bad.Load() != 0 {
		t.Fatal("cross replica replay", writes.Load(), bad.Load())
	}
	if capacity {
		// Separate the write replay fixture from the read-only quota window.
		time.Sleep(2 * time.Second)
		duration := func(key string, def int) int {
			if os.Getenv(key) == "" {
				return def
			}
			v, e := strconv.Atoi(os.Getenv(key))
			if e != nil || v <= 0 || v > 3600 {
				t.Fatal(key)
			}
			return v
		}
		rps := duration("EAC_RPS", 300)
		catchup := duration("EAC_CATCHUP_RPS", 0)
		if catchup != 0 && catchup <= rps {
			t.Fatal("catch-up rate must exceed offered rate")
		}
		mode := os.Getenv("EAC_SPILLOVER")
		if mode == "" {
			mode = "0"
		}
		if mode != "0" && mode != "1" && mode != "adaptive" && mode != "balanced" {
			t.Fatal("unknown EAC_SPILLOVER")
		}
		var pacer *eac.Pacer
		if os.Getenv("EAC_PACE") == "1" {
			if catchup != 0 || rps > 315 {
				t.Fatal("paced profile requires <=315 RPS and no catch-up override")
			}
			limits := [3]int{4, 37, 316}
			if mode == "balanced" {
				limits = [3]int{5, 42, 319}
			}
			t.Logf("rolling windows 10ms/100ms/1s=%v", limits)
			pacer, e = eac.NewPacer(eac.Window{Duration: 10 * time.Millisecond, Limit: limits[0]}, eac.Window{Duration: 100 * time.Millisecond, Limit: limits[1]}, eac.Window{Duration: time.Second, Limit: limits[2]})
			if e != nil {
				t.Fatal(e)
			}
		}
		spill := mode != "0"
		if spill && pacer == nil {
			t.Fatal("spillover requires pacing")
		}
		successes := 0
		for phase, seconds := range []int{duration("EAC_WARM_SECONDS", 2), duration("EAC_RUN_SECONDS", 10)} {
			count := seconds * rps
			samples := make([]sample, count)
			shared := make(chan struct{}, 128)
			slots := make([]chan struct{}, len(servers))
			for j := range slots {
				slots[j] = shared
				if pacer != nil {
					// Avoid accumulating more in-flight reads on a slow
					// replica than it can queue at a quota boundary.
					slots[j] = make(chan struct{}, maxReadWaiters)
				}
			}
			t.Logf("phase=%d shared=%v slot_limit=%d", phase, pacer == nil, cap(slots[0]))
			var blocked, diverted atomic.Int64
			start := time.Now()
			lanes := 1
			if pacer != nil && (mode == "0" || mode == "adaptive") {
				lanes = len(servers)
			}
			produce(lanes, func(first, stride int) {
				var clock catchupClock
				if catchup > 0 {
					clock.interval = time.Second / time.Duration(catchup)
				}
				for i := first; i < count; i += stride {
					due := start.Add(time.Duration(i) * time.Second / time.Duration(rps))
					time.Sleep(time.Until(clock.target(due)))
					clock.sent(time.Now())
					replica := i % len(slots)
					select {
					case slots[replica] <- struct{}{}:
					default:
						blocked.Add(1)
						if pacer == nil {
							continue
						}
						budget, cancel := context.WithDeadline(ctx, due.Add(client.Timeout))
						var chosen int
						if mode == "adaptive" {
							chosen = adaptiveReplica(budget, slots, replica, due)
						} else if mode == "balanced" {
							chosen = leastBusyReplica(budget, slots, replica)
						} else {
							chosen = waitReplica(budget, slots, replica, spill)
						}
						cancel()
						if chosen < 0 {
							samples[i].status = -3
							continue
						}
						if chosen != replica {
							diverted.Add(1)
						}
						replica = chosen
					}
					sem := slots[replica]
					if pacer != nil {
						budget, cancel := context.WithDeadline(ctx, due.Add(client.Timeout))
						err := pacer.Wait(budget)
						cancel()
						if err != nil {
							<-sem
							samples[i].status = -3
							continue
						}
					}
					wg.Add(1)
					go func() {
						defer wg.Done()
						defer func() { <-sem }()
						var stages stageTimes
						late := time.Since(due)
						reqCtx, cancel := context.WithDeadline(ctx, due.Add(client.Timeout))
						defer cancel()
						status, data, platform := call(reqCtx, i, replica, "/v1/call/desk/list", "{}", &stages)
						stages[launchStage] = late
						elapsed := time.Since(due)
						if status == 200 {
							var out Result
							if stages[backendStage] <= 0 || platform <= 0 || platform > elapsed || json.Unmarshal(data, &out) != nil || out.Status != "SUCCESS" || len(out.Items) != 10 {
								status = -1
							}
						}
						samples[i] = sample{stages, elapsed, platform, status}
					}()
				}
			})
			wg.Wait()
			t.Logf("phase=%d active_limit_hits=%d spill=%s diverted=%d", phase, blocked.Load(), mode, diverted.Load())
			latencies := make([]time.Duration, 0, count)
			platforms := make([]time.Duration, 0, count)
			fail := map[int]int{}
			for _, v := range samples {
				if v.status == 200 {
					latencies = append(latencies, v.elapsed)
					platforms = append(platforms, v.platform)
				} else {
					fail[v.status]++
				}
			}
			sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
			if len(latencies) == 0 {
				t.Fatal(fail)
			}
			t.Logf("phase=%d requests=%d elapsed=%s p95=%s p99=%s errors=%v", phase, count, time.Since(start), latencies[(len(latencies)*95-1)/100], latencies[(len(latencies)*99-1)/100], fail)
			t.Logf("phase=%d e2e_p999=%s e2e_p9999=%s e2e_max=%s over_500ms=%d over_1s=%d", phase,
				latencies[(len(latencies)*999-1)/1000], latencies[(len(latencies)*9999-1)/10000], latencies[len(latencies)-1],
				above(latencies, 500*time.Millisecond), above(latencies, time.Second))
			sort.Slice(platforms, func(i, j int) bool { return platforms[i] < platforms[j] })
			p95 := platforms[(len(platforms)*95-1)/100]
			t.Logf("platform p95=%s p99=%s", p95, platforms[(len(platforms)*99-1)/100])
			successes += len(platforms)
			reportStages(t, samples)
			if phase == 1 && p95 > 100*time.Millisecond {
				t.Error("platform p95 exceeds 100ms")
			}
			if len(fail) > 0 {
				t.Fail()
			}
		}
		// Check the ledger independently of the HTTP responses. Each successful
		// read must have exactly one reservation and one completion event.
		// Fresh schemas can lack statistics until autovacuum runs. Keep the
		// evidence join out of the timed interval and avoid quadratic plans.
		if _, err := db.Exec(ctx, "ANALYZE events; ANALYZE calls"); err != nil {
			t.Fatal(err)
		}
		var completed, paired int
		err := db.QueryRow(ctx, `WITH evidence AS (
          SELECT target FROM events WHERE action IN ('authorized','result')
          GROUP BY target HAVING count(*)=2 AND count(DISTINCT action)=2
        ) SELECT count(*),count(e.target) FROM calls c LEFT JOIN evidence e ON e.target=c.id
        WHERE c.tool='desk/list' AND status='SUCCESS'`).Scan(&completed, &paired)
		if err != nil || completed != successes || paired != completed {
			t.Fatalf("responses=%d completed=%d paired=%d err=%v", successes, completed, paired, err)
		}
		t.Logf("verified %d successful reads with paired audit events", paired)
	}
	if _, e = db.Exec(ctx, `UPDATE control SET data=jsonb_set(data,'{Blocked,device/agent0}','true')`); e != nil {
		t.Fatal(e)
	}
	for i := range 3 {
		req, _ := http.NewRequestWithContext(ctx, "GET", servers[i]+"/v1/catalog/desk", nil)
		req.Header.Set("Authorization", "Bearer "+keys[0])
		resp, e := client.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		resp.Body.Close()
		if resp.StatusCode != 401 {
			t.Fatal("revoked credential accepted")
		}
	}
}

func mockHandler(writes *atomic.Int32) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/writes" {
			write(w, 200, writes.Load())
			return
		}
		if r.URL.Path == "/.well-known/jwks" {
			write(w, 200, M{"keys": []M{{"kty": "RSA", "n": "AQAB", "e": "AQAB"}}})
			return
		}
		who := r.URL.Query().Get("requester")
		n := 10
		if r.Method == "POST" {
			var in ticket.Item
			if json.NewDecoder(r.Body).Decode(&in) != nil {
				w.WriteHeader(400)
				return
			}
			who = in.Requester
			n = 1
			writes.Add(1)
		}
		items := make([]ticket.Item, n)
		for i := range items {
			items[i] = ticket.Item{ID: int64(i + 1), Title: strings.Repeat("x", 137), Project: "it", Requester: who}
		}
		time.Sleep(20 * time.Millisecond)
		write(w, 200, items)
	})
}

// produce keeps each replica's original planned times independent. Join
// producers before waiting for workers so no Add races the final Wait.
func produce(lanes int, send func(int, int)) {
	var producers sync.WaitGroup
	for first := range lanes {
		producers.Go(func() { send(first, lanes) })
	}
	producers.Wait()
}

func TestIndependentProducers(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	released := make(chan struct{})
	seen := make([]int, 101)
	produce(3, func(first, stride int) {
		if first == 0 {
			select {
			case <-released:
			case <-ctx.Done():
				t.Error("slow replica blocked other replicas")
			}
		}
		for i := first; i < len(seen); i += stride {
			seen[i]++
		}
		if first == 2 {
			close(released)
		}
	})
	for i, v := range seen {
		if v != 1 {
			t.Fatalf("request %d scheduled %d times", i, v)
		}
	}
}

func above(sorted []time.Duration, threshold time.Duration) int {
	return len(sorted) - sort.Search(len(sorted), func(i int) bool { return sorted[i] > threshold })
}

// Only a scheduled read that has not yet sent any bytes may change replicas.
// Immediate spillover uses one producer. Adaptive spillover keeps independent lanes.
func waitReplica(ctx context.Context, slots []chan struct{}, preferred int, spill bool) int {
	if ctx.Err() != nil {
		return -1
	}
	var next, other chan struct{}
	if spill {
		next, other = slots[(preferred+1)%3], slots[(preferred+2)%3]
	}
	select {
	case slots[preferred] <- struct{}{}:
		return preferred
	case next <- struct{}{}:
		return (preferred + 1) % 3
	case other <- struct{}{}:
		return (preferred + 2) % 3
	case <-ctx.Done():
		return -1
	}
}

func TestReadSpillover(t *testing.T) {
	s := []chan struct{}{make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{}, 1)}
	s[0] <- struct{}{}
	s[2] <- struct{}{}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if waitReplica(ctx, s, 0, true) != 1 || len(s[1]) != 1 {
		t.Fatal("did not take only free position")
	}
	cancel()
	<-s[2]
	if waitReplica(ctx, s, 0, true) != -1 || len(s[2]) != 0 {
		t.Fatal("admitted expired call")
	}
}

// Allow three nominal 100 RPS replica intervals for local recovery. The
// threshold is measured from scheduled time, never from the latest wakeup.
func adaptiveReplica(ctx context.Context, slots []chan struct{}, preferred int, due time.Time) int {
	if ctx.Err() != nil {
		return -1
	}
	if d := time.Until(due.Add(30 * time.Millisecond)); d > 0 {
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case slots[preferred] <- struct{}{}:
			return preferred
		case <-ctx.Done():
			return -1
		case <-timer.C:
		}
	}
	return waitReplica(ctx, slots, preferred, true)
}

func TestAdaptiveReplica(t *testing.T) {
	s := []chan struct{}{make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{}, 1)}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if adaptiveReplica(ctx, s, 0, time.Now().Add(time.Second)) != 0 {
		t.Fatal("lost affinity")
	}
	s[1] <- struct{}{}
	if adaptiveReplica(ctx, s, 0, time.Now().Add(-time.Second)) != 2 {
		t.Fatal("missed available replica")
	}
	<-s[2]
	early, stop := context.WithTimeout(ctx, 2*time.Millisecond)
	defer stop()
	if adaptiveReplica(early, s, 0, time.Now().Add(time.Second)) != -1 || len(s[2]) != 0 {
		t.Fatal("early spill or missed cancellation")
	}
}

// With one producer, pending launches are served oldest first. The queue
// lengths are hints only: a successful channel send still owns the slot.
func leastBusyReplica(ctx context.Context, slots []chan struct{}, preferred int) int {
	if ctx.Err() != nil {
		return -1
	}
	best := preferred
	for step := 1; step < len(slots); step++ {
		i := (preferred + step) % len(slots)
		if len(slots[i]) < len(slots[best]) {
			best = i
		}
	}
	select {
	case slots[best] <- struct{}{}:
		return best
	default:
		return waitReplica(ctx, slots, preferred, true)
	}
}

func TestLeastBusyReplica(t *testing.T) {
	slots := []chan struct{}{make(chan struct{}, 2), make(chan struct{}, 2), make(chan struct{}, 2)}
	slots[0] <- struct{}{}
	slots[0] <- struct{}{}
	slots[1] <- struct{}{}
	if leastBusyReplica(t.Context(), slots, 0) != 2 {
		t.Fatal("expected idle replica")
	}
	if leastBusyReplica(t.Context(), slots, 0) != 1 {
		t.Fatal("expected rotating tie break")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if leastBusyReplica(ctx, slots, 0) != -1 {
		t.Fatal("admitted expired read")
	}
}
