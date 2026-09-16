// Package config resolves pilore's paths and tunables.
//
// Precedence: flags > environment > config file > defaults.
// Config file: $XDG_CONFIG_HOME/pilore/config.toml (default ~/.config/pilore/).
// Data (index): $XDG_DATA_HOME/pilore/ (default ~/.local/share/pilore/).
package config

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/sepehr500/pilore/internal/score"
)

// Config is the fully-resolved configuration.
type Config struct {
	// SessionsDir is the root pi writes sessions under. Shorthand for the
	// first entry of Sources.
	SessionsDir string `toml:"sessions_dir"`
	// PiBin is the pi executable used to open a session.
	PiBin string `toml:"pi_bin"`
	// Sources lists every session tree to index; pi and oh-my-pi can be
	// browsed together. When empty, pi's default tree (and oh-my-pi's, if
	// present on disk) are used.
	Sources []Source `toml:"sources"`
	// DataDir holds the index and the user sidecar DB.
	DataDir string `toml:"data_dir"`

	// Animations enables the short UI transitions (default true).
	Animations *bool `toml:"animations"`

	Weights WeightsConfig `toml:"weights"`
	Backup  BackupConfig  `toml:"backup"`
}

// Animate reports whether UI animations are enabled.
func (c *Config) Animate() bool {
	return c.Animations == nil || *c.Animations
}

// Source is one session tree plus the command that resumes a file from it.
type Source struct {
	// Dir is the sessions root, walked recursively for *.jsonl.
	Dir string `toml:"dir"`
	// Bin is the executable that opens a session file; Args are placed
	// before the file path. Default: pi --session <file>.
	Bin  string   `toml:"bin"`
	Args []string `toml:"args"`
	// Label is shown in the UI when more than one source is configured.
	Label string `toml:"label"`
}

// Opener returns the command and arguments (file last) to resume a session
// file, choosing the source whose Dir contains it.
func (c *Config) Opener(file string) (string, []string) {
	for _, s := range c.Sources {
		if under(s.Dir, file) {
			return s.Bin, append(append([]string{}, s.Args...), file)
		}
	}
	return c.PiBin, []string{"--session", file}
}

// under reports whether file lives inside dir. Both are cleaned first so the
// comparison is separator-agnostic; on Windows the paths may arrive with
// either slash.
func under(dir, file string) bool {
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(file))
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// SourceLabel names the source that owns a session file ("" if none).
func (c *Config) SourceLabel(file string) string {
	for _, s := range c.Sources {
		if under(s.Dir, file) {
			return s.Label
		}
	}
	return ""
}

// SourceDirs returns every sessions root to index.
func (c *Config) SourceDirs() []string {
	out := make([]string, 0, len(c.Sources))
	for _, s := range c.Sources {
		out = append(out, s.Dir)
	}
	return out
}

// WeightsConfig mirrors score.Weights in TOML-friendly form.
type WeightsConfig struct {
	Visits       float64 `toml:"visits"`
	Turns        float64 `toml:"turns"`
	Compactions  float64 `toml:"compactions"`
	Span         float64 `toml:"span"`
	Star         float64 `toml:"star"`
	RecencyDays  float64 `toml:"recency_days"`
	RecencyFloor float64 `toml:"recency_floor"`
	VisitGapMin  int     `toml:"visit_gap_minutes"`
	OneShotTurns int     `toml:"one_shot_turns"`
}

// BackupConfig configures the default backup profile.
type BackupConfig struct {
	// Destination: a directory path, or an s3://bucket/prefix URL.
	Destination string `toml:"destination"`
	// AgeRecipients enables age encryption when non-empty.
	AgeRecipients []string `toml:"age_recipients"`
	// AgeIdentity is the identity file used to decrypt on restore.
	AgeIdentity string `toml:"age_identity"`
	KeepDaily   int    `toml:"keep_daily"`
	KeepMonthly int    `toml:"keep_monthly"`
}

// Load reads the config file if present and fills defaults.
func Load() (*Config, error) {
	cfg := defaults()
	path := Path()
	if b, err := os.ReadFile(path); err == nil {
		if err := toml.Unmarshal(b, cfg); err != nil {
			return nil, err
		}
	}
	cfg.fillDefaults()
	return cfg, nil
}

