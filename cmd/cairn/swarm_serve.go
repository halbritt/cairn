package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/web/swarmview"
)

// The swarm view server (docs/swarm-view.md). It is a separate loopback
// process with the local operator channel. It checks the host and origin,
// uses session cookies and checks CSRF tokens. A sign-in token read from an
// owner-only file serves multiple browser sessions.
//
// The server has at most three doors. The loopback listener is always there.
// The tailnet door is optional: a Unix socket that Tailscale Serve proxies
// to, for the one tailnet login and the devices that the owner names. The
// public door is optional too: a Unix socket that cloudflared proxies a
// public host name to, where a browser signs in with a token of its own,
// optionally behind Cloudflare Access (swarm_access.go). The server never
// listens on a network address other than loopback.

const (
	swarmDefaultPort     = 8087
	swarmSessionLifetime = 24 * time.Hour
	swarmSessionLimit    = 64
	swarmTokenFileName   = "swarm-view.token"
	swarmBodyLimit       = 256 << 10
)

var swarmTokenPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{32,256}$`)

type swarmBrowserSession struct {
	csrf    string
	expires time.Time
	// revoked is closed when the session ends before its lifetime: at
	// logout or when the session limit evicts it. An open stream ends then.
	revoked chan struct{}
	// commits makes "an action of this session may commit" and "this
	// session has ended" exclude each other.
	commits *swarmSessionCommits
	// door names the door that issued the session. A session is good only
	// at its own door.
	door swarmDoor
}

// swarmDoor names the door a request arrived at.
type swarmDoor uint8

const (
	swarmDoorLoopback swarmDoor = iota
	swarmDoorTailnet
	swarmDoorPublic
)

// swarmTailnet is the optional tailnet door (docs/swarm-view.md, "Tailnet
// address"). Only this user and root can connect to its socket. That is why
// the login that tailscaled writes on each proxied request can be trusted
// there, and at no other door.
type swarmTailnet struct {
	origin    string // https://host[:port], lower case
	authority string // host[:port] as a browser writes it in Host
	login     string // the one tailnet login that may use the page, lower case
	// clients are the tailnet addresses of the devices that may use the
	// page. The login alone is not enough: tailscaled states the same login
	// for every device of that user, and that includes this host itself,
	// where any local user or container can call the tailnet address.
	clients map[netip.Addr]struct{}
}

// These headers are set by tailscaled on a request that it proxies: the
// tailnet login of the caller, the tailnet address of the caller's device,
// and the host[:port] that the caller asked for. tailscaled replaces values
// that the client sent. For a Unix socket target it sends "Host: localhost",
// so the address that the browser asked for is in the forwarded-host header.
const (
	swarmTailnetLoginHeader  = "Tailscale-User-Login"
	swarmTailnetClientHeader = "X-Forwarded-For"
	swarmTailnetHostHeader   = "X-Forwarded-Host"
	swarmTailnetClientsLimit = 64 << 10
)

var swarmTailnetLoginPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._%+@-]{0,253}$`)

type swarmDoorKey struct{}

// swarmTailnetConn marks every connection of the tailnet socket.
func swarmTailnetConn(ctx context.Context, _ net.Conn) context.Context {
	return context.WithValue(ctx, swarmDoorKey{}, swarmDoorTailnet)
}

// swarmPublicConn marks every connection of the public socket.
func swarmPublicConn(ctx context.Context, _ net.Conn) context.Context {
	return context.WithValue(ctx, swarmDoorKey{}, swarmDoorPublic)
}

// swarmDoorOf names the door a request arrived at. A connection that no
// socket server marked is the loopback listener's.
func swarmDoorOf(r *http.Request) swarmDoor {
	door, _ := r.Context().Value(swarmDoorKey{}).(swarmDoor)
	return door
}

// swarmViaTailnet reports whether a request arrived at the tailnet door.
func swarmViaTailnet(r *http.Request) bool {
	return swarmDoorOf(r) == swarmDoorTailnet
}

// parseSwarmTailnet checks the tailnet address and the login of the serve
// command.
func parseSwarmTailnet(origin, login string) (*swarmTailnet, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, invalid("--tailnet-origin must be an https address with no path, such as https://HOST.TAILNET.ts.net:8087")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || swarmLoopbackHost(host) || net.ParseIP(host) != nil {
		return nil, invalid("--tailnet-origin must name the host by its tailnet DNS name")
	}
	authority := host
	if port := u.Port(); port != "" && port != "443" {
		if n, pErr := strconv.Atoi(port); pErr != nil || n < 1 || n > 65535 {
			return nil, invalid("--tailnet-origin has an invalid port")
		}
		authority = net.JoinHostPort(host, port)
	} else if port == "" && strings.HasSuffix(u.Host, ":") {
		return nil, invalid("--tailnet-origin has an invalid port")
	}
	login = strings.ToLower(strings.TrimSpace(login))
	if !swarmTailnetLoginPattern.MatchString(login) {
		return nil, invalid("--tailnet-login must be the tailnet login that may open the page")
	}
	return &swarmTailnet{origin: "https://" + authority, authority: authority, login: login}, nil
}

// swarmTailnetAuthority compares host[:port] with the configured one. Names
// compare without case, and ":443" is the same as no port.
func swarmTailnetAuthority(got, want string) bool {
	got = strings.ToLower(got)
	return got == want || (!strings.Contains(want, ":") && got == want+":443")
}

// checkTailnetRequest admits a request at the tailnet door only when it was
// addressed to the page's tailnet address, comes from that page (a GET or
// HEAD may state no origin), and carries, exactly once each and as tailscaled
// wrote them, the configured login and the address of a listed device.
func (s *swarmServer) checkTailnetRequest(r *http.Request) bool {
	door := s.tailnet
	if door == nil {
		return false
	}
	// The address that the browser asked for, as tailscaled states it. Host
	// itself is what tailscaled writes for its target: "localhost" for a
	// socket. The tailnet address is accepted there too, in case a later
	// tailscaled passes it through as it does for a TCP target.
	asked := r.Header.Values(swarmTailnetHostHeader)
	if len(asked) != 1 || !swarmTailnetAuthority(asked[0], door.authority) {
		return false
	}
	if r.Host != "localhost" && !swarmTailnetAuthority(r.Host, door.authority) {
		return false
	}
	if origin := r.Header.Get("Origin"); origin == "" {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			return false
		}
	} else if u, err := url.Parse(origin); err != nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || !swarmTailnetAuthority(u.Host, door.authority) {
		return false
	}
	logins := r.Header.Values(swarmTailnetLoginHeader)
	if len(logins) != 1 || subtle.ConstantTimeCompare([]byte(strings.ToLower(logins[0])), []byte(door.login)) != 1 {
		return false
	}
	// One address, not a list: tailscaled writes the device it accepted the
	// connection from and nothing else.
	clients := r.Header.Values(swarmTailnetClientHeader)
	if len(clients) != 1 {
		return false
	}
	client, err := netip.ParseAddr(clients[0])
	if err != nil {
		return false
	}
	_, listed := door.clients[client.Unmap()]
	return listed
}

