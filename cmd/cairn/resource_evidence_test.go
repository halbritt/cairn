package main

import (
	"context"
	"strings"
	"testing"

	"github.com/halbritt/cairn/core"
)

func TestResourceEvidenceCommandDecodingAndHelp(t *testing.T) {
	offlineCommandEnvironment(t)
	ctx := context.Background()
	result, err := run(ctx, []string{"resource-export", "--help"}, unreadHelpInput{})
	usage, ok := result.(commandHelp)
	if err != nil || !ok || !strings.Contains(string(usage), "--campaign") || !strings.Contains(string(usage), "REPO") {
		t.Fatalf("help: %T %q %v", result, usage, err)
	}
	result, err = run(ctx, []string{"help", "resource-export"}, unreadHelpInput{})
	if err != nil || result.(commandHelp) != usage {
		t.Fatalf("help topic mismatch: %v %v", result, err)
	}
	_, err = dispatchStore(ctx, nil, []string{"resource-export", "--campaign", "camp", "--since", "not-a-time", "repo"}, nil)
	var coreErr *core.Error
	if err == nil || !strings.Contains(err.Error(), "--since must be RFC3339") {
		_ = coreErr
		t.Fatalf("want RFC3339 refusal, got %v", err)
	}
	_, err = dispatchStore(ctx, nil, []string{"resource-export", "repo"}, nil)
	if err == nil || !strings.Contains(err.Error(), "requires --campaign") {
		t.Fatalf("want campaign refusal, got %v", err)
	}
}