// Path returns the config file location.
func Path() string {
	return filepath.Join(configHome(), "pilore", "config.toml")
}

func defaults() *Config {
	w := score.Default
	return &Config{
		Weights: WeightsConfig{
			Visits: w.VisitsW, Turns: w.TurnsW, Compactions: w.CompactionsW, Span: w.SpanW, Star: w.StarW,
			RecencyDays: w.RecencyDays, RecencyFloor: w.RecencyFloor,
			VisitGapMin: int(w.VisitGap.Minutes()), OneShotTurns: w.OneShotTurns,
		},
		Backup: BackupConfig{KeepDaily: 30, KeepMonthly: 12},
	}
}

// expandHome replaces a leading ~ with the home directory.
func expandHome(p string) string {
	if p == "~" {
		return home()
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home(), p[2:])
	}
	return p
}

func (c *Config) fillDefaults() {
	c.SessionsDir = expandHome(c.SessionsDir)
	c.DataDir = expandHome(c.DataDir)
	c.PiBin = expandHome(c.PiBin)
	c.Backup.AgeIdentity = expandHome(c.Backup.AgeIdentity)
	c.Backup.Destination = expandHome(c.Backup.Destination)
	for i := range c.Sources {
		c.Sources[i].Dir = expandHome(c.Sources[i].Dir)
		c.Sources[i].Bin = expandHome(c.Sources[i].Bin)
	}
	if c.SessionsDir == "" {
		agent := os.Getenv("PI_CODING_AGENT_DIR")
		if agent == "" {
			agent = filepath.Join(home(), ".pi", "agent")
		}
		c.SessionsDir = filepath.Join(agent, "sessions")
	}
	if c.PiBin == "" {
		c.PiBin = "pi"
	}
	if c.DataDir == "" {
		c.DataDir = filepath.Join(dataHome(), "pilore")
	}
	if c.Backup.AgeIdentity == "" {
		c.Backup.AgeIdentity = filepath.Join(configHome(), "pilore", "backup.agekey")
	}
	if len(c.Sources) == 0 {
		c.Sources = []Source{{Dir: c.SessionsDir, Bin: c.PiBin, Args: []string{"--session"}, Label: "pi"}}
		// oh-my-pi is a pi fork with the same on-disk format; include it when present.
		omp := ompSessionsDir()
		if omp != c.SessionsDir {
			if _, err := os.Stat(omp); err == nil {
				c.Sources = append(c.Sources, Source{Dir: omp, Bin: "omp", Args: []string{"--resume"}, Label: "omp"})
			}
		}
	}
	for i := range c.Sources {
		s := &c.Sources[i]
		if s.Bin == "" {
			s.Bin = c.PiBin
		}
		if s.Args == nil {
			s.Args = []string{"--session"}
		}
		if s.Label == "" {
			s.Label = filepath.Base(s.Bin)
		}
	}
	c.SessionsDir = c.Sources[0].Dir
}

func ompSessionsDir() string {
	if d := os.Getenv("OMP_AGENT_DIR"); d != "" {
		return filepath.Join(d, "sessions")
	}
	return filepath.Join(home(), ".omp", "agent", "sessions")
}

// IndexPath is the SQLite index location.
func (c *Config) IndexPath() string { return filepath.Join(c.DataDir, "index.db") }

// StorePath is the user sidecar DB location (stars, tags, notes).
func (c *Config) StorePath() string { return filepath.Join(c.DataDir, "user.db") }

// ScoreWeights converts the config into score.Weights.
func (c *Config) ScoreWeights() score.Weights {
	w := c.Weights
	return score.Weights{
		VisitsW: w.Visits, TurnsW: w.Turns, CompactionsW: w.Compactions, SpanW: w.Span, StarW: w.Star,
		RecencyDays: w.RecencyDays, RecencyFloor: w.RecencyFloor,
		VisitGap: time.Duration(w.VisitGapMin) * time.Minute, OneShotTurns: w.OneShotTurns,
	}
}

func home() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return h
}

func configHome() string {
	if v := os.Getenv("XDG_CONFIG_HOME"); v != "" {
		return v
	}
	return filepath.Join(home(), ".config")
}

func dataHome() string {
	if v := os.Getenv("XDG_DATA_HOME"); v != "" {
		return v
	}
	return filepath.Join(home(), ".local", "share")
}
