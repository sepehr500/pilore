package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"filippo.io/age"

	"github.com/sepehr500/pilore/internal/backup"
	"github.com/sepehr500/pilore/internal/config"
)

type backupArgs struct {
	command      string
	position     []string
	dest         string
	destSet      bool
	target       string
	targetSet    bool
	overwrite    bool
	overwriteSet bool
	help         bool
}

func cmdBackup(cfg *config.Config, args []string) error {
	parsed, err := parseBackupArgs(args)
	if err != nil {
		return err
	}
	if parsed.help {
		backupUsage()
		return nil
	}
	if parsed.command == "restore" {
		if !parsed.targetSet {
			parsed.target = cfg.SessionsDir
		}
		if parsed.target == "" {
			return fmt.Errorf("backup restore: target directory is empty")
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if parsed.command == "keygen" {
		identityPath, err := expandBackupPath(cfg.Backup.AgeIdentity)
		if err != nil {
			return fmt.Errorf("backup keygen: %w", err)
		}
		identity, err := generateBackupIdentity(ctx, identityPath)
		if err != nil {
			return fmt.Errorf("backup keygen: %w", err)
		}
		fmt.Println(identity.Recipient())
		return nil
	}

	destination := cfg.Backup.Destination
	if parsed.destSet {
		destination = parsed.dest
	}
	if destination == "" {
		return fmt.Errorf("backup: destination required (set backup.destination or use --dest)")
	}
	recipients, err := parseBackupRecipients(cfg.Backup.AgeRecipients)
	if err != nil {
		return err
	}
	identities, err := backupIdentitiesForCommand(ctx, parsed.command, cfg.Backup.AgeIdentity)
	if err != nil {
		return err
	}
	backend, err := backup.ParseDestinationContext(ctx, destination)
	if err != nil {
		return fmt.Errorf("backup destination %q: %w", destination, err)
	}
	opts := backup.Options{
		SessionsDir: cfg.SessionsDir,
		Backend:     backend,
		Recipients:  recipients,
		Identities:  identities,
		KeepDaily:   cfg.Backup.KeepDaily,
		KeepMonthly: cfg.Backup.KeepMonthly,
	}

	switch parsed.command {
	case "run":
		manifest, err := backup.Run(ctx, opts)
		if err != nil {
			return fmt.Errorf("backup run: %w", err)
		}
		fmt.Printf("backup complete: %d files, %s plaintext, %s encoded logical size\n", manifest.Totals.Files, formatBackupBytes(manifest.Totals.Bytes), formatBackupBytes(manifest.Totals.BlobBytes))
		if manifest.Key != "" {
			fmt.Println(manifest.Key)
		}
		return nil
	case "status":
		plan, err := backup.Status(ctx, opts)
		if err != nil {
			return fmt.Errorf("backup status: %w", err)
		}
		fmt.Printf("new %d · modified %d · unchanged %d · removed %d\n", len(plan.New), len(plan.Modified), len(plan.Unchanged), len(plan.Removed))
		fmt.Printf("up to %s upload · prune %d manifests\n", formatBackupBytes(plan.UploadBytes), len(plan.Prune))
		return nil
	case "list":
		manifests, err := backup.ListManifests(ctx, backend)
		if err != nil {
			return fmt.Errorf("backup list: %w", err)
		}
		if len(manifests) == 0 {
			fmt.Println("no backup manifests")
			return nil
		}
		for _, manifest := range manifests {
			fmt.Printf("%s  %6d files  %10s  %10s  %s\n",
				manifest.Created.UTC().Format("2006-01-02T15:04:05Z"), manifest.Totals.Files,
				formatBackupBytes(manifest.Totals.Bytes), formatBackupBytes(manifest.Totals.BlobBytes), manifest.Key)
		}
		return nil
	case "verify":
		key := ""
		if len(parsed.position) == 1 {
			key = parsed.position[0]
		}
		report, verifyErr := backup.Verify(ctx, opts, key, 0)
		fmt.Printf("checked %d file references; verified %d blobs, %s\n", report.Files, report.Sampled, formatBackupBytes(report.Bytes))
		for _, issue := range report.Issues {
			where := issue.Path
			if where == "" {
				where = issue.Key
			}
			fmt.Printf("issue: %s: %v\n", where, issue.Err)
		}
		if verifyErr != nil {
			return fmt.Errorf("backup verify: %w", verifyErr)
		}
		return nil
	case "restore":
		key := ""
		if len(parsed.position) == 1 {
			key = parsed.position[0]
		}
		target, err := expandBackupPath(parsed.target)
		if err != nil {
			return fmt.Errorf("backup restore target: %w", err)
		}
		report, err := backup.Restore(ctx, opts, key, target, parsed.overwrite)
		if err != nil {
			return fmt.Errorf("backup restore: %w", err)
		}
		fmt.Printf("restored %d files, skipped %d identical, %s\n", report.Written, report.SkippedIdentical, formatBackupBytes(report.Bytes))
		if len(report.Conflicts) > 0 {
			fmt.Printf("conflicts (%d):\n", len(report.Conflicts))
			for _, path := range report.Conflicts {
				fmt.Printf("  %s\n", path)
			}
		}
		return nil
	case "prune":
		report, err := backup.Prune(ctx, opts)
		if err != nil {
			return fmt.Errorf("backup prune: %w", err)
		}
		fmt.Printf("pruned %d manifests and %d blobs, reclaimed %s\n", len(report.Manifests), len(report.Blobs), formatBackupBytes(report.Bytes))
		return nil
	default:
		return fmt.Errorf("backup: unknown command %q", parsed.command)
	}
}

func parseBackupArgs(args []string) (backupArgs, error) {
	parsed := backupArgs{command: "run"}
	var positional []string
	options := true
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if options && arg == "--" {
			options = false
			continue
		}
		if options && (arg == "-h" || arg == "--help") {
			parsed.help = true
			continue
		}
		if options && (arg == "--dest" || arg == "--to") {
			if i+1 >= len(args) {
				return backupArgs{}, fmt.Errorf("backup: %s requires a value", arg)
			}
			i++
			if arg == "--dest" {
				parsed.dest, parsed.destSet = args[i], true
			} else {
				parsed.target, parsed.targetSet = args[i], true
			}
			continue
		}
		if options && strings.HasPrefix(arg, "--dest=") {
			parsed.dest, parsed.destSet = strings.TrimPrefix(arg, "--dest="), true
			continue
		}
		if options && strings.HasPrefix(arg, "--to=") {
			parsed.target, parsed.targetSet = strings.TrimPrefix(arg, "--to="), true
			continue
		}
		if options && arg == "--overwrite" {
			parsed.overwrite, parsed.overwriteSet = true, true
			continue
		}
		if options && strings.HasPrefix(arg, "--overwrite=") {
			value, err := strconv.ParseBool(strings.TrimPrefix(arg, "--overwrite="))
			if err != nil {
				return backupArgs{}, fmt.Errorf("backup: invalid --overwrite value: %w", err)
			}
			parsed.overwrite, parsed.overwriteSet = value, true
			continue
		}
		if options && strings.HasPrefix(arg, "-") {
			return backupArgs{}, fmt.Errorf("backup: unknown flag %q", arg)
		}
		positional = append(positional, arg)
	}

	if len(positional) > 0 {
		parsed.command = positional[0]
		parsed.position = positional[1:]
	}
	switch parsed.command {
	case "run", "status", "list", "prune", "keygen":
		if len(parsed.position) != 0 {
			return backupArgs{}, fmt.Errorf("backup %s: unexpected argument %q", parsed.command, parsed.position[0])
		}
	case "verify", "restore":
		if len(parsed.position) > 1 {
			return backupArgs{}, fmt.Errorf("backup %s: expected at most one manifest key", parsed.command)
		}
	default:
		return backupArgs{}, fmt.Errorf("backup: unknown command %q", parsed.command)
	}
	if parsed.command != "restore" && (parsed.targetSet || parsed.overwriteSet) {
		return backupArgs{}, fmt.Errorf("backup %s: --to and --overwrite are only valid for restore", parsed.command)
	}
	return parsed, nil
}

func parseBackupRecipients(values []string) ([]age.Recipient, error) {
	recipients := make([]age.Recipient, 0, len(values))
	for _, value := range values {
		recipient, err := age.ParseX25519Recipient(strings.TrimSpace(value))
		if err != nil {
			return nil, fmt.Errorf("backup age recipient %q: %w", value, err)
		}
		recipients = append(recipients, recipient)
	}
	return recipients, nil
}

func backupIdentitiesForCommand(ctx context.Context, command, path string) ([]age.Identity, error) {
	if command != "verify" && command != "restore" {
		return nil, nil
	}
	expanded, err := expandBackupPath(path)
	if err != nil {
		return nil, fmt.Errorf("backup age identity: %w", err)
	}
	return readBackupIdentities(ctx, expanded)
}

func readBackupIdentities(ctx context.Context, path string) ([]age.Identity, error) {
	if path == "" {
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("backup age identity %q: %w", path, err)
	}
	defer file.Close()
	identities, err := age.ParseIdentities(backupContextReader{ctx: ctx, reader: file})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, fmt.Errorf("backup age identity %q: %w", path, err)
	}
	return identities, ctx.Err()
}

