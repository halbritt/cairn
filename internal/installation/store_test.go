package installation

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func privateTestDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestStoreCRUDRollbackAndConcurrency(t *testing.T) {
	dir := filepath.Join(privateTestDir(t), "installations")
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load("codex-3f9a2c"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing record should return ErrNotExist, got %v", err)
	}
	if list, err := store.List(); err != nil || len(list) != 0 {
		t.Fatalf("empty store List: %v %v", list, err)
	}

	rec := testRecordFixture()
	rec.State = StatePending
	if err := store.Create(rec); err != nil {
		t.Fatal(err)
	}
	if err := store.Create(rec); !errors.Is(err, os.ErrExist) {
		t.Fatalf("duplicate Create must fail with ErrExist, got %v", err)
	}

	info, err := os.Stat(filepath.Join(dir, rec.ID+".json"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("record mode must be 0600, got %v %v", info.Mode().Perm(), err)
	}
	dirInfo, err := os.Stat(dir)
	if err != nil || dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("store dir mode must be 0700, got %v %v", dirInfo.Mode().Perm(), err)
	}

	loaded, err := store.Load(rec.ID)
	if err != nil || loaded.State != StatePending || loaded.IsActive() {
		t.Fatalf("loaded pending record: %+v %v", loaded, err)
	}

	updated, err := store.Update(rec.ID, func(r *Record) error {
		r.State = StateActive
		return nil
	})
	if err != nil || !updated.IsActive() {
		t.Fatalf("Update active: %+v %v", updated, err)
	}

	found, ok, err := store.FindByHome(HarnessCodex, rec.Home)
	if err != nil || !ok || found.ID != rec.ID {
		t.Fatalf("FindByHome: ok=%v err=%v found=%+v", ok, err, found)
	}
	if _, ok, err := store.FindByHome(HarnessClaude, rec.Home); err != nil || ok {
		t.Fatalf("FindByHome wrong harness should not match: ok=%v err=%v", ok, err)
	}

	if _, err := store.RollbackGeneration(rec.ID); err == nil {
		t.Fatal("RollbackGeneration without previous must fail")
	}

	prevGen := *rec.Generation
	nextGen := prevGen
	nextGen.Receipt.SHA256 = strings.Repeat("9", 64)
	if _, err := store.Update(rec.ID, func(r *Record) error {
		p := prevGen
		r.Previous = &p
		r.Generation = &nextGen
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	rolled, err := store.RollbackGeneration(rec.ID)
	if err != nil || rolled.Previous != nil || rolled.Generation.Receipt.SHA256 != prevGen.Receipt.SHA256 {
		t.Fatalf("RollbackGeneration mismatch: %+v %v", rolled, err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := store.Update(rec.ID, func(r *Record) error {
				r.Roles.Capture = !r.Roles.Capture
				return nil
			}); err != nil {
				t.Errorf("concurrent Update failed: %v", err)
			}
		}()
	}
	wg.Wait()

	if err := store.Delete(rec.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(rec.ID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deleted record should return ErrNotExist, got %v", err)
	}
}

func TestStoreUpdateRefusesAccessCollectionAndDestinationWidening(t *testing.T) {
	dir := filepath.Join(privateTestDir(t), "installations")
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	rec := testRecordFixture()
	rec.Access = AccessMemory
	rec.Roles.Inbox = false
	if err := store.Create(rec); err != nil {
		t.Fatal(err)
	}

	if _, err := store.Update(rec.ID, func(r *Record) error {
		r.Access = AccessMessaging
		r.Roles.Inbox = true
		return nil
	}); err == nil {
		t.Fatal("Update must refuse widening access from memory to messaging")
	}
	if _, err := store.Update(rec.ID, func(r *Record) error {
		r.Connection.Collection = "other"
		return nil
	}); err == nil {
		t.Fatal("Update must refuse changing collection")
	}
	if _, err := store.Update(rec.ID, func(r *Record) error {
		r.Connection.Destination = "local"
		return nil
	}); err == nil {
		t.Fatal("Update must refuse changing destination")
	}

	// Narrowing memory -> read-only is allowed when roles are cleared.
	narrowed, err := store.Update(rec.ID, func(r *Record) error {
		r.Access = AccessReadOnly
		r.Roles = Roles{}
		return nil
	})
	if err != nil || narrowed.Access != AccessReadOnly {
		t.Fatalf("narrowing update failed: %+v %v", narrowed, err)
	}
}

func TestStoreUpdateRefusesIdentityAndEndpointChanges(t *testing.T) {
	dir := filepath.Join(privateTestDir(t), "installations")
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	rec := testRecordFixture()
	if err := store.Create(rec); err != nil {
		t.Fatal(err)
	}

	for name, mutate := range map[string]func(*Record){
		"id":         func(r *Record) { r.ID = "codex-000000" },
		"harness":    func(r *Record) { r.Harness = HarnessClaude },
		"home":       func(r *Record) { r.Home = "/srv/homes/other" },
		"socket":     func(r *Record) { r.Connection.Socket = "/srv/other/api.sock" },
		"token_file": func(r *Record) { r.Connection.TokenFile = "/srv/other/messaging.token" },
	} {
		if _, err := store.Update(rec.ID, func(r *Record) error {
			mutate(r)
			return nil
		}); err == nil {
			t.Fatalf("Update must refuse changing %s", name)
		}
	}
}

func TestStoreRefusesUnsafePermissionsSymlinksAndMismatch(t *testing.T) {
	base := privateTestDir(t)
	dir := filepath.Join(base, "installations")
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	rec := testRecordFixture()
	if err := store.Create(rec); err != nil {
		t.Fatal(err)
	}
	path, err := store.Path(rec.ID)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(rec.ID); err == nil {
		t.Fatal("0644 record must be refused")
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(rec.ID); err == nil {
		t.Fatal("0755 store dir must be refused")
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	otherPath := filepath.Join(dir, "codex-000000.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(otherPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load("codex-000000"); err == nil {
		t.Fatal("mismatched file ID must be refused")
	}
	if _, err := store.List(); err == nil {
		t.Fatal("List must refuse mismatched file ID")
	}
	_ = os.Remove(otherPath)

	symTarget := filepath.Join(base, "target.json")
	if err := os.WriteFile(symTarget, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(path)
	if err := os.Symlink(symTarget, path); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(rec.ID); err == nil {
		t.Fatal("symlink record must be refused")
	}

	symDir := filepath.Join(base, "sym-installations")
	if err := os.Symlink(dir, symDir); err != nil {
		t.Fatal(err)
	}
	symStore, err := NewStore(symDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := symStore.List(); err == nil {
		t.Fatal("symlink store directory must be refused")
	}
}

func TestDefaultStoreUsesCairnHomeOrDefaultShareDir(t *testing.T) {
	fakeHome := privateTestDir(t)
	defaultDir := filepath.Join(fakeHome, ".local", "share", "cairn")
	t.Setenv("HOME", fakeHome)
	t.Setenv("CAIRN_HOME", "")

	unsetCfg, err := DefaultConfigDir()
	if err != nil || unsetCfg != defaultDir {
		t.Fatalf("DefaultConfigDir with unset CAIRN_HOME: got=%q want=%q err=%v", unsetCfg, defaultDir, err)
	}
	unsetStore, err := DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	rec := testRecordFixture()
	if err := unsetStore.Create(rec); err != nil {
		t.Fatal(err)
	}

	t.Setenv("CAIRN_HOME", defaultDir)
	explicitCfg, err := DefaultConfigDir()
	if err != nil || explicitCfg != unsetCfg {
		t.Fatalf("explicit default CAIRN_HOME differed from unset: got=%q want=%q err=%v", explicitCfg, unsetCfg, err)
	}
	explicitStore, err := DefaultStore()
	if err != nil || explicitStore.Dir != unsetStore.Dir {
		t.Fatalf("explicit default store differed from unset: got=%v want=%q err=%v", explicitStore, unsetStore.Dir, err)
	}
	if _, err := explicitStore.Load(rec.ID); err != nil {
		t.Fatalf("explicit default CAIRN_HOME could not load record written with CAIRN_HOME unset: %v", err)
	}

	secondHome := privateTestDir(t)
	t.Setenv("CAIRN_HOME", secondHome)
	s2, err := DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	if s2.Dir == unsetStore.Dir {
		t.Fatalf("second CAIRN_HOME must not share store dir %q", s2.Dir)
	}
	if list, err := s2.List(); err != nil || len(list) != 0 {
		t.Fatalf("second CAIRN_HOME shared records with first: list=%+v err=%v", list, err)
	}
	if _, err := s2.Load(rec.ID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("second CAIRN_HOME loaded first's record: %v", err)
	}
}
