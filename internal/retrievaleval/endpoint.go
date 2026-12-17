package retrievaleval

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// errRedirect stops a request that the server redirects: note text is sent
// only to the loopback address that was checked.
var errRedirect = errors.New("embedding endpoint answered with a redirect; redirects are not followed")

// Destinations lists the non-loopback addresses the operator allowed on the
// command line with --allow-host IP:PORT, each naming one of the operator's
// own machines. Note text goes to loopback addresses and to these exact
// addresses only. The zero value allows loopback only.
type Destinations map[string]bool

func (d *Destinations) String() string {
	out := []string{}
	for a := range *d {
		out = append(out, a)
	}
	return strings.Join(out, ",")
}

// Set accepts one IP:PORT; host names are refused so the address that is
// checked is the address that is dialled.
func (d *Destinations) Set(v string) error {
	host, port, err := net.SplitHostPort(v)
	if err != nil || port == "" || port == "0" {
		return fmt.Errorf("--allow-host %q: want IP:PORT, for example 192.0.2.10:8080", v)
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return fmt.Errorf("--allow-host %q: the host must be an IP address, not a name", v)
	}
	if *d == nil {
		*d = Destinations{}
	}
	(*d)[net.JoinHostPort(ip.String(), port)] = true
	return nil
}

// allows reports whether a dial address (IP:PORT) may receive note text.
func (d Destinations) allows(addr string) bool {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || d[net.JoinHostPort(ip.String(), port)]
}

// addAllowHost registers the --allow-host flag.
func addAllowHost(fs *flag.FlagSet, d *Destinations) {
	fs.Var(d, "allow-host", "also allow this exact IP:PORT, one of your own machines, to receive note text (repeatable; default: loopback only)")
}

// CheckLoopbackURL accepts only an http or https URL whose host is an
// explicit loopback IP address (127.0.0.0/8 or ::1). Note text must not
// leave this machine, so host names, including "localhost", are refused.
func CheckLoopbackURL(base string) error { return CheckURL(base, nil) }

// CheckURL accepts an http or https URL whose host is an explicit loopback
// IP address or an IP:PORT the operator allowed. Host names, including
// "localhost", are refused.
func CheckURL(base string, allow Destinations) error {
	u, err := url.Parse(base)
	if err != nil {
		return fmt.Errorf("endpoint %q: %w", base, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("endpoint %q: want an http:// or https:// URL", base)
	}
	if u.User != nil {
		return fmt.Errorf("endpoint %q: credentials in the URL are not accepted; use --api-key-env", base)
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	if ip := net.ParseIP(u.Hostname()); ip != nil && allow.allows(net.JoinHostPort(ip.String(), port)) {
		return nil
	}
	return fmt.Errorf("endpoint %q: the host must be a loopback IP address such as 127.0.0.1 or [::1], or an IP:PORT named with --allow-host", base)
}

// loopbackClient never follows redirects, ignores proxy settings and dials
// loopback addresses only.
func loopbackClient(timeout time.Duration) *http.Client { return destinationClient(timeout, nil) }

// destinationClient never follows redirects, ignores proxy settings and
// dials loopback addresses and the allowed addresses only.
func destinationClient(timeout time.Duration, allow Destinations) *http.Client {
	dialer := &net.Dialer{Timeout: 30 * time.Second}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if !allow.allows(addr) {
				return nil, fmt.Errorf("refusing to connect to %s: not loopback and not allowed with --allow-host", addr)
			}
			return dialer.DialContext(ctx, network, addr)
		},
		MaxIdleConns:        16,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errRedirect
		},
	}
}

// NewEndpoint is the only way to build an endpoint client: it checks the
// address and uses a client that sends note text only to loopback addresses
// and to the addresses in allow.
func NewEndpoint(base, model string, timeout time.Duration, allow Destinations) (*Endpoint, error) {
	if err := CheckURL(base, allow); err != nil {
		return nil, err
	}
	return &Endpoint{Base: base, Model: model, Client: destinationClient(timeout, allow), Retries: 3}, nil
}