// readSwarmTailnetClients reads the list of device addresses that may use the
// tailnet door: one tailnet address per line, with "#" comments. The list
// decides who gets operator access, so the file must belong to this user and
// be closed to writes by anyone else.
func readSwarmTailnetClients(path string) (map[netip.Addr]struct{}, error) {
	if !filepath.IsAbs(path) {
		return nil, invalid("--tailnet-clients must be an absolute path")
	}
	// Without following a link, and non-blocking so that a FIFO cannot stall
	// the open. The mode and the owner come from the open descriptor.
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, invalid("--tailnet-clients cannot be opened as a regular file: " + path)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 || !ok || int(stat.Uid) != os.Geteuid() {
		return nil, invalid("--tailnet-clients must be a regular file of this user that no one else can write: " + path)
	}
	raw, err := io.ReadAll(io.LimitReader(file, swarmTailnetClientsLimit+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > swarmTailnetClientsLimit {
		return nil, invalid("--tailnet-clients is too large: " + path)
	}
	clients := map[netip.Addr]struct{}{}
	for number, line := range strings.Split(string(raw), "\n") {
		if cut := strings.IndexByte(line, '#'); cut >= 0 {
			line = line[:cut]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		address, pErr := netip.ParseAddr(line)
		if pErr != nil || address.Zone() != "" || address.IsLoopback() || address.IsUnspecified() {
			return nil, invalid("--tailnet-clients line " + strconv.Itoa(number+1) + " is not one tailnet address")
		}
		clients[address.Unmap()] = struct{}{}
	}
	if len(clients) == 0 {
		return nil, invalid("--tailnet-clients names no address: " + path)
	}
	return clients, nil
}

// swarmSocketListener is the listener of the tailnet door with the lock
// that makes this process the only server of its socket path.
type swarmSocketListener struct {
	net.Listener
	lock *os.File
}

func (l *swarmSocketListener) Close() error {
	err := l.Listener.Close()
	_ = l.lock.Close()
	return err
}

// listenSwarmSocket creates the socket of the tailnet door. Its directory
// must belong to this user and be closed to everyone else, so that no other
// user can reach the socket, also before its own mode is set. A lock file
// beside the socket is held for as long as the listener is open: a second
// server is refused, and a socket found without a lock holder is stale.
func listenSwarmSocket(path string) (net.Listener, error) {
	return listenSwarmSocketFor("--tailnet-socket", path)
}

// listenSwarmSocketFor creates the socket of one door; flag names it in errors.
func listenSwarmSocketFor(flag, path string) (net.Listener, error) {
	if !filepath.IsAbs(path) {
		return nil, invalid(flag + " must be an absolute path")
	}
	directory := filepath.Dir(path)
	info, err := os.Lstat(directory)
	if err != nil {
		return nil, invalid("the directory of " + flag + " cannot be read: " + directory)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 || !ok || int(stat.Uid) != os.Geteuid() {
		return nil, invalid("the directory of " + flag + " must be owned by this user with mode 0700: " + directory)
	}
	lock, err := os.OpenFile(path+".lock", os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lock.Close()
		return nil, invalid("another server holds the socket of " + flag + ": " + path)
	}
	if existing, lErr := os.Lstat(path); lErr == nil {
		if existing.Mode()&os.ModeSocket == 0 {
			_ = lock.Close()
			return nil, invalid(flag + " names a file that is not a socket: " + path)
		}
		// A socket that an earlier run left behind: no server holds the lock.
		if err = os.Remove(path); err != nil {
			_ = lock.Close()
			return nil, err
		}
	} else if !errors.Is(lErr, os.ErrNotExist) {
		_ = lock.Close()
		return nil, lErr
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		_ = lock.Close()
		return nil, err
	}
	if err = os.Chmod(path, 0o600); err != nil {
		_ = listener.Close()
		_ = lock.Close()
		return nil, err
	}
	return &swarmSocketListener{Listener: listener, lock: lock}, nil
}

// swarmListedOwnAddress reports a listed device address that is an address
// of this host. Such a line would admit every local user and container:
// tailscaled states the owner's login and the host's own address for them.
func swarmListedOwnAddress(clients map[netip.Addr]struct{}, own []net.Addr) (netip.Addr, bool) {
	for _, each := range own {
		var ip net.IP
		switch value := each.(type) {
		case *net.IPNet:
			ip = value.IP
		case *net.IPAddr:
			ip = value.IP
		}
		address, ok := netip.AddrFromSlice(ip)
		if !ok {
			continue
		}
		address = address.Unmap()
		if _, listed := clients[address]; listed {
			return address, true
		}
	}
	return netip.Addr{}, false
}

// swarmDoorServers builds the HTTP server of each door. Only the server of
// the socket marks its connections, and the handler applies the tailnet
// rules to a marked connection and the loopback rules to any other.
func swarmDoorServers(ctx context.Context, handler http.Handler, tailnet bool) (loopback, socket *http.Server) {
	base := func(net.Listener) context.Context { return ctx }
	// No write timeout: the stream stays open. Each stream write sets its own deadline.
	loopback = &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second, BaseContext: base}
	if tailnet {
		// tailscaled keeps connections to the socket and reuses them. A long
		// idle time here lets tailscaled close an idle connection first, so
		// that it does not send a request into one that this side has closed.
		socket = &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 5 * time.Minute, BaseContext: base, ConnContext: swarmTailnetConn}
	}
	return loopback, socket
}

// swarmPublicServer builds the HTTP server of the public socket. It marks
// its connections, so the handler applies the public rules to them.
func swarmPublicServer(ctx context.Context, handler http.Handler) *http.Server {
	base := func(net.Listener) context.Context { return ctx }
	return &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 5 * time.Minute, BaseContext: base, ConnContext: swarmPublicConn}
}

// errSwarmSessionEnded refuses a commit for a session that has ended.
var errSwarmSessionEnded = errors.New("the session ended; sign in again")

// swarmSessionCommits counts the commits a session has in flight. A commit
// is admitted only before the session's end is marked, and whoever ends the
// session waits for the admitted ones before saying so. A cancelled context
// alone does not give that order: the cancellation and the commit run on
// different goroutines.
type swarmSessionCommits struct {
	mu       sync.Mutex
	idle     *sync.Cond
	ended    bool
	inFlight int
}

func newSwarmSessionCommits() *swarmSessionCommits {
	c := &swarmSessionCommits{}
	c.idle = sync.NewCond(&c.mu)
	return c
}

// admit lets one commit start. It returns the function that ends it.
func (c *swarmSessionCommits) admit() (func(), error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ended {
		return nil, errSwarmSessionEnded
	}
	c.inFlight++
	return func() {
		c.mu.Lock()
		if c.inFlight--; c.inFlight == 0 {
			c.idle.Broadcast()
		}
		c.mu.Unlock()
	}, nil
}

// end refuses every later commit.
func (c *swarmSessionCommits) end() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.ended = true
	c.mu.Unlock()
}