type backupContextReader struct {
	ctx    context.Context
	reader *os.File
}

func (r backupContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

func expandBackupPath(path string) (string, error) {
	if path != "~" && !strings.HasPrefix(path, "~/") {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	if path == "~" {
		return home, nil
	}
	return filepath.Join(home, strings.TrimPrefix(path, "~/")), nil
}

func generateBackupIdentity(ctx context.Context, path string) (*age.X25519Identity, error) {
	if path == "" {
		return nil, fmt.Errorf("identity path is empty")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	identity, err := age.GenerateX25519Identity()
	if err != nil {
		return nil, fmt.Errorf("generate identity: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create identity directory: %w", err)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create identity %q: %w", path, err)
	}
	complete := false
	defer func() {
		if !complete {
			_ = os.Remove(path)
		}
	}()
	if _, err := fmt.Fprintln(file, identity); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("write identity: %w", err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("sync identity: %w", err)
	}
	if err := file.Close(); err != nil {
		return nil, fmt.Errorf("close identity: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	complete = true
	return identity, nil
}

func formatBackupBytes(bytes int64) string {
	const unit = int64(1024)
	if bytes < unit {
		return fmt.Sprintf("%d B", bytes)
	}
	divisor := unit
	exponent := 0
	for n := bytes / unit; n >= unit && exponent < 5; n /= unit {
		divisor *= unit
		exponent++
	}
	return fmt.Sprintf("%.1f %ciB", float64(bytes)/float64(divisor), "KMGTPE"[exponent])
}

func backupUsage() {
	fmt.Print(`usage:
  pilore backup [--dest path|s3://…]
  pilore backup status [--dest path|s3://…]
  pilore backup list [--dest path|s3://…]
  pilore backup verify [key] [--dest path|s3://…]
  pilore backup restore [key] [--to dir] [--overwrite] [--dest path|s3://…]
  pilore backup prune [--dest path|s3://…]
  pilore backup keygen

Restore defaults to the configured sessions directory; differing files are skipped
unless --overwrite is supplied. Use --to to restore into a separate directory.
`)
}
