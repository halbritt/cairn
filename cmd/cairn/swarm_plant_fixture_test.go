package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/halbritt/cairn/core"
)

func plantFixturePanes(dir string) (swarmPaneObservation, error) {
	data, err := os.ReadFile(filepath.Join(dir, "panes.json"))
	if err != nil {
		return swarmPaneObservation{}, err
	}
	var input struct {
		Panes   map[string]swarmPane
		PaneIDs map[string]string
		Helpers map[string]string
	}
	if err = json.Unmarshal(data, &input); err != nil {
		return swarmPaneObservation{}, err
	}
	for id, name := range input.PaneIDs {
		pane := input.Panes[id]
		pane.paneID = name
		input.Panes[id] = pane
	}
	return swarmPaneObservation{ObservedAt: time.Now(), Status: "ok", Panes: input.Panes, Helpers: input.Helpers}, nil
}

func TestPlantReadBudget(t *testing.T) {
	dir := os.Getenv("CAIRN_PLANT_FIXTURE_DIR")
	if dir == "" {
		t.Skip("run the disposable Plant performance fixture")
	}
	dsn := os.Getenv("CAIRN_TEST_DATABASE_URL")
	if dsn == "" || dsn != os.Getenv("CAIRN_DATABASE_URL") {
		t.Fatal("disposable database required")
	}
	op, err := core.Open(context.Background(), dsn, core.Channel{Operator: true, Principal: "fixture-plant"})
	if err != nil {
		t.Fatal(err)
	}
	defer op.Close()
	s := newSwarmServer(op, "fixture:plant", 0, swarmTestToken, swarmNoPanes)
	var times []float64
	p, err := plantFixturePanes(dir)
	if err != nil {
		t.Fatal(err)
	}
	var largest int
	for i := 0; i < 100; i++ {
		start := time.Now()
		f, err := op.ReadSwarmPlant(context.Background(), "fixture:plant")
		if err != nil {
			t.Fatal(err)
		}
		census := s.plantCensus(f, swarmPaneView{swarmPaneObservation: p}, time.Now())
		attention := s.factoryNeeds(f, census, swarmPaneView{swarmPaneObservation: p}, f.ObservedAt)
		census.Needs = &attention.preview
		body, err := json.Marshal(census)
		if err != nil || len(body) > 60000 || f.Total != 100 || census.Invalid != "" {
			t.Fatal("invalid or oversized benchmark seed")
		}
		largest = max(largest, len(body))
		times = append(times, float64(time.Since(start))/float64(time.Millisecond))
	}
	sort.Float64s(times)
	t.Logf("N1 median_ms %.3f p95_ms %.3f max_snapshot_bytes %d", (times[49]+times[50])/2, times[94], largest)
	if times[94] > 250 || times[50] >= 200 {
		t.Fatal("N1 timing ceiling exceeded")
	}
}

// Count the bytes that the HTTP server actually writes, including headers and
// chunk framing. Each browser context supplies a fixture-only cookie.
type plantFixtureConn struct {
	net.Conn
	bytes atomic.Pointer[atomic.Int64]
}

func (c *plantFixtureConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if total := c.bytes.Load(); total != nil {
		total.Add(int64(n))
	}
	return n, err
}

type plantFixtureListener struct{ net.Listener }

func (l plantFixtureListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &plantFixtureConn{Conn: c}, nil
}

var plantFixtureTime = regexp.MustCompile(`"@([+-][0-9]+)"`)

// plantFixtureHostServices stands in for the two usage services of the host.
// A time in a fixture file is written in seconds from the moment of the read.
func plantFixtureHostServices(dir string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		if name != "quota" && name != "tokens" {
			http.NotFound(w, r)
			return
		}
		if _, err := os.Stat(filepath.Join(dir, name+"-failed")); err == nil {
			http.Error(w, "PRIVATE-HOST-SERVICE-ERROR", http.StatusInternalServerError)
			return
		}
		data, err := os.ReadFile(filepath.Join(dir, name+".json"))
		if err != nil {
			http.Error(w, "PRIVATE-HOST-SERVICE-ERROR", http.StatusInternalServerError)
			return
		}
		now := time.Now().UTC()
		data = plantFixtureTime.ReplaceAllFunc(data, func(m []byte) []byte {
			seconds, _ := strconv.Atoi(string(plantFixtureTime.FindSubmatch(m)[1]))
			return []byte(`"` + now.Add(time.Duration(seconds)*time.Second).Format(time.RFC3339Nano) + `"`)
		})
		data = bytes.ReplaceAll(data, []byte(`"@day"`), []byte(`"`+now.Format("2006-01-02")+`"`))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(data)
	})
}