// drain waits for the commits admitted before the end. Their contexts are
// already cancelled, so each returns promptly.
func (c *swarmSessionCommits) drain() {
	if c == nil {
		return
	}
	c.mu.Lock()
	for c.inFlight > 0 {
		c.idle.Wait()
	}
	c.mu.Unlock()
}

// swarmReads is the read side of the view. The store implements it; a test
// can script it.
type swarmServer struct {
	memories          swarmMemoryReader
	publicTokenLength int
	stationUsers      atomic.Int32
	readShift         func(context.Context, string, int, string) (core.ShiftFacts, time.Time, int64, error)
	readStation       func(context.Context, string, core.StationIdentity) (core.StationFacts, error)
	readHistory       func(context.Context, string, string) (core.HistoricalStation, error)
	// The request cancel of owner-cancel-request, through the store.
	previewRequestCancel func(context.Context, string, string, string) (core.SwarmCancelPreview, error)
	cancelRequest        func(context.Context, core.SwarmRequestCancelRequest) (core.SwarmCancelDeliveryResult, error)
	// cancelGrants keeps, for a signed-in session and its stream window, the
	// requests it previewed or cancelled on Needs you, so a retry after the
	// commit reaches the store and reads back the outcome.
	cancelMu         sync.Mutex
	cancelGrants     map[string]needCancelGrant
	plantTokenLength int
	plant            plantHub
	linesMu          sync.Mutex
	lines            map[string]*plantHub
	readLine         func(context.Context, string, string, string, int64) (core.LineFacts, error)
	store            *core.Store
	collection       string
	port             int
	tokenHash        [sha256.Size]byte
	// planeURL is the address of a tracker item with "{id}" for the
	// identifier, or empty. Plane is linked, never read.
	planeURL string
	boardURL string
	// tailnet is the optional tailnet door, or nil.
	tailnet *swarmTailnet
	public  *swarmPublic
	// publicTokenHash is the sign-in token of the public door. The loopback
	// token is never accepted there, nor this one at the other doors.
	publicTokenHash [sha256.Size]byte
	panes           *swarmLoop[swarmPaneObservation]
	windows         *swarmLoop[swarmWindowObservation]
	prompts         *swarmLoop[swarmPromptObservation]
	// usage and tokens read the two usage services of the host, or are nil
	// when the configuration names no target. subscriptions is the map from
	// a binding to a subscription, or nil.
	usage         *swarmLoop[swarmUsageObservation]
	tokens        *swarmLoop[swarmTokenObservation]
	subscriptions *swarmSubscriptions
	quotaPage     string
	tokenPage     string
	now           func() time.Time
	// beforeCommit, when set by a test, runs as the store asks to commit.
	beforeCommit func()

	mu       sync.Mutex
	sessions map[string]swarmBrowserSession
}

func newSwarmServer(store *core.Store, collection string, port int, token string, panes swarmPaneReader) *swarmServer {
	return &swarmServer{
		memories:  store,
		readShift: store.ReadSwarmShift, readStation: store.ReadSwarmStation, readHistory: store.HistoricalStation, previewRequestCancel: store.GetSwarmRequestCancelPreview, cancelRequest: store.CancelSwarmRequest, readLine: store.ReadSwarmLine, plantTokenLength: len(token), store: store, collection: collection, port: port, tokenHash: sha256.Sum256([]byte(token)),
		panes:   newSwarmPaneLoop(panes, 5*time.Second, 15*time.Second),
		windows: newSwarmWindowLoop(swarmNoWindowReader, 15*time.Second, 60*time.Second),
		prompts: newSwarmPromptLoop(swarmNoPromptReader, 15*time.Second, 60*time.Second),
		now:     time.Now, sessions: map[string]swarmBrowserSession{},
	}
}

// swarmPromptLoopFor gives the loop of the prompt observation. What each
// session was asked comes from the files of the clients on this host. With
// prompt lines turned off, the stand-in reader says so and reads nothing.
func swarmPromptLoopFor(lines bool, bindingsDir string) *swarmLoop[swarmPromptObservation] {
	if !lines {
		return newSwarmPromptLoop(swarmNoPromptReader, 15*time.Second, 60*time.Second)
	}
	histories := newSwarmPromptHistories(bindingsDir, "/proc", swarmTranscriptAccess{open: openSwarmTranscript, stat: (*os.File).Stat})
	loop := newSwarmPromptLoop(histories.observe, 15*time.Second, 60*time.Second)
	loop.idle = histories.forget
	return loop
}

// swarmNoWindowReader stands in until a transcript reader is configured.
func swarmNoWindowReader(ctx context.Context) swarmWindowObservation {
	return swarmWindowObservation{ObservedAt: time.Now(), Status: "unavailable", Error: "no transcript reader is configured", Windows: map[string]swarmWindow{}, Unknown: map[string]string{}}
}

// readOrCreateSwarmToken returns the login token. A missing file is created
// with mode 0600. An existing file is refused unless it is a regular file
// owned by this user that no one else can read.
func readOrCreateSwarmToken(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", invalid("token file must be an absolute path")
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		raw := make([]byte, 32)
		if _, err = rand.Read(raw); err != nil {
			return "", err
		}
		token := hex.EncodeToString(raw)
		file, cErr := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if cErr != nil {
			return "", cErr
		}
		if _, err = file.WriteString(token + "\n"); err == nil {
			err = file.Sync()
		}
		if cErr = file.Close(); err == nil {
			err = cErr
		}
		return token, err
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", invalid("token file must be a regular file with mode 0600: " + path)
	}
	// Check the file that is read, not the path: open it without following a
	// link and take the mode and owner from the open descriptor.
	// Non-blocking, so that a path swapped for a FIFO cannot stall the open.
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", invalid("token file cannot be opened as a regular file: " + path)
	}
	defer file.Close()
	if info, err = file.Stat(); err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return "", invalid("token file must be a regular file with mode 0600: " + path)
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || int(stat.Uid) != os.Geteuid() {
		return "", invalid("token file must be owned by this user: " + path)
	}
	raw, err := io.ReadAll(io.LimitReader(file, 4096))
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(raw))
	if !swarmTokenPattern.MatchString(token) {
		return "", invalid("token file does not hold a token of 32 to 256 URL-safe characters: " + path)
	}
	return token, nil
}

const swarmPublicTokenFileName = "swarm-public.token"

