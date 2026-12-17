package embeddings

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

var (
	ErrDestination = errors.New("server destination is not authorized")
	ErrRedirect    = errors.New("server answered with a redirect")
)

// Destination identifies an HTTP endpoint and its pinned IP or local socket.
// An owner can inspect a TCP destination before granting access.
type Destination struct {
	Endpoint string
	IP       netip.Addr
	Socket   string
}

type Permission string

const (
	LocalMachine Permission = "local-machine"
	OwnerMachine Permission = "owner-machine"
	AllowPrivate Permission = "allow-private"
)

// Grant records an operator decision from trusted configuration. OwnerMachine
// names the host, including when it resolves to a new address. AllowPrivate
// grants only the exact URL and address. LocalMachine is assigned by the client.
type Grant struct {
	Destination Destination
	Permission  Permission
}

// ResolveDestination canonicalizes a full embeddings or rerank URL and
// selects one address for a grant. A base URL selects the embeddings path.
func ResolveDestination(ctx context.Context, endpoint string) (Destination, error) {
	resource := "embeddings"
	if strings.HasSuffix(strings.TrimRight(endpoint, "/"), "/v1/rerank") {
		resource = "rerank"
	}
	return resolveDestination(ctx, endpoint, resource, net.DefaultResolver.LookupNetIP)
}

// ResolveServer is ResolveDestination for a known server, so a reranker's
// base URL selects the rerank path.
func ResolveServer(ctx context.Context, endpoint string, server Server) (Destination, error) {
	resource := "embeddings"
	if server == RerankServer {
		resource = "rerank"
	}
	return resolveDestination(ctx, endpoint, resource, net.DefaultResolver.LookupNetIP)
}

func resolveDestination(ctx context.Context, endpoint, resource string, lookup func(context.Context, string, string) ([]netip.Addr, error)) (Destination, error) {
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" {
		return Destination{}, fmt.Errorf("%w: expected an HTTP(S) embeddings URL without credentials, query or fragment", ErrDestination)
	}
	switch p := strings.TrimRight(u.Path, "/"); {
	case p == "":
		u.Path = "/v1/" + resource
	case path.Clean(p) != p:
		return Destination{}, fmt.Errorf("%w: invalid endpoint path", ErrDestination)
	case strings.HasSuffix(p, "/v1"):
		u.Path = p + "/" + resource
	case strings.HasSuffix(p, "/v1/"+resource):
		u.Path = p
	default:
		return Destination{}, fmt.Errorf("%w: expected a base URL or /v1/%s", ErrDestination, resource)
	}

	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	portNumber, err := strconv.ParseUint(port, 10, 16)
	if err != nil || portNumber == 0 {
		return Destination{}, fmt.Errorf("%w: invalid port", ErrDestination)
	}
	host := strings.ToLower(u.Hostname())
	ip, err := netip.ParseAddr(host)
	if err != nil {
		ips, err := lookup(ctx, "ip", host)
		if err != nil {
			return Destination{}, fmt.Errorf("resolve embedding destination: %w", err)
		}
		if len(ips) == 0 {
			return Destination{}, fmt.Errorf("%w: no address resolved", ErrDestination)
		}
		ip = ips[0]
	}
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsUnspecified() || ip.IsMulticast() || ip.Zone() != "" {
		return Destination{}, fmt.Errorf("%w: invalid address", ErrDestination)
	}
	u.Host = net.JoinHostPort(host, strconv.FormatUint(portNumber, 10))
	return Destination{Endpoint: u.String(), IP: ip}, nil
}

func socketDestination(socket, resource string) (Destination, error) {
	if !filepath.IsAbs(socket) || filepath.Clean(socket) != socket || strings.ContainsRune(socket, 0) {
		return Destination{}, fmt.Errorf("%w: expected a clean absolute Unix socket path", ErrDestination)
	}
	return Destination{Endpoint: "http://localhost:80/v1/" + resource, Socket: socket}, nil
}

func destinationClient(d Destination, grants []Grant, timeout time.Duration) (*http.Client, Permission, error) {
	u, err := url.Parse(d.Endpoint)
	if err != nil {
		return nil, "", ErrDestination
	}
	permission := destinationPermission(d, u.Hostname(), grants)
	if permission == "" {
		return nil, "", fmt.Errorf("%w: destination requires an owner hostname or a grant for the exact URL and address", ErrDestination)
	}

	target := net.JoinHostPort(d.IP.String(), u.Port())
	dialer := &net.Dialer{Timeout: timeout}
	transport := &http.Transport{
		// An explicit transport with no Proxy function ignores proxy env.
		DialContext: func(ctx context.Context, network, authority string) (net.Conn, error) {
			if authority != u.Host {
				return nil, ErrDestination
			}
			if d.Socket != "" {
				return dialer.DialContext(ctx, "unix", d.Socket)
			}
			return dialer.DialContext(ctx, network, target)
		},
		IdleConnTimeout:        90 * time.Second,
		TLSHandshakeTimeout:    timeout,
		MaxIdleConnsPerHost:    querySlots + 2,
		MaxResponseHeaderBytes: 64 << 10,
	}
	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return ErrRedirect
		},
	}, permission, nil
}

func destinationPermission(d Destination, host string, grants []Grant) Permission {
	literal, _ := netip.ParseAddr(host)
	if d.Socket != "" || d.IP.IsLoopback() && (literal.Unmap() == d.IP || host == "localhost" || host == "localhost.") {
		return LocalMachine
	}
	var permission Permission
	for _, grant := range grants {
		switch grant.Permission {
		case AllowPrivate:
			if grant.Destination == d {
				permission = AllowPrivate
			}
		case OwnerMachine:
			u, err := url.Parse(grant.Destination.Endpoint)
			if err == nil && strings.EqualFold(u.Hostname(), host) {
				return OwnerMachine
			}
		}
	}
	return permission
}
