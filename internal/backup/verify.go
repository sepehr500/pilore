package backup

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math/big"

	"filippo.io/age"
)

// VerifyIssue identifies a missing, damaged, or undecodable blob.
type VerifyIssue struct {
	Path string
	Key  string
	Err  error
}

// VerifyReport includes all stat failures and sampled content failures. Files is
// the number of file references checked; Sampled counts distinct blobs checked.
type VerifyReport struct {
	Files   int
	Sampled int
	Bytes   int64
	Issues  []VerifyIssue
}

func sampleEntries(files []FileEntry, sample int) ([]FileEntry, error) {
	seen := make(map[string]bool)
	unique := make([]FileEntry, 0, len(files))
	for _, f := range files {
		if !seen[f.SHA256] {
			unique = append(unique, f)
			seen[f.SHA256] = true
		}
	}
	if sample <= 0 || sample >= len(unique) {
		return unique, nil
	}
	for i := range sample {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(unique)-i)))
		if err != nil {
			return nil, fmt.Errorf("choose verification sample: %w", err)
		}
		j := i + int(n.Int64())
		unique[i], unique[j] = unique[j], unique[i]
	}
	return unique[:sample], nil
}

// Verify stats every reference and decodes a random sample of distinct blobs.
// sample <= 0 checks all content. An error accompanies a report with any issues.
func Verify(ctx context.Context, o Options, manifestKey string, sample int) (VerifyReport, error) {
	var report VerifyReport
	o, err := normalize(ctx, o)
	if err != nil {
		return report, err
	}
	m, err := selectedManifest(ctx, o.Backend, manifestKey)
	if err != nil {
		return report, err
	}
	selected, err := sampleEntries(m.Files, sample)
	if err != nil {
		return report, err
	}
	progress := phaseProgress(o, "verify", len(m.Files)+len(selected))
	issues, err := parallelMap(ctx, o.Concurrency, m.Files, func(ctx context.Context, f FileEntry) (*VerifyIssue, error) {
		key := "blobs/" + f.SHA256
		info, err := o.Backend.Stat(ctx, key)
		if err == nil && info.Size != f.BlobSize {
			err = fmt.Errorf("blob size %d, expected %d", info.Size, f.BlobSize)
		}
		progress(key, 0, err)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			return &VerifyIssue{f.Path, key, err}, nil
		}
		return nil, nil
	})
	for _, issue := range issues {
		if issue != nil {
			report.Issues = append(report.Issues, *issue)
		}
	}
	if err != nil {
		return report, err
	}
	report.Files = len(m.Files)
	issues, err = parallelMap(ctx, o.Concurrency, selected, func(ctx context.Context, f FileEntry) (*VerifyIssue, error) {
		err := decodeChecked(ctx, o.Backend, f, o.Identities, io.Discard)
		progress("blobs/"+f.SHA256, f.BlobSize, err)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			return &VerifyIssue{f.Path, "blobs/" + f.SHA256, err}, nil
		}
		return nil, nil
	})
	for _, issue := range issues {
		if issue != nil {
			report.Issues = append(report.Issues, *issue)
		}
	}
	if err != nil {
		return report, err
	}
	report.Sampled = len(selected)
	for _, f := range selected {
		report.Bytes += f.BlobSize
	}
	if len(report.Issues) > 0 {
		errs := make([]error, 0, len(report.Issues))
		for _, issue := range report.Issues {
			errs = append(errs, fmt.Errorf("%s (%s): %w", issue.Path, issue.Key, issue.Err))
		}
		return report, fmt.Errorf("verification found %d issue(s): %w", len(errs), errors.Join(errs...))
	}
	return report, ctx.Err()
}

type sizeWriter struct {
	w         io.Writer
	remaining int64
}

func (w *sizeWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.remaining {
		return 0, fmt.Errorf("decoded blob exceeds manifest size")
	}
	n, err := w.w.Write(p)
	w.remaining -= int64(n)
	return n, err
}

func decodeChecked(ctx context.Context, backend Backend, entry FileEntry, identities []age.Identity, dst io.Writer) error {
	key := "blobs/" + entry.SHA256
	r, err := backend.Get(ctx, key)
	if err != nil {
		return fmt.Errorf("get %s: %w", key, err)
	}
	defer r.Close()
	h := sha256.New()
	limited := &sizeWriter{w: io.MultiWriter(dst, h), remaining: entry.Size}
	if err := Decode(ctx, limited, r, identities); err != nil {
		return fmt.Errorf("decode %s: %w", key, err)
	}
	if limited.remaining != 0 {
		return fmt.Errorf("%s: decoded size %d, expected %d", key, entry.Size-limited.remaining, entry.Size)
	}
	if actual := fmt.Sprintf("%x", h.Sum(nil)); actual != entry.SHA256 {
		return fmt.Errorf("%s: plaintext hash %s, expected %s", key, actual, entry.SHA256)
	}
	return ctx.Err()
}
