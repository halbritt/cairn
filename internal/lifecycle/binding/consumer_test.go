package binding

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
)

var consumerSelf struct {
	once sync.Once
	raw  []byte
	sha  string
	err  error
}

func consumerSelfBinary(t *testing.T) ([]byte, string) {
	t.Helper()
	consumerSelf.once.Do(func() {
		var self string
		if self, consumerSelf.err = os.Executable(); consumerSelf.err != nil {
			return
		}
		if consumerSelf.raw, consumerSelf.err = os.ReadFile(self); consumerSelf.err != nil {
			return
		}
		sum := sha256.Sum256(consumerSelf.raw)
		consumerSelf.sha = hex.EncodeToString(sum[:])
	})
	if consumerSelf.err != nil {
		t.Fatal(consumerSelf.err)
	}
	return consumerSelf.raw, consumerSelf.sha
}

func consumerSHA(raw []byte) string {
	s := sha256.Sum256(raw)
	return hex.EncodeToString(s[:])
}

func consumerWrite(t *testing.T, path string, raw []byte) {
	t.Helper()
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func consumerJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

type consumerFixture struct {
	Root, Work, Binary, Config, Coord, Manifest, Receipt, ReceiptSHA string
	Memory, Coordination                                             map[string]any
	Enabled                                                          bool
}

func newConsumerFixture(t *testing.T, enabled bool) *consumerFixture {
	t.Helper()
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	f := &consumerFixture{
		Root: root, Work: filepath.Join(root, "work"),
		Binary: filepath.Join(root, "stage", "consumer"),
		Config: filepath.Join(root, "memory.json"), Coord: filepath.Join(root, "coordination.json"),
		Manifest: filepath.Join(root, "binding.json"), Receipt: filepath.Join(root, "receipt.json"),
		Enabled: enabled,
	}
	for _, p := range []string{f.Work, filepath.Dir(f.Binary)} {
		if err := os.Mkdir(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	raw, _ := consumerSelfBinary(t)
	if err := os.WriteFile(f.Binary, raw, 0o500); err != nil {
		t.Fatal(err)
	}
	f.Memory = map[string]any{"harness": "codex", "cairn": "/not-executed", "socket": "/never-open.sock", "token_file": "/never-read-token", "repo": "fixture", "recall_mode": "agent_tools", "context_bytes": 9500, "state_dir": filepath.Join(root, "memory-state"), "inbox_recall_binding": f.Manifest}
	f.Coordination = map[string]any{"harness": "codex", "cairn": "/not-executed", "socket": "/never-open.sock", "token_file": "/never-read-token", "repo": "fixture", "native_delivery": true, "state_dir": filepath.Join(root, "coord-state"), "inbox_recall_binding": f.Manifest}
	f.write(t)
	return f
}

func (f *consumerFixture) write(t *testing.T) {
	t.Helper()
	mem := consumerJSON(t, f.Memory)
	coord := consumerJSON(t, f.Coordination)
	consumerWrite(t, f.Config, mem)
	consumerWrite(t, f.Coord, coord)
	_, binarySHA := consumerSelfBinary(t)
	bd := map[string]any{"path": f.Binary, "sha256": binarySHA}
	md := map[string]any{"path": f.Config, "sha256": consumerSHA(mem)}
	cd := map[string]any{"path": f.Coord, "sha256": consumerSHA(coord)}
	manifest := map[string]any{"schema": "cairn.inbox-recall-binding/3", "enabled": f.Enabled, "binary": bd, "memory_config": md, "coordination_configs": []any{cd}}
	mr := consumerJSON(t, manifest)
	consumerWrite(t, f.Manifest, mr)
	receipt := map[string]any{"schema": "cairn.lifecycle-compatibility/2", "source_revision": "fixture-writer/v2", "binary": bd, "binding": map[string]any{"path": f.Manifest, "sha256": consumerSHA(mr), "schema": "cairn.inbox-recall-binding/3"}, "memory_config": md, "coordination_configs": []any{cd}}
	rawReceipt := consumerJSON(t, receipt)
	consumerWrite(t, f.Receipt, rawReceipt)
	f.ReceiptSHA = consumerSHA(rawReceipt)
}

func TestConsumerChild(t *testing.T) {
	rawPath := os.Getenv("CAIRN_BINDING_CONSUMER_CHILD")
	if rawPath == "" {
		return
	}
	raw, err := os.ReadFile(rawPath)
	if err != nil {
		panic(err)
	}
	var in Invocation
	if err := json.Unmarshal(raw, &in); err != nil {
		panic(err)
	}
	res, err := Check(context.Background(), in)
	if err != nil {
		_ = json.NewEncoder(os.Stdout).Encode(map[string]string{"error": err.Error()})
		os.Exit(1)
	}
	_ = json.NewEncoder(os.Stdout).Encode(res)
	os.Exit(0)
}

func runConsumerChild(t *testing.T, binary string, in Invocation) (*CheckResult, error) {
	t.Helper()
	inputFile := filepath.Join(t.TempDir(), "invocation.json")
	consumerWrite(t, inputFile, consumerJSON(t, in))
	cmd := exec.Command(binary, "-test.run=^TestConsumerChild$")
	cmd.Dir = in.Directory
	cmd.Env = append(os.Environ(), "CAIRN_BINDING_CONSUMER_CHILD="+inputFile)
	out, err := cmd.CombinedOutput()
	if err != nil {
		var errDoc map[string]string
		if jsonErr := json.Unmarshal(out, &errDoc); jsonErr == nil && errDoc["error"] != "" {
			return nil, fmt.Errorf("%s", errDoc["error"])
		}
		return nil, fmt.Errorf("child failed: %w (%s)", err, out)
	}
	var res CheckResult
	if err := json.Unmarshal(out, &res); err != nil {
		t.Fatalf("unmarshal child output %q: %v", out, err)
	}
	return &res, nil
}

func TestConsumerDisabledStagingIgnoresChangedDownstreamConfig(t *testing.T) {
	for _, entrypoint := range []string{"memory", "coordination"} {
		for _, enabled := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/enabled=%t", entrypoint, enabled), func(t *testing.T) {
				f := newConsumerFixture(t, enabled)
				path, downstream := f.Config, f.Coord
				if entrypoint == "coordination" {
					path, downstream = f.Coord, f.Config
				}
				consumerWrite(t, downstream, consumerJSON(t, map[string]any{"opaque": "changed"}))
				in := Invocation{
					EntryPoint:    entrypoint,
					ConfigPath:    path,
					ReceiptPath:   f.Receipt,
					ReceiptSHA256: f.ReceiptSHA,
					Directory:     f.Work,
					Event:         []byte(fmt.Sprintf(`{"hook_event_name":"UserPromptSubmit","cwd":%q}`, f.Work)),
				}
				res, err := runConsumerChild(t, f.Binary, in)
				if enabled {
					if err == nil || !strings.Contains(err.Error(), "inbox recall binding changed") {
						t.Fatalf("expected changed binding error, got res=%+v err=%v", res, err)
					}
					return
				}
				if err != nil || res.Disposition != "disabled" {
					t.Fatalf("expected disabled disposition, got res=%+v err=%v", res, err)
				}
			})
		}
	}
}

