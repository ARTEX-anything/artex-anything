package db

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
)

// openTestDB opens a fresh app DB at a unique path under t.TempDir().
func openTestDB(t *testing.T) *DB {
	t.Helper()
	d, err := Open(context.Background(), filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

func TestWorkersDefaultAndPersistence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.db")

	d, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if got := d.Workers(); got != DefaultWorkers {
		t.Fatalf("fresh DB Workers() = %d, want %d", got, DefaultWorkers)
	}
	if err := d.SetWorkers(5); err != nil {
		t.Fatalf("SetWorkers(5): %v", err)
	}
	if got := d.Workers(); got != 5 {
		t.Fatalf("same handle Workers() = %d, want 5", got)
	}
	// Reopen with a NEW handle on the SAME file: the setting must persist.
	if err := d.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	d2, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer d2.Close()
	if got := d2.Workers(); got != 5 {
		t.Fatalf("reopened Workers() = %d, want 5", got)
	}
}

func TestSetWorkersRejectsNonPositive(t *testing.T) {
	d := openTestDB(t)
	if err := d.SetWorkers(4); err != nil {
		t.Fatalf("SetWorkers(4): %v", err)
	}
	for _, n := range []int{0, -1} {
		if err := d.SetWorkers(n); err == nil {
			t.Errorf("SetWorkers(%d): want error, got nil", n)
		}
	}
	if got := d.Workers(); got != 4 {
		t.Errorf("Workers() after rejected sets = %d, want 4 (value unchanged)", got)
	}
}

func TestGetSettingMissingKey(t *testing.T) {
	d := openTestDB(t)
	v, ok, err := d.GetSetting("no_such_key")
	if err != nil {
		t.Fatalf("GetSetting missing key: %v", err)
	}
	if ok {
		t.Errorf("GetSetting missing key: ok=true, want false")
	}
	if v != "" {
		t.Errorf("GetSetting missing key: value=%q, want empty", v)
	}
}

func TestSetSettingRoundTrip(t *testing.T) {
	d := openTestDB(t)
	if err := d.SetSetting("some_key", "some value"); err != nil {
		t.Fatalf("SetSetting: %v", err)
	}
	v, ok, err := d.GetSetting("some_key")
	if err != nil || !ok {
		t.Fatalf("GetSetting: ok=%v err=%v, want ok=true err=nil", ok, err)
	}
	if v != "some value" {
		t.Errorf("GetSetting = %q, want %q", v, "some value")
	}
	// Upsert overwrites.
	if err := d.SetSetting("some_key", "other"); err != nil {
		t.Fatalf("SetSetting overwrite: %v", err)
	}
	if v, _, _ := d.GetSetting("some_key"); v != "other" {
		t.Errorf("after overwrite GetSetting = %q, want %q", v, "other")
	}
}

func TestConcurrentSetSettingRaceSafe(t *testing.T) {
	d := openTestDB(t)
	const goroutines = 16
	const iters = 25
	var wg sync.WaitGroup
	errs := make(chan error, goroutines*iters)
	for g := 0; g < goroutines; g++ {
		key := "race.key." + string(rune('a'+g%26)) + string(rune('0'+g/26))
		wg.Add(1)
		go func(k string) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				if err := d.SetSetting(k, "v"); err != nil {
					errs <- err
				}
				if _, _, err := d.GetSetting(k); err != nil {
					errs <- err
				}
			}
		}(key)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent access: %v", err)
	}
}

func TestReopenSettings(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.db")
	d, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := d.SetSetting("persist.me", "yes"); err != nil {
		t.Fatalf("SetSetting: %v", err)
	}
	if err := d.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	d2, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer d2.Close()
	v, ok, err := d2.GetSetting("persist.me")
	if err != nil || !ok || v != "yes" {
		t.Fatalf("after reopen GetSetting = (%q,%v,%v), want (yes,true,nil)", v, ok, err)
	}
}
