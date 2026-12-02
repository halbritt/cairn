package coordination

import (
	"context"
	"encoding/json"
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

func deliveryObservationRequestID(attemptID, deliveryID, expansionReason string, fallback func() string) string {
	if attemptID != "" && deliveryID != "" {
		return uuid.NewSHA1(uuid.NameSpaceURL, []byte("cairn.delivery-observation/1:"+attemptID+":"+deliveryID+":"+expansionReason)).String()
	}
	return fallback()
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
	now := c.clock().UTC()
	return core.DeliveryObservationRequest{
		RequestID:         deliveryObservationRequestID(attemptID, deliveryID, expansionReason, c.newUUID),
		Repo:              repo,
		Harness:           harness,
		HookEvent:         hookEvent,
		AttemptID:         attemptID,
		DeliveryID:        deliveryID,
		NativeSessionID:   nativeSessionID,
		ClientGeneratedAt: &now,
		Disposition:       disposition,
		InjectedBytes:     &bytesLen,
		InjectedUnit:      "utf8_bytes",
		InjectedTokenizer: "utf8_byte_len",
		ExpansionReason:   expansionReason,
	}, true
}

func (c *CLI) emitDeliveryObservation(ctx context.Context, config *value.Value, req core.DeliveryObservationRequest) {
	sockVal := config.Get("socket")
	if !value.Truth(sockVal) {
		sockVal = config.Get("api_socket")
	}
	socket, err := c.pathText(sockVal)
	if err != nil || socket == "" {
		return
	}
	tokenFile, err := c.pathText(config.Get("token_file"))
	if err != nil || tokenFile == "" {
		return
	}
	api, err := localapi.NewClient(socket, tokenFile)
	if err != nil {
		return
	}
	defer api.Close()
	callCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	var resp json.RawMessage
	_ = api.Call(callCtx, "delivery-observation", req, &resp)
}

func (c *CLI) queueDeliveryObservationReport(reports *[]InboxRecallReport, ctx context.Context, config, state, attempt *value.Value, hookEvent, disposition, expansionReason, payload string) {
	req, ok := c.buildDeliveryObservationRequest(config, state, attempt, hookEvent, disposition, expansionReason, payload)
	if !ok {
		return
	}
	if reports == nil {
		c.emitDeliveryObservation(ctx, config, req)
		return
	}
	cfgClone := nativeClone(config)
	*reports = append(*reports, func() error {
		c.emitDeliveryObservation(ctx, cfgClone, req)
		return nil
	})
}