func TestConsumerRefusalsAndAdmissionExclusions(t *testing.T) {
	for _, which := range []string{"checked", "malformed-event", "receipt-tamper", "binding-tamper", "config-hash", "profile", "legacy", "excluded-binding-unread", "fifo-data"} {
		t.Run(which, func(t *testing.T) {
			f := newConsumerFixture(t, true)
			event := []byte(fmt.Sprintf(`{"hook_event_name":"UserPromptSubmit","cwd":%q}`, f.Work))
			var env []string
			wantErr := ""
			wantDisposition := "checked"
			switch which {
			case "fifo-data":
				_ = os.Remove(f.Manifest)
				if err := syscall.Mkfifo(f.Manifest, 0o600); err != nil {
					t.Fatal(err)
				}
				wantErr = "binding data is not owner-controlled"
			case "malformed-event":
				event = []byte("[")
				wantErr = "JSONDecodeError:"
			case "receipt-tamper":
				consumerWrite(t, f.Receipt, []byte("{}"))
				wantErr = "compatibility receipt changed"
			case "binding-tamper":
				consumerWrite(t, f.Manifest, []byte("{}"))
				wantErr = "binding field must be a string"
			case "config-hash":
				f.Memory["opaque"] = true
				consumerWrite(t, f.Config, consumerJSON(t, f.Memory))
				wantErr = "inbox recall binding changed"
			case "profile":
				f.Coordination["native_delivery"] = false
				f.write(t)
				wantErr = "incompatible inbox recall profile binding"
			case "legacy":
				var m map[string]any
				raw, _ := os.ReadFile(f.Manifest)
				_ = json.Unmarshal(raw, &m)
				m["schema"] = "cairn.inbox-recall-binding/2"
				consumerWrite(t, f.Manifest, consumerJSON(t, m))
				wantErr = "retained pinned Python"
			case "excluded-binding-unread":
				env = append(env, "CAIRN_LIFECYCLE_DISABLED=1")
				consumerWrite(t, f.Manifest, []byte("not json"))
				wantDisposition = "excluded"
			}
			res, err := runConsumerChild(t, f.Binary, Invocation{
				EntryPoint:    "memory",
				ConfigPath:    f.Config,
				ReceiptPath:   f.Receipt,
				ReceiptSHA256: f.ReceiptSHA,
				Directory:     f.Work,
				Environment:   env,
				Event:         event,
			})
			if wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), wantErr) {
					t.Fatalf("want error containing %q, got res=%+v err=%v", wantErr, res, err)
				}
				return
			}
			if err != nil || res.Disposition != wantDisposition {
				t.Fatalf("want disposition %q, got res=%+v err=%v", wantDisposition, res, err)
			}
		})
	}
}