// Host observations are synthetic. Store reads use the disposable database.
func TestPlantBrowserHost(t *testing.T) {
	dir := os.Getenv("CAIRN_PLANT_FIXTURE_DIR")
	if dir == "" {
		t.Skip("browser fixture starts this host with its own seeded database")
	}
	dsn := os.Getenv("CAIRN_TEST_DATABASE_URL")
	if dsn == "" || dsn != os.Getenv("CAIRN_DATABASE_URL") {
		t.Fatal("disposable database required")
	}
	op, err := core.Open(context.Background(), dsn, core.Channel{Principal: "fixture-plant", Operator: true})
	if err != nil {
		t.Fatal(err)
	}
	defer op.Close()
	reader, err := core.Open(context.Background(), dsn+" user=plant_reader application_name=cairn-swarm-plant", core.Channel{Principal: "fixture-plant", Operator: true})
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	readMode := func() string { b, _ := os.ReadFile(filepath.Join(dir, "mode")); return string(b) }
	var paneReads, windowReads, promptReads atomic.Int64
	pane := func(ctx context.Context) swarmPaneObservation {
		paneReads.Add(1)
		p, err := plantFixturePanes(dir)
		if err != nil || readMode() == "panes" || readMode() == "both" {
			return swarmPaneObservation{ObservedAt: time.Now(), Status: "unavailable", Error: "PRIVATE-COLLECTOR-MARKER"}
		}
		return p
	}
	listener := httptest.NewUnstartedServer(nil)
	listener.Listener = plantFixtureListener{listener.Listener}
	type connectionKey struct{}
	listener.Config.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		return context.WithValue(ctx, connectionKey{}, c.(*plantFixtureConn))
	}
	service := newSwarmServer(op, "fixture:plant", listener.Listener.Addr().(*net.TCPAddr).Port, swarmTestToken, pane)
	var scopeReads sync.Map
	countRead := func(scope string) {
		total, _ := scopeReads.LoadOrStore(scope, new(atomic.Int64))
		total.(*atomic.Int64).Add(1)
	}
	service.readLine = func(ctx context.Context, repo, kind, name string, generation int64) (core.LineFacts, error) {
		countRead(kind + ":" + name)
		return reader.ReadSwarmLine(ctx, repo, kind, name, generation)
	}
	service.readStation = func(ctx context.Context, repo string, id core.StationIdentity) (core.StationFacts, error) {
		countRead("station:" + id.Label)
		return reader.ReadSwarmStation(ctx, repo, id)
	}
	service.readShift = reader.ReadSwarmShift
	service.planeURL = "https://tracker.example.invalid/issues/{id}"
	originalPrompt := service.prompts.read
	service.windows.read = func(context.Context) swarmWindowObservation {
		windowReads.Add(1)
		observation := swarmWindowObservation{ObservedAt: time.Now(), Status: "ok"}
		data, err := os.ReadFile(filepath.Join(dir, "windows.json"))
		_, failed := os.Stat(filepath.Join(dir, "windows-failed"))
		if failed == nil || err != nil || json.Unmarshal(data, &observation.Windows) != nil {
			return swarmWindowObservation{ObservedAt: observation.ObservedAt, Status: "unavailable", Error: "PRIVATE-WINDOW-ERROR"}
		}
		return observation
	}
	service.prompts.read = func(ctx context.Context) swarmPromptObservation { promptReads.Add(1); return originalPrompt(ctx) }
	// Quota and tokens go through the real readers, at a short interval.
	hostServices := httptest.NewServer(plantFixtureHostServices(dir))
	defer hostServices.Close()
	service.usage = newSwarmUsageLoop(newSwarmUsageReader(hostServices.URL+"/quota"), time.Second, 5*time.Second)
	service.tokens = newSwarmTokenLoop(newSwarmTokenReader(hostServices.URL+"/tokens"), time.Second, 5*time.Second)
	if service.subscriptions, err = readSwarmSubscriptions(filepath.Join(dir, "subscriptions.json")); err != nil {
		t.Fatal(err)
	}
	service.quotaPage, service.tokenPage = "https://usage.example.invalid/quota", "https://usage.example.invalid/tokens"
	var totals, streams sync.Map
	listener.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if cookie, err := r.Cookie("plant-fixture-client"); err == nil {
			total, _ := totals.LoadOrStore(cookie.Value, new(atomic.Int64))
			conn := r.Context().Value(connectionKey{}).(*plantFixtureConn)
			conn.bytes.Store(total.(*atomic.Int64))
			if r.URL.Path == "/api/swarm/stream" {
				streams.Store(cookie.Value, conn)
				defer streams.CompareAndDelete(cookie.Value, conn)
			}
		}
		service.ServeHTTP(w, r)
	})
	service.plant.read = func(ctx context.Context, repo string) (core.PlantFacts, error) {
		mode := readMode()
		if mode == "store" || mode == "both" {
			return core.PlantFacts{}, errors.New("PRIVATE-COLLECTOR-MARKER")
		}
		f, err := reader.ReadSwarmPlant(ctx, repo)
		if mode == "duplicate" && err == nil {
			for _, a := range f.Sessions {
				if a.Online {
					f.Sessions = append(f.Sessions, a)
					break
				}
			}
		}
		return f, err
	}
	listener.Start()
	defer listener.Close()
	if err = os.WriteFile(filepath.Join(dir, "address"), []byte(listener.URL), 0600); err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "stop")); err == nil {
			return
		}
		if _, err := os.Stat(filepath.Join(dir, "sample")); err == nil {
			counts := map[string]int64{"panes": paneReads.Load(), "windows": windowReads.Load(), "prompts": promptReads.Load()}
			scopeReads.Range(func(k, v any) bool { counts[k.(string)] = v.(*atomic.Int64).Load(); return true })
			totals.Range(func(k, v any) bool { counts[k.(string)] = v.(*atomic.Int64).Load(); return true })
			b, err := json.Marshal(counts)
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(dir, "traffic"), b, 0600); err != nil {
				t.Fatal(err)
			}
			if err = os.Remove(filepath.Join(dir, "sample")); err != nil {
				t.Fatal(err)
			}
		}
		if b, err := os.ReadFile(filepath.Join(dir, "disconnect")); err == nil {
			if conn, ok := streams.Load(string(b)); ok {
				conn.(*plantFixtureConn).Close()
			}
			if err = os.Remove(filepath.Join(dir, "disconnect")); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
}
