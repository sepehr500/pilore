package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadExpandsTilde(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("HOME", "/home/u")
	os.MkdirAll(filepath.Join(dir, "pilore"), 0o755)
	os.WriteFile(filepath.Join(dir, "pilore", "config.toml"), []byte("data_dir = \"~/x/pilore\"\nsessions_dir = \"~\"\n[backup]\ndestination = \"~/backups\"\n"), 0o644)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.DataDir != "/home/u/x/pilore" || c.SessionsDir != "/home/u" || c.Backup.Destination != "/home/u/backups" {
		t.Fatalf("~ not expanded: %+v %+v", c, c.Backup)
	}
	if c.Weights.Star != 4 {
		t.Fatalf("default star weight = %v, want 4", c.Weights.Star)
	}
}

func TestOpenerPicksSourceByPath(t *testing.T) {
	c := &Config{PiBin: "pi", Sources: []Source{
		{Dir: "/a/pi/sessions", Bin: "pi", Args: []string{"--session"}},
		{Dir: "/a/omp/sessions", Bin: "omp", Args: []string{"--resume"}},
	}}
	if bin, args := c.Opener("/a/omp/sessions/-tmp/x.jsonl"); bin != "omp" || args[0] != "--resume" || args[1] != "/a/omp/sessions/-tmp/x.jsonl" {
		t.Fatalf("omp: %s %v", bin, args)
	}
	if bin, args := c.Opener("/a/pi/sessions/--x--/y.jsonl"); bin != "pi" || args[0] != "--session" {
		t.Fatalf("pi: %s %v", bin, args)
	}
	if bin, _ := c.Opener("/elsewhere/z.jsonl"); bin != "pi" {
		t.Fatalf("fallback: %s", bin)
	}
}