// swarmPublicTokenPath is the sign-in token file of the public door.
func swarmPublicTokenPath(configured string) (string, error) {
	if configured != "" {
		return filepath.Abs(configured)
	}
	directory, err := dataDirectory()
	if err != nil {
		return "", err
	}
	return filepath.Join(directory, swarmPublicTokenFileName), nil
}

func swarmTokenPath(configured string) (string, error) {
	if configured != "" {
		return filepath.Abs(configured)
	}
	directory, err := dataDirectory()
	if err != nil {
		return "", err
	}
	return filepath.Join(directory, swarmTokenFileName), nil
}

func (s *swarmServer) cookieName(door swarmDoor) string {
	// Cookies on loopback are shared across ports, so the name carries the port.
	name := "cairn_swarm_" + strconv.Itoa(s.port)
	switch door {
	case swarmDoorTailnet:
		// The tailnet host name is shared by other services too. The prefix
		// makes a browser accept the cookie only from https on this host.
		return "__Host-" + name
	case swarmDoorPublic:
		return "__Host-" + name + "_public"
	}
	return name
}

// sessionCookie writes the session cookie of one door, or clears it with a
// negative age. The tailnet and public pages are always https, so their
// cookies are Secure.
func (s *swarmServer) sessionCookie(door swarmDoor, value string, maxAge int) *http.Cookie {
	return &http.Cookie{Name: s.cookieName(door), Value: value, Path: "/", MaxAge: maxAge, HttpOnly: true, Secure: door != swarmDoorLoopback, SameSite: http.SameSiteStrictMode}
}

func swarmRandomHex(n int) (string, error) {
	raw := make([]byte, n)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

// issueSession starts a session at the loopback door.
func (s *swarmServer) issueSession() (string, string, error) {
	return s.issueDoorSession(swarmDoorLoopback)
}

// issueDoorSession starts a session that is good at one door only.
func (s *swarmServer) issueDoorSession(door swarmDoor) (string, string, error) {
	id, err := swarmRandomHex(24)
	if err != nil {
		return "", "", err
	}
	csrf, err := swarmRandomHex(16)
	if err != nil {
		return "", "", err
	}
	now := s.now()
	var ended []*swarmSessionCommits
	s.mu.Lock()
	// The limit is counted for each door. A sign-in at one door never pushes
	// out a session of another: the tailnet door signs in without a token.
	oldest, oldestAt, count := "", time.Time{}, 0
	for key, session := range s.sessions {
		if !session.expires.After(now) {
			ended = append(ended, s.endSessionLocked(key))
			continue
		}
		if session.door != door {
			continue
		}
		count++
		if oldest == "" || session.expires.Before(oldestAt) {
			oldest, oldestAt = key, session.expires
		}
	}
	if count >= swarmSessionLimit {
		ended = append(ended, s.endSessionLocked(oldest))
	}
	s.sessions[id] = swarmBrowserSession{csrf: csrf, expires: now.Add(swarmSessionLifetime), revoked: make(chan struct{}), commits: newSwarmSessionCommits(), door: door}
	s.mu.Unlock()
	// A session this sign-in pushed out has ended once this returns.
	for _, commits := range ended {
		commits.drain()
	}
	return id, csrf, nil
}

// endSessionLocked forgets a session, ends every stream it holds open,
// cancels its requests and refuses its later commits. A caller that reports
// the end to someone drains the returned commits first, outside the lock.
func (s *swarmServer) endSessionLocked(id string) *swarmSessionCommits {
	session, ok := s.sessions[id]
	if !ok {
		return nil
	}
	close(session.revoked)
	delete(s.sessions, id)
	if session.commits != nil {
		session.commits.end()
	}
	return session.commits
}

// signOut ends the session of a request that was admitted with it. When it
// returns, nothing of that session commits any more. It waits on the commits
// of the session the request carried, not on what the session table still
// holds: another sign-out or an eviction may have removed the entry already
// while a commit that was admitted earlier is still under way.
func (s *swarmServer) signOut(id string, session swarmBrowserSession) {
	s.mu.Lock()
	s.endSessionLocked(id)
	s.mu.Unlock()
	session.commits.end()
	session.commits.drain()
}

// admitCommit is the commit gate of one signed-in request: the store asks it
// immediately before a transaction commits.
func (s *swarmServer) admitCommit(id string, commits *swarmSessionCommits) (func(), error) {
	if s.beforeCommit != nil {
		s.beforeCommit()
	}
	// The lifetime is looked at here as well: an expired session ends now.
	if !s.sessionAlive(id) || commits == nil {
		return nil, errSwarmSessionEnded
	}
	return commits.admit()
}

// sessionAlive reports whether a session still stands. A stream asks before
// every read, so an expired session reads nothing more.
func (s *swarmServer) sessionAlive(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.sessions[id]
	if ok && !session.expires.After(s.now()) {
		s.endSessionLocked(id)
		return false
	}
	return ok
}

// sessionContext returns a context that ends with the session: at logout,
// when the session limit evicts it, and at its lifetime. Work done for a
// signed-in browser runs under it, so that a store call that is still waiting
// when the session ends is cancelled and commits nothing.
func (s *swarmServer) sessionContext(parent context.Context, session swarmBrowserSession) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	lifetime := time.NewTimer(time.Until(session.expires))
	go func() {
		defer lifetime.Stop()
		select {
		case <-session.revoked:
		case <-lifetime.C:
		case <-ctx.Done():
		}
		cancel()
	}()
	return ctx, cancel
}

