package backup

import (
	"context"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"time"
)

// PruneReport lists successfully deleted objects and their stored byte sizes.
type PruneReport struct {
	Manifests []string
	Blobs     []string
	Bytes     int64
}

// retention expects newest-first manifests. Zero disables a tier; both zero
// disables manifest expiration. Calendar windows are anchored to now in UTC.
func retention(manifests []Manifest, daily, monthly int, now time.Time) ([]Manifest, []string) {
	if daily == 0 && monthly == 0 {
		return manifests, nil
	}
	now = now.UTC()
	dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1-daily)
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, 1-monthly, 0)
	days, months := make(map[string]bool), make(map[string]bool)
	var kept []Manifest
	var removed []string
	for i, m := range manifests {
		created := m.Created.UTC()
		day, month := created.Format("2006-01-02"), created.Format("2006-01")
		keepDay := daily > 0 && !created.Before(dayStart) && !days[day]
		keepMonth := monthly > 0 && !created.Before(monthStart) && !months[month]
		if i == 0 || keepDay || keepMonth {
			kept = append(kept, m)
		} else {
			removed = append(removed, m.Key)
		}
		days[day], months[month] = true, true
	}
	return kept, removed
}

func validBlobKey(key string) bool {
	if !strings.HasPrefix(key, "blobs/") || len(key) != len("blobs/")+64 || key != strings.ToLower(key) {
		return false
	}
	_, err := hex.DecodeString(strings.TrimPrefix(key, "blobs/"))
	return err == nil
}

// Prune applies calendar retention and then removes unreferenced blobs. It first
// reads and validates every manifest; any unreadable manifest aborts deletion.
// Do not run concurrently with another writer or a restore from expiring history.
func Prune(ctx context.Context, o Options) (PruneReport, error) {
	var report PruneReport
	o, err := normalize(ctx, o)
	if err != nil {
		return report, err
	}
	ms, err := allManifests(ctx, o.Backend)
	if err != nil {
		return report, err
	}
	kept, removed := retention(ms, o.KeepDaily, o.KeepMonthly, time.Now())
	referenced := make(map[string]bool)
	for _, m := range kept {
		for _, f := range m.Files {
			referenced["blobs/"+f.SHA256] = true
		}
	}
	infos, err := o.Backend.List(ctx, "blobs/")
	if err != nil {
		return report, fmt.Errorf("list blobs for prune: %w", err)
	}
	var orphans []Info
	for _, info := range infos {
		if validBlobKey(info.Key) && !referenced[info.Key] {
			orphans = append(orphans, info)
		}
	}
	sort.Slice(orphans, func(i, j int) bool { return orphans[i].Key < orphans[j].Key })
	// Repair latest before deleting any manifest it might otherwise point at.
	if len(removed) > 0 && len(kept) > 0 {
		if err := putLatest(ctx, o.Backend, kept[0].Key); err != nil {
			return report, err
		}
	}
	progress := phaseProgress(o, "prune", len(removed)+len(orphans))
	for _, key := range removed {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		if err := o.Backend.Delete(ctx, key); err != nil {
			return report, fmt.Errorf("prune manifest %s: %w", key, err)
		}
		report.Manifests = append(report.Manifests, key)
		progress(key, 0, nil)
	}
	for _, info := range orphans {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		if err := o.Backend.Delete(ctx, info.Key); err != nil {
			return report, fmt.Errorf("prune blob %s: %w", info.Key, err)
		}
		report.Blobs = append(report.Blobs, info.Key)
		report.Bytes += info.Size
		progress(info.Key, info.Size, nil)
	}
	return report, ctx.Err()
}
