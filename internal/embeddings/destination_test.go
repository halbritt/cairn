package embeddings

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func TestDestinationPinsDNSAndRejectsProxy(t *testing.T) {
	var received, proxied atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		received.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		proxied.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(proxy.Close)
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("NO_PROXY", "")

	local := server.Listener.Addr().(*net.TCPAddr)
	host := fmt.Sprintf("embedding-%d.invalid", local.Port)
	endpoint := "http://" + net.JoinHostPort(host, strconv.Itoa(local.Port)) + "/v1"
	ip := local.AddrPort().Addr()
	lookup := func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{ip}, nil
	}
	d, err := resolveDestination(t.Context(), endpoint, "embeddings", lookup)
	if err != nil {
		t.Fatal(err)
	}
	if client, err := destinationClient(d, nil, time.Second); client != nil || !errors.Is(err, ErrDestination) {
		t.Fatalf("an arbitrary name inherited loopback permission: %v", err)
	}
	grant := []Grant{{Destination: d, Permission: OwnerMachine}}
	client, err := destinationClient(d, grant, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()

	// This synthetic address is intentionally different from the granted
	// destination. No request should try to reach it.
	ip = netip.AddrFrom4([4]byte{192, 0, 2, 1})
	changed, err := resolveDestination(t.Context(), endpoint, "embeddings", lookup)
	if err != nil {
		t.Fatal(err)
	}
	if client, err := destinationClient(changed, grant, time.Second); client != nil || !errors.Is(err, ErrDestination) {
		t.Fatalf("changed DNS inherited permission: %v", err)
	}
	_, status, err := PostJSON(t.Context(), client, d.Endpoint, "", []byte(`{"input":["synthetic note"]}`), 1024)
	if err != nil || status != 200 || received.Load() != 1 || proxied.Load() != 0 {
		t.Fatalf("pinned request status=%d error=%v direct=%d proxied=%d", status, err, received.Load(), proxied.Load())
	}
}

func TestDestinationRequiresAnExactGrant(t *testing.T) {
	ip := netip.AddrFrom4([4]byte{192, 0, 2, 1})
	base := (&url.URL{Scheme: "http", Host: ip.String(), Path: "/first/v1"}).String()
	d, err := ResolveDestination(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	for _, permission := range []Permission{OwnerMachine, AllowPrivate, "unknown"} {
		grants := []Grant{{Destination: d, Permission: permission}}
		client, err := destinationClient(d, grants, time.Second)
		if permission == "unknown" {
			if client != nil || !errors.Is(err, ErrDestination) {
				t.Fatalf("an unknown permission was accepted: %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		client.CloseIdleConnections()
		if permission == OwnerMachine {
			ownerClient, err := destinationClient(Destination{Endpoint: (&url.URL{Scheme: "http", Host: net.JoinHostPort(ip.String(), "81"), Path: "/second/v1/embeddings"}).String(), IP: ip}, grants, time.Second)
			if err != nil {
				t.Fatalf("owner machine grant did not cover an explicitly configured endpoint: %v", err)
			}
			ownerClient.CloseIdleConnections()
			continue
		}
		for _, change := range []func(*url.URL){
			func(u *url.URL) { u.Scheme = "https" },
			func(u *url.URL) { u.Host = net.JoinHostPort(ip.String(), "81") },
			func(u *url.URL) { u.Path = "/second/v1/embeddings" },
		} {
			u, err := url.Parse(d.Endpoint)
			if err != nil {
				t.Fatal(err)
			}
			change(u)
			changed := Destination{Endpoint: u.String(), IP: ip}
			if other, err := destinationClient(changed, grants, time.Second); other != nil || !errors.Is(err, ErrDestination) {
				t.Fatalf("%s inherited permission: %v", changed.Endpoint, err)
			}
		}
	}
	if client, err := Open(t.Context(), Config{EndpointConfig: EndpointConfig{Endpoint: base}}); client != nil || !errors.Is(err, ErrDestination) {
		t.Fatalf("ungranted endpoint: %v", err)
	}
}

func TestRedirectNeverReceivesText(t *testing.T) {
	var received atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		received.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(target.Close)
	for _, status := range []int{301, 302, 303, 307, 308} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			c := testClient(t, func(w http.ResponseWriter, _ *http.Request, _ []string) {
				w.Header().Set("Location", target.URL+"/v1/embeddings")
				w.WriteHeader(status)
			}, 0)
			if _, err := c.Query(t.Context(), Model{Dimensions: 2}, "synthetic query"); !errors.Is(err, ErrRedirect) {
				t.Fatalf("redirect error = %v", err)
			}
		})
	}
	if received.Load() != 0 {
		t.Fatalf("redirect target received %d requests", received.Load())
	}
}

func TestLocalUnixSocket(t *testing.T) {
	file, err := os.CreateTemp(".", "socket-")
	if err != nil {
		t.Fatal(err)
	}
	file.Close()
	if err := os.Remove(file.Name()); err != nil {
		t.Fatal(err)
	}
	socket, err := filepath.Abs(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	if len(socket) >= 104 {
		t.Skip("checkout path is too long for a portable Unix socket address")
	}
	listener, err := net.Listen("unix", file.Name())
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(fakeHandler(t, func(w http.ResponseWriter, _ *http.Request, inputs []string) {
		writeVectors(w, "", [][]float32{{1, 0}})
	}))
	server.Listener.Close()
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)

	if client, err := Open(t.Context(), Config{EndpointConfig: EndpointConfig{Socket: socket, Endpoint: server.URL}}); client != nil || !errors.Is(err, ErrDestination) {
		t.Fatalf("dual endpoint accepted: %v", err)
	}
	client, err := Open(t.Context(), Config{EndpointConfig: EndpointConfig{Socket: socket}})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if client.Destination().Socket != socket {
		t.Fatalf("socket destination was not recorded")
	}
	if _, err := client.Query(t.Context(), Model{Dimensions: 2}, "local synthetic query"); err != nil {
		t.Fatal(err)
	}
}

func TestRerankGrantKeepsDestinationScope(t *testing.T) {
	ip := netip.AddrFrom4([4]byte{192, 0, 2, 1})
	base := (&url.URL{Scheme: "http", Host: ip.String(), Path: "/v1"}).String()
	embedding, err := ResolveDestination(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	rerank, err := ResolveDestination(t.Context(), base+"/rerank")
	if err != nil {
		t.Fatal(err)
	}
	cfg := EndpointConfig{Endpoint: base}
	cfg.Grants = []Grant{{Destination: embedding, Permission: AllowPrivate}}
	if r, err := OpenReranker(t.Context(), cfg); r != nil || !errors.Is(err, ErrDestination) {
		t.Fatalf("reranker inherited embedding permission: %v", err)
	}
	for _, grant := range []Grant{
		{Destination: rerank, Permission: AllowPrivate},
		{Destination: embedding, Permission: OwnerMachine},
	} {
		cfg.Grants[0] = grant
		r, err := OpenReranker(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		r.Close()
		if r.Destination() != rerank {
			t.Fatalf("rerank destination = %v, want %v", r.Destination(), rerank)
		}
	}
}