func (s *swarmServer) session(r *http.Request) (string, swarmBrowserSession, bool) {
	door := swarmDoorOf(r)
	cookie, err := r.Cookie(s.cookieName(door))
	if err != nil || cookie.Value == "" {
		return "", swarmBrowserSession{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.sessions[cookie.Value]
	if ok && session.door != door {
		// The session of another door: not accepted here, and left as it is.
		return "", swarmBrowserSession{}, false
	}
	if !ok || !session.expires.After(s.now()) {
		s.endSessionLocked(cookie.Value)
		return "", swarmBrowserSession{}, false
	}
	return cookie.Value, session, true
}

func swarmLoopbackHost(host string) bool {
	return host == "127.0.0.1" || host == "localhost"
}

// checkHostOrigin admits only requests addressed to this loopback listener
// and only from this page's own origin. A browser sends Origin with every
// request that can change state, so such a request without one is refused; a
// GET or HEAD may leave it out.
func (s *swarmServer) checkHostOrigin(r *http.Request) bool {
	if !s.ownAuthority(r.Host) {
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return r.Method == http.MethodGet || r.Method == http.MethodHead
	}
	u, err := url.Parse(origin)
	// The page's own origin: the same loopback name and port as the
	// request's Host, not merely another spelling of this listener.
	return err == nil && u.Scheme == "http" && u.User == nil && s.ownAuthority(u.Host) && swarmAuthority(u.Host) == swarmAuthority(r.Host)
}

// swarmAuthority writes host[:port] with the port always present.
func swarmAuthority(authority string) string {
	if _, _, err := net.SplitHostPort(authority); err != nil {
		return authority + ":80"
	}
	return authority
}

// ownAuthority reports whether host[:port] names this listener. A browser
// leaves the port out when it is the default one for http.
func (s *swarmServer) ownAuthority(authority string) bool {
	host, port := authority, "80"
	if h, p, err := net.SplitHostPort(authority); err == nil {
		host, port = h, p
	} else if strings.Contains(authority, ":") {
		return false
	}
	return swarmLoopbackHost(host) && port == strconv.Itoa(s.port)
}

// swarmSameOrigin applies to every API route. A browser states where a
// request comes from in Sec-Fetch-Site; the stream is a GET with no Origin
// header, so this is the check that keeps another local page from opening it.
// A client that sends no such header is not a browser page.
func swarmSameOrigin(r *http.Request) bool {
	site := r.Header.Get("Sec-Fetch-Site")
	return site == "" || site == "same-origin"
}

// swarmSessionWriter starts an answer only for a session that still stands.
// A read that was under way when the session ended is not sent: its answer
// becomes the request to sign in.
type swarmSessionWriter struct {
	http.ResponseWriter
	alive            func() bool
	started, refused bool
}

func (w *swarmSessionWriter) WriteHeader(status int) {
	if w.started {
		return
	}
	w.started = true
	if w.alive() {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	w.refused = true
	header := w.ResponseWriter.Header()
	for key := range header {
		if key != "X-Content-Type-Options" && key != "X-Frame-Options" && key != "Referrer-Policy" && key != "Content-Security-Policy" {
			header.Del(key)
		}
	}
	header.Set("Content-Type", "application/json; charset=utf-8")
	header.Set("Cache-Control", "no-store")
	w.ResponseWriter.WriteHeader(http.StatusUnauthorized)
	_ = json.NewEncoder(w.ResponseWriter).Encode(map[string]any{"error": "the session ended; sign in again", "code": "UNAUTHENTICATED"})
}

func (w *swarmSessionWriter) Write(p []byte) (int, error) {
	if !w.started {
		w.WriteHeader(http.StatusOK)
	}
	if w.refused {
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}

func writeSwarmJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func swarmRefuse(w http.ResponseWriter, status int, code, message string) {
	writeSwarmJSON(w, status, map[string]any{"error": message, "code": code})
}

func decodeSwarmBody(w http.ResponseWriter, r *http.Request, into any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, swarmBodyLimit))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		swarmRefuse(w, http.StatusBadRequest, "INVALID_REQUEST", "invalid JSON request body")
		return false
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		swarmRefuse(w, http.StatusBadRequest, "INVALID_REQUEST", "invalid JSON request body")
		return false
	}
	return true
}

var swarmAssets = map[string][2]string{
	"/memories":     {"memories.html", "text/html; charset=utf-8"},
	"/memories.js":  {"memories.js", "application/javascript; charset=utf-8"},
	"/memories.css": {"memories.css", "text/css; charset=utf-8"},
	"/agents":       {"plant.html", "text/html; charset=utf-8"},
	"/directory.js": {"directory.js", "application/javascript; charset=utf-8"},
	"/station.js":   {"station.js", "application/javascript; charset=utf-8"},
	"/line.js":      {"line.js", "application/javascript; charset=utf-8"},
	"/needs.js":     {"needs.js", "application/javascript; charset=utf-8"},
	"/shift":        {"plant.html", "text/html; charset=utf-8"},
	"/shift.js":     {"shift.js", "application/javascript; charset=utf-8"},
	"/capacity":     {"plant.html", "text/html; charset=utf-8"},
	"/capacity.js":  {"capacity.js", "application/javascript; charset=utf-8"},
	"/needs":        {"plant.html", "text/html; charset=utf-8"},
	"/":             {"plant.html", "text/html; charset=utf-8"},
	"/plant.js":     {"plant.js", "application/javascript; charset=utf-8"},
	"/plant.css":    {"plant.css", "text/css; charset=utf-8"},
}

func (s *swarmServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	door := swarmDoorOf(r)
	switch door {
	case swarmDoorTailnet:
		if !s.checkTailnetRequest(r) {
			http.Error(w, "Forbidden: the tailnet address serves its own page to the configured login only", http.StatusForbidden)
			return
		}
	case swarmDoorPublic:
		if !s.checkPublicRequest(r) {
			http.Error(w, "Forbidden: the public address serves its own page only", http.StatusForbidden)
			return
		}
	default:
		if !s.checkHostOrigin(r) {
			http.Error(w, "Forbidden: loopback access only", http.StatusForbidden)
			return
		}
	}
	header := w.Header()
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("X-Frame-Options", "DENY")
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")

	assetPath := r.URL.Path
	if assetPath == "/classic" || (assetPath == "/" && r.URL.Query().Has("campaign")) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			swarmMethod(w, http.MethodGet)
			return
		}
		destination := "/"
		if campaign := r.URL.Query().Get("campaign"); campaign != "" || assetPath == "/" {
			id, _ := s.plantLineName("campaign", campaign)
			destination = "/line/" + url.PathEscape(id)
		}
		header.Set("Cache-Control", "no-store")
		http.Redirect(w, r, destination, http.StatusFound)
		return
	}
	if name, ok := strings.CutPrefix(assetPath, "/line/"); ok && !s.validLineID(name) {
		http.NotFound(w, r)
		return
	}
	if label, station := strings.CutPrefix(assetPath, "/agent/"); station && !stationLabel.MatchString(label) {
		http.NotFound(w, r)
		return
	}
	if strings.HasPrefix(assetPath, "/line/") || strings.HasPrefix(assetPath, "/agent/") {
		assetPath = "/"
	}
	if asset, ok := swarmAssets[assetPath]; ok {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			header.Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		data, err := swarmview.FS.ReadFile(asset[0])
		if err != nil {
			http.NotFound(w, r)
			return
		}
		header.Set("Content-Type", asset[1])
		header.Set("Cache-Control", "no-store")
		_, _ = w.Write(data)
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/api/") {
		http.NotFound(w, r)
		return
	}
	if !swarmSameOrigin(r) {
		swarmRefuse(w, http.StatusForbidden, "AUTHORITY_DENIED", "cross-site request refused")
		return
	}

	switch r.URL.Path {
	case "/api/auth/session":
		if r.Method != http.MethodGet {
			swarmMethod(w, http.MethodGet)
			return
		}
		if _, session, ok := s.session(r); ok {
			writeSwarmJSON(w, http.StatusOK, map[string]any{"authenticated": true, "csrf_token": session.csrf, "collection": s.collection, "plane_url": s.planeURL})
		} else if door == swarmDoorTailnet && r.Header.Get("Sec-Fetch-Site") == "same-origin" {
			// The tailnet door has already admitted the login and the device
			// that tailscaled stated, so the page is signed in without the
			// token. Only this page starts a session this way: the browser
			// must say that the request is its own. Any other client of a
			// listed device gets no session here and can sign in with the
			// token. The public door never signs in without its token.
			id, csrf, err := s.issueDoorSession(door)
			if err != nil {
				swarmRefuse(w, http.StatusInternalServerError, "INTERNAL", "could not create a session")
				return
			}
			http.SetCookie(w, s.sessionCookie(door, id, 0))
			writeSwarmJSON(w, http.StatusOK, map[string]any{"authenticated": true, "csrf_token": csrf, "collection": s.collection, "plane_url": s.planeURL})
		} else {
			writeSwarmJSON(w, http.StatusOK, map[string]any{"authenticated": false})
		}
		return
	case "/api/auth/login":
		s.handleLogin(w, r)
		return
	}

	id, session, ok := s.session(r)
	if !ok {
		swarmRefuse(w, http.StatusUnauthorized, "UNAUTHENTICATED", "sign in with the swarm view token")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		// Every state-changing request carries the session's CSRF token.
		presented := r.Header.Get("X-CSRF-Token")
		if subtle.ConstantTimeCompare([]byte(presented), []byte(session.csrf)) != 1 {
			swarmRefuse(w, http.StatusForbidden, "AUTHORITY_DENIED", "invalid csrf token")
			return
		}
	}

	// The stream reports the end of its session to the page itself; every
	// other signed-in request simply lives no longer than its session.
	stream := r
	bound, stop := s.sessionContext(r.Context(), session)
	defer stop()
	r = r.WithContext(bound)
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		// The whole body arrives before anything acts on it, and the session
		// is looked at again once it has. A request whose session ended while
		// its body was on the way changes nothing.
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, swarmBodyLimit))
		if err != nil {
			swarmRefuse(w, http.StatusBadRequest, "INVALID_REQUEST", "the request body is too large or could not be read")
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		if !s.sessionAlive(id) {
			swarmRefuse(w, http.StatusUnauthorized, "UNAUTHENTICATED", "the session ended; sign in again")
			return
		}
		// Whatever this request changes commits only while the session
		// stands: the store asks at the commit itself, and the end of the
		// session waits for a commit that was admitted before it.
		commits := session.commits
		r = r.WithContext(core.WithCommitGate(r.Context(), func() (func(), error) { return s.admitCommit(id, commits) }))
	}
	// An answer is started only for a session that still stands. Sign-out
	// answers after its session has ended, and the stream guards each frame.
	plain := w
	w = &swarmSessionWriter{ResponseWriter: w, alive: func() bool { return s.sessionAlive(id) }}

	switch {
	case r.URL.Path == "/api/auth/logout":
		if r.Method != http.MethodPost {
			swarmMethod(w, http.MethodPost)
			return
		}
		s.signOut(id, session)
		http.SetCookie(plain, s.sessionCookie(door, "", -1))
		writeSwarmJSON(plain, http.StatusOK, map[string]any{"ok": true})
	case r.URL.Path == "/api/swarm/memories", r.URL.Path == "/api/swarm/memories/detail":
		s.memoriesHTTP(w, r)
	case r.URL.Path == "/api/swarm/issue-evidence", r.URL.Path == "/api/swarm/issue-evidence/source":
		s.issueEvidenceHTTP(w, r)
	case r.URL.Path == "/api/swarm/plant/heartbeat":
		s.plantHeartbeat(w, r, id)
	case strings.HasPrefix(r.URL.Path, "/api/swarm/line") && !s.validLineID(r.URL.Query().Get("id")):
		swarmRefuse(w, http.StatusNotFound, "NOT_FOUND", "Line unavailable.")
	case r.URL.Path == "/api/swarm/line/action/send" || r.URL.Path == "/api/swarm/line/message":
		s.lineHTTPAction(w, r, id)
	case strings.HasPrefix(r.URL.Path, "/api/swarm/station") && !stationLabel.MatchString(r.URL.Query().Get("id")):
		http.NotFound(w, r)
	case strings.HasPrefix(r.URL.Path, "/api/swarm/station/action/"), r.URL.Path == "/api/swarm/station/message":
		s.stationHTTPAction(w, r, id)
	case r.URL.Path == "/api/swarm/needs/reply", r.URL.Path == "/api/swarm/needs/cancel-preview", r.URL.Path == "/api/swarm/needs/cancel":
		s.factoryNeedHTTP(w, r, id)
	case strings.HasPrefix(r.URL.Path, "/api/swarm/shift") && !core.ValidShift(shiftSelection(r.URL.Query())):
		swarmRefuse(w, http.StatusBadRequest, "INVALID_REQUEST", "Unknown shift or activity type.")
	case r.URL.Path == "/api/swarm/agents/stream", r.URL.Path == "/api/swarm/shift/stream", r.URL.Path == "/api/swarm/capacity/stream", r.URL.Path == "/api/swarm/station/stream", r.URL.Path == "/api/swarm/needs/stream", r.URL.Path == "/api/swarm/line/stream":
		s.plantStream(plain, stream, id, session)
	case r.URL.Path == "/api/swarm/needs/detail", r.URL.Path == "/api/swarm/needs/message", r.URL.Path == "/api/swarm/needs/acknowledge":
		s.factoryNeedHTTP(w, r, id)
	case r.URL.Path == "/api/swarm/agents", r.URL.Path == "/api/swarm/shift", r.URL.Path == "/api/swarm/capacity", r.URL.Path == "/api/swarm/station", r.URL.Path == "/api/swarm/plant", r.URL.Path == "/api/swarm/needs", r.URL.Path == "/api/swarm/line":
		s.plantHTTP(w, r)
	case r.URL.Path == "/api/swarm/stream" && !r.URL.Query().Has("campaign"):
		s.plantStream(plain, stream, id, session)
	default:
		swarmRefuse(w, http.StatusNotFound, "NOT_FOUND", "no such route")
	}
}