// serverModel summarizes, from GET {base}/models, the stable fields of the
// model this client asks for: its id and the metadata the server reports
// for it (llama-server reports file size, parameters and width). Other
// listed models, the order of the list and volatile fields such as creation
// times are ignored. When the requested name is not listed and the server
// lists exactly one model, that one is used. An endpoint without /models
// gives "unavailable".
func (e *Endpoint) serverModel(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(e.Base, "/")+"/models", nil)
	if err != nil {
		return "", err
	}
	if e.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+e.APIKey)
	}
	resp, err := e.Client.Do(req)
	if err != nil {
		if errors.Is(err, errRedirect) {
			return "", err
		}
		return "", fmt.Errorf("read the server's models: %w", err)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	resp.Body.Close()
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "unavailable", nil
	}
	var parsed struct {
		Data []struct {
			ID   string         `json:"id"`
			Meta map[string]any `json:"meta"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || len(parsed.Data) == 0 {
		return "unavailable", nil
	}
	pick := -1
	for i, d := range parsed.Data {
		if d.ID == e.Model {
			pick = i
		}
	}
	if pick < 0 && len(parsed.Data) == 1 {
		pick = 0
	}
	if pick < 0 {
		return "", fmt.Errorf("the server lists %d models and none is named %q; pass --model with one of their ids", len(parsed.Data), e.Model)
	}
	// Marshalling a map sorts its keys, so the summary is canonical.
	b, err := json.Marshal(map[string]any{"id": parsed.Data[pick].ID, "meta": parsed.Data[pick].Meta})
	return string(b), err
}

// Probe texts are embedded alone, one per request, at the start of every
// embedding run, at each checkpoint and before missing questions are added
// later. Every later run must reproduce the first run's probe vectors, so
// one vector set never mixes models, quantizations, pooling or templates.
var probeTexts = []string{
	"Record the decision and the reason for it before the session ends.",
	"How do I resume a stopped test suite after the host restarts?",
}

// ProbeMinCosine is the lowest cosine similarity accepted between a probe
// vector and the one recorded when the set was started. In the prototype
// measurements, a correct setup scored at least 0.99896 across batch sizes
// and GPUs, and every misconfiguration (another model, pooling or template)
// at most 0.953; 0.99 lies between them. A quantization change of the same
// model can stay above it; the server's model metadata (file size) and the
// model name in every response pin that.
const ProbeMinCosine = 0.99

func probeKeys(p Preset) map[string]string {
	keys := map[string]string{}
	for i, t := range probeTexts {
		keys[fmt.Sprintf("document:%d", i)] = p.document(t)
		keys[fmt.Sprintf("query:%d", i)] = p.query(t)
	}
	return keys
}

// checkProbes embeds the probes and records them in a new set, or compares
// them with the recorded ones. It also pins the vector width.
func checkProbes(ctx context.Context, e *Endpoint, p Preset, set *VectorSet) (float64, error) {
	fresh := len(set.Probes) == 0
	if fresh && len(set.Docs) > 0 {
		return 0, errors.New("this vector set was started before probe pinning; choose another --label")
	}
	got := map[string][]float32{}
	for key, text := range probeKeys(p) {
		out, model, err := e.embedReport(ctx, []string{text})
		if err != nil {
			return 0, fmt.Errorf("embed probe: %w", err)
		}
		if old := set.Identity["model_reported"]; old != "" && model != old {
			return 0, fmt.Errorf("the endpoint now reports model %q; this set was embedded with %q; choose another --label", model, old)
		}
		if model != "" {
			set.Identity["model_reported"] = model
		}
		got[key] = normalized(out[0])
	}
	width := 0
	for _, v := range got {
		if width != 0 && len(v) != width {
			return 0, errors.New("the endpoint returned probe vectors of different widths")
		}
		width = len(v)
	}
	if set.Dimensions != 0 && width != set.Dimensions {
		return 0, fmt.Errorf("the endpoint now returns %d dimensions; this set has %d", width, set.Dimensions)
	}
	if fresh {
		set.Probes = got
		set.Dimensions = width
		return 1, nil
	}
	minCos := 1.0
	for key, v := range got {
		old, ok := set.Probes[key]
		if !ok || len(old) != len(v) {
			return 0, errors.New("the recorded probes do not match this preset")
		}
		minCos = math.Min(minCos, dot(old, v))
	}
	if minCos < ProbeMinCosine {
		return minCos, fmt.Errorf("the endpoint's probe vectors differ from the ones recorded when this set was started (cosine %.6f < %.4f): a different model, quantization or setting is serving; choose another --label", minCos, ProbeMinCosine)
	}
	return minCos, nil
}

// pinServer records the server's model summary in a new set or refuses a
// set started against a different one.
func pinServer(ctx context.Context, e *Endpoint, set *VectorSet) error {
	models, err := e.serverModel(ctx)
	if err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(models))
	digest := hex.EncodeToString(sum[:])
	if old, ok := set.Identity["server_models_sha256"]; ok && old != digest {
		return errors.New("the endpoint reports a different loaded model than when this set was started; choose another --label")
	}
	set.Identity["server_models_sha256"] = digest
	set.Identity["server_models"] = models
	return nil
}

// Pinned reports whether a vector set carries the identity that ties all of
// its vectors to one model: probes and server metadata for an endpoint
// set, a model digest and a verified re-embedding for a worker set. Sets
// without a pin are scored but get no verdict.
func Pinned(v *VectorSet) bool {
	switch v.Identity["kind"] {
	case "endpoint":
		return len(v.Probes) > 0 && v.Identity["server_models_sha256"] != ""
	case "worker":
		n, err := strconv.Atoi(v.Identity["verified_notes"])
		return v.Identity["model_sha256"] != "" && err == nil && n > 0
	}
	return false
}

// privateIdentity lists identity fields that stay in the private vector file:
// they can hold local addresses or model file paths.
var privateIdentity = map[string]bool{"endpoint": true, "server_models": true}
