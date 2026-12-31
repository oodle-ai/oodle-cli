package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLockExcludesOthersUntilUnlock(t *testing.T) {
	// The folder does not exist yet, as before the first login.
	t.Setenv("OODLE_CONFIG", filepath.Join(t.TempDir(), "new", "config.yaml"))

	unlock, err := Lock(context.Background())
	if err != nil {
		t.Fatalf("Lock: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := Lock(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second Lock = %v, want a deadline error", err)
	}

	unlock()
	again, err := Lock(context.Background())
	if err != nil {
		t.Fatalf("Lock after unlock: %v", err)
	}
	again()
}

func TestSaveReplacesFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	t.Setenv("OODLE_CONFIG", path)
	for _, instance := range []string{"a-long-instance-name", "short"} {
		if err := (&Config{Instance: instance}).Save(); err != nil {
			t.Fatalf("Save: %v", err)
		}
		cfg, err := LoadFile()
		if err != nil || cfg.Instance != instance {
			t.Fatalf("LoadFile = %+v, %v; want instance %q", cfg, err, instance)
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Errorf("mode = %v, want no access for others", info.Mode().Perm())
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("files in the config folder = %v, want only the config", entries)
	}
}

func TestSaveKeepsSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "dotfiles.yaml")
	link := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(target, []byte("instance: old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	t.Setenv("OODLE_CONFIG", link)

	if err := (&Config{Instance: "new"}).Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	info, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Error("Save replaced the link with a file")
	}
	if cfg, err := LoadFile(); err != nil || cfg.Instance != "new" {
		t.Errorf("LoadFile = %+v, %v; want instance new", cfg, err)
	}
}

func TestRefreshRefusedMatchesOnlyThatToken(t *testing.T) {
	cfg := &Config{OAuthRefreshToken: "old"}
	if cfg.RefreshRefused("old") {
		t.Error("refused before the server refused it")
	}
	cfg.MarkRefreshRefused()
	if !cfg.RefreshRefused("old") {
		t.Error("the refused token is not recognised")
	}
	if cfg.RefreshRefused("new-login") || cfg.RefreshRefused("") {
		t.Error("another token counts as refused")
	}
	if (*Config)(nil).RefreshRefused("old") {
		t.Error("no config counts as refused")
	}
}