func swarmMethod(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	swarmRefuse(w, http.StatusMethodNotAllowed, "INVALID_REQUEST", "method not allowed")
}

func (s *swarmServer) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		swarmMethod(w, http.MethodPost)
		return
	}
	var body struct {
		Token string `json:"token"`
	}
	if !decodeSwarmBody(w, r, &body) {
		return
	}
	// Both sides are hashed first, so the comparison takes the same time
	// whatever the presented length.
	presented := sha256.Sum256([]byte(strings.TrimSpace(body.Token)))
	door := swarmDoorOf(r)
	want := s.tokenHash
	if door == swarmDoorPublic {
		want = s.publicTokenHash
	}
	if subtle.ConstantTimeCompare(presented[:], want[:]) != 1 {
		if door == swarmDoorPublic {
			// The public address is reachable by anyone: slow down guessing.
			select {
			case <-time.After(time.Second):
			case <-r.Context().Done():
			}
		}
		swarmRefuse(w, http.StatusUnauthorized, "UNAUTHENTICATED", "token not accepted")
		return
	}
	id, csrf, err := s.issueDoorSession(door)
	if err != nil {
		swarmRefuse(w, http.StatusInternalServerError, "INTERNAL", "could not create a session")
		return
	}
	http.SetCookie(w, s.sessionCookie(door, id, 0))
	writeSwarmJSON(w, http.StatusOK, map[string]any{"ok": true, "csrf_token": csrf})
}

