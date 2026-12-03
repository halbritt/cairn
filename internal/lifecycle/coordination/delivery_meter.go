package coordination

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/lifecycle/value"
	"github.com/halbritt/cairn/localapi"
)

func (c *CLI) visibleDeliveryDisposition(config, state, attempt *value.Value) string {
	if value.SameText(attempt.Get("admission_kind"), "digest") {
		return "digest"
	}
	var nativeIDVal *value.Value
	if state != nil && state.Kind == value.Object {
		nativeIDVal = state.Get("agent").Get("native_session_id")
	}
	if compact, _, err := c.effectiveSessionInboxOptions(config, nativeIDVal); err == nil && compact {
		return "compact"
	}
	return "full"
}

// deliveryObservationRequestID derives a stable request_id from all logical
// delivery and visible-injection fields so retries replay cleanly while
// distinct visible injections never collide on IDEMPOTENCY_CONFLICT.
func deliveryObservationRequestID(repo, harness, hookEvent, attemptID, deliveryID, nativeSessionID, disposition, expansionReason string, bytesLen int64, fallback func() string) (string, bool) {
	if attemptID == "" || deliveryID == "" {
		return fallback(), false
	}
	key := strings.Join([]string{
		"cairn.delivery-observation/2",
		repo,
		harness,
		hookEvent,
		attemptID,
		deliveryID,
		nativeSessionID,
		disposition,
		expansionReason,
		strconv.FormatInt(bytesLen, 10),
	}, "\x00")
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte(key)).String(), true
}

func (c *CLI) buildDeliveryObservationRequest(config, state, attempt *value.Value, hookEvent, disposition, expansionReason, payload string) (core.DeliveryObservationRequest, bool) {
	var zero core.DeliveryObservationRequest
	if config == nil || config.Kind != value.Object || payload == "" {
		return zero, false
	}
	if setting := config.Get("delivery_observations"); setting != nil && setting.Kind == value.Bool && !setting.Boolean {
		return zero, false
	}
	if raw, ok := c.lookupEnv("CAIRN_DELIVERY_OBSERVATIONS"); ok {
		v := strings.ToLower(strings.TrimSpace(raw))
		if v == "0" || v == "false" || v == "no" || v == "off" {
			return zero, false
		}
	}
	repo := strings.TrimSpace(nativeText(config.Get("repo")))
	harness := strings.TrimSpace(nativeText(config.Get("harness")))
	hookEvent = strings.TrimSpace(hookEvent)
	if repo == "" || harness == "" || hookEvent == "" {
		return zero, false
	}
	if disposition == "" {
		disposition = c.visibleDeliveryDisposition(config, state, attempt)
	}
	attemptID := ""
	deliveryID := ""
	if attempt != nil && attempt.Kind == value.Object {
		attemptID = nativeText(attempt.Get("attempt_id"))
		deliveryID = nativeText(attempt.Get("delivery").Get("delivery_id"))
	}
	nativeSessionID := ""
	if state != nil && state.Kind == value.Object {
		nativeSessionID = nativeText(state.Get("agent").Get("native_session_id"))
	}
	bytesLen := int64(len(payload))
	reqID, deterministic := deliveryObservationRequestID(repo, harness, hookEvent, attemptID, deliveryID, nativeSessionID, disposition, expansionReason, bytesLen, c.newUUID)
	var clientGeneratedAt *time.Time
	if !deterministic {
		now := c.clock().UTC()
		clientGeneratedAt = &now
	}
	return core.DeliveryObservationRequest{
		RequestID:         reqID,
		Repo:              repo,
		Harness:           harness,
		HookEvent:         hookEvent,
		AttemptID:         attemptID,
		DeliveryID:        deliveryID,
		NativeSessionID:   nativeSessionID,
		ClientGeneratedAt: clientGeneratedAt,
		Disposition:       disposition,
		InjectedBytes:     &bytesLen,
		InjectedUnit:      "utf8_bytes",
		InjectedTokenizer: "utf8_byte_len",
		ExpansionReason:   expansionReason,
	}, true
}

func shouldSuppressMissingClientDiagnostic(socket, tokenFile string, err error) bool {
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Code != "CLIENT_SETUP_FAILED" || !errors.Is(err, os.ErrNotExist) {
		return false
	}
	if tokenFile == "" {
		return false
	}
	if _, tokErr := os.Stat(tokenFile); !errors.Is(tokErr, os.ErrNotExist) {
		return false
	}
	_, sockErr := os.Stat(socket)
	return errors.Is(sockErr, os.ErrNotExist)
}

func reportDeliveryMeterError(errOut io.Writer, err error) {
	if err == nil || errOut == nil {
		return
	}
	_, _ = fmt.Fprintf(errOut, "Cairn coordination diagnostic: phase=delivery_observation error=%s\n", err.Error())
}

func (c *CLI) emitDeliveryObservation(ctx context.Context, config *value.Value, req core.DeliveryObservationRequest) error {
	sockVal := config.Get("socket")
	if !value.Truth(sockVal) {
		sockVal = config.Get("api_socket")
	}
	socket, err := c.pathText(sockVal)
	if err != nil {
		return err
	}
	if socket == "" {
		return nil
	}
	tokenFile, err := c.pathText(config.Get("token_file"))
	if err != nil {
		return err
	}
	if tokenFile == "" {
		return nil
	}
	api, err := localapi.NewClient(socket, tokenFile)
	if err != nil {
		if shouldSuppressMissingClientDiagnostic(socket, tokenFile, err) {
			return nil
		}
		return err
	}
	defer api.Close()
	callCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	var resp json.RawMessage
	return api.Call(callCtx, "delivery-observation", req, &resp)
}

func (c *CLI) queueDeliveryObservationReport(reports *[]InboxRecallReport, ctx context.Context, config, state, attempt *value.Value, hookEvent, disposition, expansionReason, payload string, errOut io.Writer) {
	req, ok := c.buildDeliveryObservationRequest(config, state, attempt, hookEvent, disposition, expansionReason, payload)
	if !ok {
		return
	}
	emit := func(cfg *value.Value) error {
		if err := c.emitDeliveryObservation(ctx, cfg, req); err != nil {
			reportDeliveryMeterError(errOut, err)
		}
		return nil
	}
	if reports == nil {
		_ = emit(config)
		return
	}
	cfgClone := nativeClone(config)
	*reports = append(*reports, func() error {
		return emit(cfgClone)
	})
}
