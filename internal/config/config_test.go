package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadExpandsTilde(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	setHome(t, filepath.Join(dir, "u"))
	os.MkdirAll(filepath.Join(dir, "pilore"), 0o755)
	os.WriteFile(filepath.Join(dir, "pilore", "config.toml"), []byte("data_dir = \"~/x/pilore\"\nsessions_dir = \"~\"\n[backup]\ndestination = \"~/backups\"\n"), 0o644)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	u := filepath.Join(dir, "u")
	if c.DataDir != filepath.Join(u, "x", "pilore") || c.SessionsDir != u || c.Backup.Destination != filepath.Join(u, "backups") {
		t.Fatalf("~ not expanded: %+v %+v", c, c.Backup)
	}
	if c.Weights.Star != 4 {
		t.Fatalf("default star weight = %v, want 4", c.Weights.Star)
	}
}

func TestOpenerPicksSourceByPath(t *testing.T) {
	c := &Config{PiBin: "pi", Sources: []Source{
		{Dir: filepath.FromSlash("/a/pi/sessions"), Bin: "pi", Args: []string{"--session"}},
		{Dir: filepath.FromSlash("/a/omp/sessions"), Bin: "omp", Args: []string{"--resume"}},
	}}
	if bin, args := c.Opener("/a/omp/sessions/-tmp/x.jsonl"); bin != "omp" || args[0] != "--resume" || args[1] != "/a/omp/sessions/-tmp/x.jsonl" {
		t.Fatalf("omp: %s %v", bin, args)
	}
	if bin, args := c.Opener("/a/pi/sessions/--x--/y.jsonl"); bin != "pi" || args[0] != "--session" {
		t.Fatalf("pi: %s %v", bin, args)
	}
	if bin, _ := c.Opener("/a/omp/sessions-old/z.jsonl"); bin != "pi" {
		t.Fatalf("sibling dir must not match: %s", bin)
	}
	if bin, _ := c.Opener("/elsewhere/z.jsonl"); bin != "pi" {
		t.Fatalf("fallback: %s", bin)
	}
}

// setHome points os.UserHomeDir at dir on every platform.
func setHome(t *testing.T, dir string) {
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
}
