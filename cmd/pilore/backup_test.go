package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"filippo.io/age"

	"github.com/sepehr500/pilore/internal/config"
)

func TestBackupRestoreDefaultsToSessionsDirectory(t *testing.T) {
	cfg := &config.Config{SessionsDir: t.TempDir(), Backup: config.BackupConfig{Destination: t.TempDir()}}
	name := filepath.Join(cfg.SessionsDir, "session.jsonl")
	if err := os.WriteFile(name, []byte("session content\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := cmdBackup(cfg, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(name); err != nil {
		t.Fatal(err)
	}
	if err := cmdBackup(cfg, []string{"restore"}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(name)
	if err != nil || string(b) != "session content\n" {
		t.Fatalf("restore default: %q %v", b, err)
	}
}

func TestParseBackupArgsInterspersed(t *testing.T) {
	t.Parallel()
	got, err := parseBackupArgs([]string{
		"--dest", "/tmp/backups",
		"restore",
		"manifests/one.json",
		"--overwrite=false",
		"--to=/tmp/restored",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.command != "restore" {
		t.Fatalf("command = %q, want restore", got.command)
	}
	if len(got.position) != 1 || got.position[0] != "manifests/one.json" {
		t.Fatalf("position = %#v", got.position)
	}
	if !got.destSet || got.dest != "/tmp/backups" {
		t.Fatalf("destination = %q (set %v)", got.dest, got.destSet)
	}
	if got.target != "/tmp/restored" {
		t.Fatalf("target = %q", got.target)
	}
	if got.overwrite {
		t.Fatal("overwrite = true, want false")
	}

	got, err = parseBackupArgs([]string{"verify", "--dest=/tmp/backups", "manifests/two.json"})
	if err != nil {
		t.Fatal(err)
	}
	if got.command != "verify" || len(got.position) != 1 || got.position[0] != "manifests/two.json" {
		t.Fatalf("parsed verify args = %#v", got)
	}
}

func TestParseBackupArgsRejectsUnsafeOrMisplacedFlags(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"status", "--overwrite"},
		{"prune", "--to", "/tmp/out"},
		{"verify", "one", "two"},
		{"--unknown"},
	} {
		if _, err := parseBackupArgs(args); err == nil {
			t.Errorf("parseBackupArgs(%q) unexpectedly succeeded", args)
		}
	}
}

func TestGenerateBackupIdentityExclusiveAndPrivate(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "nested", "backup.agekey")
	identity, err := generateBackupIdentity(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 && runtime.GOOS != "windows" {
		// Windows has no POSIX mode bits; os.OpenFile's perm is advisory there.
		t.Fatalf("identity permissions = %04o, want 0600", got)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	identities, err := age.ParseIdentities(file)
	_ = file.Close()
	if err != nil {
		t.Fatalf("generated identity is not parseable: %v", err)
	}
	if len(identities) != 1 {
		t.Fatalf("parsed %d identities, want 1", len(identities))
	}
	if got, want := identity.Recipient().String(), identities[0].(*age.X25519Identity).Recipient().String(); got != want {
		t.Fatalf("recipient = %q, parsed recipient = %q", got, want)
	}

	if _, err := generateBackupIdentity(context.Background(), path); !errors.Is(err, os.ErrExist) {
		t.Fatalf("second keygen error = %v, want os.ErrExist", err)
	}
}

func TestGenerateBackupIdentityHonorsCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	path := filepath.Join(t.TempDir(), "backup.agekey")
	if _, err := generateBackupIdentity(ctx, path); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("identity file exists after canceled keygen: %v", err)
	}
}

func TestReadBackupIdentitiesMissingIsAllowed(t *testing.T) {
	t.Parallel()
	identities, err := readBackupIdentities(context.Background(), filepath.Join(t.TempDir(), "missing.agekey"))
	if err != nil {
		t.Fatal(err)
	}
	if identities != nil {
		t.Fatalf("identities = %#v, want nil", identities)
	}
}

func TestBackupIdentitiesAreOnlyReadWhenNeeded(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "invalid.agekey")
	if err := os.WriteFile(path, []byte("not an age identity\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"run", "status", "list", "prune"} {
		identities, err := backupIdentitiesForCommand(context.Background(), command, path)
		if err != nil {
			t.Errorf("%s read unrelated identity: %v", command, err)
		}
		if identities != nil {
			t.Errorf("%s identities = %#v, want nil", command, identities)
		}
	}
	for _, command := range []string{"verify", "restore"} {
		if _, err := backupIdentitiesForCommand(context.Background(), command, path); err == nil {
			t.Errorf("%s accepted malformed identity", command)
		}
	}
}

func TestReadBackupIdentitiesHonorsCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := readBackupIdentities(ctx, filepath.Join(t.TempDir(), "identity")); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
}

func TestExpandBackupPath(t *testing.T) {
	t.Parallel()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	for input, want := range map[string]string{
		"~":                home,
		"~/restore/output": filepath.Join(home, "restore", "output"),
		"relative/path":    "relative/path",
		"~other/path":      "~other/path",
	} {
		got, err := expandBackupPath(input)
		if err != nil {
			t.Errorf("expandBackupPath(%q): %v", input, err)
			continue
		}
		if got != want {
			t.Errorf("expandBackupPath(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestParseBackupRecipientsUsesPublicKeysOnly(t *testing.T) {
	t.Parallel()
	identity, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	recipients, err := parseBackupRecipients([]string{"  " + identity.Recipient().String() + "  "})
	if err != nil {
		t.Fatal(err)
	}
	if len(recipients) != 1 {
		t.Fatalf("recipients = %d, want 1", len(recipients))
	}
	if _, err := parseBackupRecipients([]string{identity.String()}); err == nil {
		t.Fatal("private identity unexpectedly accepted as a recipient")
	}
}