// The configured origin is the trust boundary. Substituting the
// identifier may change only its path, never its authority or scheme.
func validSwarmTrackerTemplate(raw string) bool {
	if raw == "" {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Hostname() == "" || u.Opaque != "" || strings.ContainsAny(raw, "?#\\") || strings.Contains(u.Host, "{") || strings.Count(raw, "{id}") != 1 || !strings.Contains(u.Path, "{id}") {
		return false
	}
	name, _ := os.Hostname()
	return u.Scheme == "https" || u.Scheme == "http" && (strings.EqualFold(u.Hostname(), name) || u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback())
}

func runSwarmServe(ctx context.Context, store *core.Store, args []string) (any, error) {
	fs := flags("swarm serve")
	port := fs.Int("port", swarmDefaultPort, "loopback port")
	collection := fs.String("collection", "", "collection (repository) to show")
	tokenFile := fs.String("token-file", "", "owner-only token file (default: the Cairn state directory)")
	bindings := fs.String("bindings", "", "coordination bindings directory for the Herdr read (default: the Cairn state directory)")
	boardURL := fs.String("board-url", "", "checked board question address, with {id} in the path")
	planeURL := fs.String("plane-url", "", "address of a tracker item, with {id} for the identifier")
	tailnetSocket := fs.String("tailnet-socket", "", "Unix socket for Tailscale Serve to proxy to (with --tailnet-origin and --tailnet-login)")
	tailnetOrigin := fs.String("tailnet-origin", "", "https address of the page on the tailnet")
	tailnetLogin := fs.String("tailnet-login", "", "the tailnet login that may open the page on the tailnet address")
	tailnetClients := fs.String("tailnet-clients", "", "file that lists the tailnet addresses of the devices that may open the page there")
	publicSocket := fs.String("public-socket", "", "Unix socket for cloudflared to proxy a public host name to (with --public-origin)")
	publicOrigin := fs.String("public-origin", "", "https address of the page on its public host name")
	publicTokenFile := fs.String("public-token-file", "", "owner-only sign-in token file of the public address (default: swarm-public.token in the Cairn state directory)")
	accessTeam := fs.String("access-team", "", "optional Cloudflare Access team address of the public address, https://TEAM.cloudflareaccess.com (with --access-aud and --access-email)")
	accessAudience := fs.String("access-aud", "", "Application Audience (AUD) tag of the Access application")
	accessEmail := fs.String("access-email", "", "the one email address that may open the page on the public address")
	promptLines := fs.Bool("prompt-lines", true, "show the first line of the newest prompt typed into each session, read from the clients' own prompt history files")
	usageURL := fs.String("usage-url", "", "loopback address of the host's quota observations (agent-usage-quota-observations/1)")
	tokensURL := fs.String("tokens-url", "", "loopback address of the host's token counts (token-dashboard.daily-burn.v1)")
	subscriptionMap := fs.String("subscriptions", "", "file that maps each binding to a subscription and its account name of the usage service")
	usagePage := fs.String("usage-page-url", "", "address of the host's page with the detail of quota")
	tokensPage := fs.String("tokens-page-url", "", "address of the host's page with the detail of token use")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if fs.NArg() != 0 || strings.TrimSpace(*collection) == "" || *port < 0 || *port > 65535 {
		return nil, invalid("usage: cairn swarm serve --collection REPO [--port PORT] [--token-file PATH] [--bindings DIR] [--plane-url TEMPLATE] [--prompt-lines=false] [--usage-url URL] [--tokens-url URL] [--subscriptions PATH] [--usage-page-url URL] [--tokens-page-url URL] [--tailnet-socket PATH --tailnet-origin URL --tailnet-login LOGIN --tailnet-clients PATH] [--public-socket PATH --public-origin URL [--public-token-file PATH] [--access-team URL --access-aud TAG --access-email EMAIL]]")
	}
	var tailnet *swarmTailnet
	if *tailnetSocket != "" || *tailnetOrigin != "" || *tailnetLogin != "" || *tailnetClients != "" {
		if *tailnetSocket == "" || *tailnetOrigin == "" || *tailnetLogin == "" || *tailnetClients == "" {
			return nil, invalid("the tailnet address needs --tailnet-socket, --tailnet-origin, --tailnet-login and --tailnet-clients together")
		}
		door, tErr := parseSwarmTailnet(*tailnetOrigin, *tailnetLogin)
		if tErr != nil {
			return nil, tErr
		}
		if door.clients, tErr = readSwarmTailnetClients(*tailnetClients); tErr != nil {
			return nil, tErr
		}
		own, oErr := net.InterfaceAddrs()
		if oErr != nil {
			return nil, oErr
		}
		if address, listed := swarmListedOwnAddress(door.clients, own); listed {
			return nil, invalid("--tailnet-clients lists " + address.String() + ", an address of this host: every local user and container would be admitted")
		}
		tailnet = door
	}
	var public *swarmPublic
	if *publicSocket != "" || *publicOrigin != "" || *publicTokenFile != "" {
		if *publicSocket == "" || *publicOrigin == "" {
			return nil, invalid("the public address needs --public-socket and --public-origin together")
		}
		door, pErr := parseSwarmPublic(*publicOrigin)
		if pErr != nil {
			return nil, pErr
		}
		if *tailnetSocket != "" && filepath.Clean(*tailnetSocket) == filepath.Clean(*publicSocket) {
			return nil, invalid("--public-socket must differ from --tailnet-socket")
		}
		public = door
	}
	if *accessTeam != "" || *accessAudience != "" || *accessEmail != "" {
		if public == nil || *accessTeam == "" || *accessAudience == "" || *accessEmail == "" {
			return nil, invalid("Cloudflare Access needs --access-team, --access-aud and --access-email together, with the public address")
		}
		access, aErr := parseSwarmAccess(*accessTeam, *accessAudience, *accessEmail)
		if aErr != nil {
			return nil, aErr
		}
		public.access = access
	}
	if !validSwarmTrackerTemplate(*boardURL) {
		return nil, invalid("BOARD_DESTINATION_REFUSED")
	}
	if !validSwarmTrackerTemplate(*planeURL) {
		return nil, invalid("TRACKER_DESTINATION_REFUSED")
	}
	if *usageURL != "" && !validSwarmHostTarget(*usageURL) || *tokensURL != "" && !validSwarmHostTarget(*tokensURL) {
		return nil, invalid("HOST_READ_TARGET_REFUSED")
	}
	if !validSwarmUsagePage(*usagePage) || !validSwarmUsagePage(*tokensPage) {
		return nil, invalid("USAGE_DESTINATION_REFUSED")
	}
	var subscriptions *swarmSubscriptions
	if *subscriptionMap != "" {
		var sErr error
		if subscriptions, sErr = readSwarmSubscriptions(*subscriptionMap); sErr != nil {
			return nil, sErr
		}
	}
	// The view never writes a schema, so it needs the store it was built for.
	if err := store.CheckCompatibilityFloor(ctx, 98); err != nil {
		return nil, err
	}
	path, err := swarmTokenPath(*tokenFile)
	if err != nil {
		return nil, err
	}
	token, err := readOrCreateSwarmToken(path)
	if err != nil {
		return nil, err
	}
	if *boardURL != "" && (strings.Contains(*boardURL, token) || swarmPromptMask(*boardURL) != *boardURL) {
		return nil, invalid("BOARD_DESTINATION_REFUSED")
	}
	directory := *bindings
	if directory == "" {
		home, hErr := dataDirectory()
		if hErr != nil {
			return nil, hErr
		}
		directory = filepath.Join(home, "coordination", "bindings")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(*port))
	if err != nil {
		return nil, err
	}
	bound := listener.Addr().(*net.TCPAddr).Port
	var tailnetListener net.Listener
	if tailnet != nil {
		// After the loopback port: a server that still runs has refused this
		// start by now, so a socket found at the path is a stale one.
		if tailnetListener, err = listenSwarmSocket(*tailnetSocket); err != nil {
			_ = listener.Close()
			return nil, err
		}
	}
	var publicToken string
	if public != nil {
		publicPath, pErr := swarmPublicTokenPath(*publicTokenFile)
		if pErr != nil {
			_ = listener.Close()
			return nil, pErr
		}
		if publicToken, pErr = readOrCreateSwarmToken(publicPath); pErr != nil {
			_ = listener.Close()
			return nil, pErr
		}
		if publicToken == token {
			_ = listener.Close()
			return nil, invalid("the public token file must hold a token other than the loopback token")
		}
	}
	var accessListener net.Listener
	if public != nil {
		if accessListener, err = listenSwarmSocketFor("--public-socket", *publicSocket); err != nil {
			_ = listener.Close()
			if tailnetListener != nil {
				_ = tailnetListener.Close()
			}
			return nil, err
		}
	}
	server := newSwarmServer(store, *collection, bound, token, nil)
	server.panes.read = newHerdrPaneReader(directory, "/proc", server.stationUsers.Load)
	server.planeURL = *planeURL
	server.boardURL = *boardURL
	server.tailnet = tailnet
	server.public = public
	if public != nil {
		server.publicTokenHash = sha256.Sum256([]byte(publicToken))
		server.publicTokenLength = len(publicToken)
	}
	// The true window fill comes from the harness transcripts of this host.
	server.windows = newSwarmWindowLoop(newTranscriptWindowReader(directory, "/proc"), 15*time.Second, 60*time.Second)
	server.prompts = swarmPromptLoopFor(*promptLines, directory)
	server.subscriptions, server.quotaPage, server.tokenPage = subscriptions, *usagePage, *tokensPage
	if *usageURL != "" {
		server.usage = newSwarmUsageLoop(newSwarmUsageReader(*usageURL), usageInterval, usageDeadline)
	}
	if *tokensURL != "" {
		server.tokens = newSwarmTokenLoop(newSwarmTokenReader(*tokensURL), tokenInterval, tokenDeadline)
	}
	fmt.Fprintf(os.Stderr, "cairn swarm view: http://127.0.0.1:%d/ (collection %s; token file %s)\n", bound, *collection, path)
	httpServer, tailnetServer := swarmDoorServers(ctx, server, tailnetListener != nil)
	servers := []*http.Server{httpServer}
	failed := make(chan error, 3)
	go func() { failed <- httpServer.Serve(listener) }()
	if tailnetServer != nil {
		servers = append(servers, tailnetServer)
		fmt.Fprintf(os.Stderr, "cairn swarm view: tailnet address %s/ (socket %s; %d client addresses)\n", tailnet.origin, *tailnetSocket, len(tailnet.clients))
		go func() { failed <- tailnetServer.Serve(tailnetListener) }()
	}
	if accessListener != nil {
		publicServer := swarmPublicServer(ctx, server)
		servers = append(servers, publicServer)
		guard := "page token only"
		if public.access != nil {
			guard = "page token and Cloudflare Access team " + public.access.team + " for " + public.access.email
		}
		fmt.Fprintf(os.Stderr, "cairn swarm view: public address %s/ (socket %s; %s)\n", public.origin, *publicSocket, guard)
		go func() { failed <- publicServer.Serve(accessListener) }()
	}
	stop := func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, each := range servers {
			_ = each.Shutdown(shutdown)
			_ = each.Close()
		}
	}
	select {
	case <-ctx.Done():
		stop()
		return nil, nil
	case err = <-failed:
		// One door failed: close the other too, so that the unit restarts whole.
		stop()
		if errors.Is(err, http.ErrServerClosed) {
			return nil, nil
		}
		return nil, err
	}
}

