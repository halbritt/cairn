package embeddings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"
)

type Server string

const (
	Embedder     Server = "embedder"
	RerankServer Server = "reranker"
)

type Reason string

const (
	Down         Reason = "down"
	Slow         Reason = "slow"
	Failed       Reason = "failed"
	Unavailable  Reason = "unavailable"
	ModelChanged Reason = "model_changed"
	InputTooLong Reason = "input_too_long"
	Unauthorized Reason = "unauthorized_destination"
	Truncation   Reason = "suspected_truncation"
)

// Warning gives callers a stable server and reason for search, status and logs.
// Its message contains only client-generated text, never a server error body.
type Warning struct {
	Server Server
	Reason Reason
	detail string
	cause  error // only safe client sentinels
}

var ErrInputTooLong = errors.New("input is too long")

func (w *Warning) Unwrap() error { return w.cause }

func (w *Warning) Error() string {
	if w.Reason == ModelChanged {
		return "Embedding model changed. Rebuild the index and use keyword search meanwhile."
	}
	if w.Reason == Truncation {
		return "Embedder may be silently truncating passages."
	}
	fallback := "Use keyword search."
	if w.Server == RerankServer {
		fallback = "Keep the original result order."
	}
	return fmt.Sprintf("%s %s. %s", w.Server, w.detail, fallback)
}

type endpoint struct {
	destination Destination
	permission  Permission
	http        *http.Client
	key, model  string
	server      Server
	lifetime    context.Context
	close       context.CancelFunc
}

func openEndpoint(ctx context.Context, cfg EndpointConfig, server Server) (*endpoint, error) {
	resource := "embeddings"
	if server == RerankServer {
		resource = "rerank"
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	e := &endpoint{server: server, key: cfg.APIKey, model: cfg.Model}
	var d Destination
	var err error
	switch {
	case cfg.Socket == "":
		d, err = resolveDestination(ctx, cfg.Endpoint, resource, net.DefaultResolver.LookupNetIP)
	case cfg.Endpoint == "":
		d, err = socketDestination(cfg.Socket, resource)
	default:
		err = fmt.Errorf("%w: supply only one of an endpoint and a Unix socket", ErrDestination)
	}
	if err != nil {
		if errors.Is(err, ErrDestination) {
			return nil, e.destinationWarning(err.Error())
		}
		return nil, e.transportError(err)
	}
	timeout := cfg.RequestTimeout
	if timeout <= 0 {
		timeout = 45 * time.Second
	}
	client, permission, err := destinationClient(d, cfg.Grants, timeout)
	if err != nil {
		return nil, e.destinationWarning(err.Error())
	}
	e.destination, e.http, e.permission = d, client, permission
	e.lifetime, e.close = context.WithCancel(context.Background())
	return e, nil
}

func (e *endpoint) Destination() Destination { return e.destination }

// Permission reports the authority used to open this client. Local-only
// notes can be sent to LocalMachine and OwnerMachine destinations.
func (e *endpoint) Permission() Permission { return e.permission }

// Close cancels active calls and releases idle HTTP connections.
func (e *endpoint) Close() {
	e.close()
	e.http.CloseIdleConnections()
}

func (e *endpoint) operation(ctx context.Context, limit time.Duration) (context.Context, func()) {
	var cancel context.CancelFunc
	if limit > 0 {
		ctx, cancel = context.WithTimeout(ctx, limit)
	} else {
		ctx, cancel = context.WithCancel(ctx)
	}
	stop := context.AfterFunc(e.lifetime, cancel)
	if e.lifetime.Err() != nil {
		cancel()
	}
	return ctx, func() {
		stop()
		cancel()
	}
}

func (e *endpoint) warn(reason Reason, detail string) *Warning {
	return &Warning{Server: e.server, Reason: reason, detail: detail}
}

func (e *endpoint) destinationWarning(detail string) *Warning {
	warning := e.warn(Unauthorized, detail)
	warning.cause = ErrDestination
	return warning
}

func (e *endpoint) contextError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		warning := e.warn(Slow, "timed out")
		warning.cause = context.DeadlineExceeded
		return warning
	}
	return err
}

func (e *endpoint) transportError(err error) error {
	var timeout net.Error
	var network *net.OpError
	var dns *net.DNSError
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return e.contextError(err)
	case errors.Is(err, ErrRedirect):
		warning := e.warn(Failed, "returned a blocked redirect")
		warning.cause = ErrRedirect
		return warning
	case errors.Is(err, ErrDestination):
		return e.destinationWarning("destination was blocked")
	case errors.As(err, &timeout) && timeout.Timeout():
		return e.contextError(context.DeadlineExceeded)
	case errors.As(err, &dns), errors.As(err, &network) && network.Op == "dial":
		return e.warn(Down, "could not be reached")
	default:
		return e.warn(Failed, "request failed")
	}
}

func (e *endpoint) post(ctx context.Context, input any) ([]byte, error) {
	body, err := json.Marshal(input)
	if err != nil {
		return nil, e.warn(Failed, "request could not be encoded")
	}
	raw, status, err := PostJSON(ctx, e.http, e.destination.Endpoint, e.key, body, 16<<20)
	switch {
	case ctx.Err() != nil:
		return nil, e.contextError(ctx.Err())
	case err != nil:
		return nil, e.transportError(err)
	case status == http.StatusOK:
		return raw, nil
	case inputTooLong(status, raw):
		warning := e.warn(InputTooLong, "refused a long input")
		warning.cause = ErrInputTooLong
		return nil, warning
	case status == http.StatusRequestTimeout || status == http.StatusGatewayTimeout:
		return nil, e.contextError(context.DeadlineExceeded)
	case status == http.StatusServiceUnavailable || status == http.StatusNotFound || status == http.StatusNotImplemented:
		return nil, e.warn(Unavailable, fmt.Sprintf("is unavailable (HTTP %d)", status))
	default:
		return nil, e.warn(Failed, fmt.Sprintf("returned HTTP %d", status))
	}
}

// CloseIdleConnections retires a failed destination without cancelling other calls.
func (e *endpoint) CloseIdleConnections() { e.http.CloseIdleConnections() }