// runSwarmURL prints the page address with the token in the URL fragment. A
// fragment is not sent to the server and is not written to a log; the page
// reads it, signs in and removes it from the address bar.
func runSwarmURL(args []string) (any, error) {
	fs := flags("swarm url")
	port := fs.Int("port", swarmDefaultPort, "loopback port")
	tokenFile := fs.String("token-file", "", "owner-only token file (default: the Cairn state directory)")
	publicOrigin := fs.String("public-origin", "", "print the public address with its own token instead")
	publicTokenFile := fs.String("public-token-file", "", "sign-in token file of the public address (default: the Cairn state directory)")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if fs.NArg() != 0 || *port < 1 || *port > 65535 {
		return nil, invalid("usage: cairn swarm url [--port PORT] [--token-file PATH] [--public-origin URL [--public-token-file PATH]]")
	}
	if *publicOrigin != "" {
		door, err := parseSwarmPublic(*publicOrigin)
		if err != nil {
			return nil, err
		}
		path, err := swarmPublicTokenPath(*publicTokenFile)
		if err != nil {
			return nil, err
		}
		token, err := readOrCreateSwarmToken(path)
		if err != nil {
			return nil, err
		}
		return map[string]any{"url": door.origin + "/#token=" + token, "token_file": path}, nil
	}
	path, err := swarmTokenPath(*tokenFile)
	if err != nil {
		return nil, err
	}
	token, err := readOrCreateSwarmToken(path)
	if err != nil {
		return nil, err
	}
	return map[string]any{"url": fmt.Sprintf("http://127.0.0.1:%d/#token=%s", *port, token), "token_file": path}, nil
}
