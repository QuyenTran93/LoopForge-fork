package repo

import (
	"strings"

	"agentflow/internal/domain"
)

// DeferredRunIDs reports which of the listed runs ended with a
// Run.Deferral. Task reconciliation passes only the runs of the tasks it may
// settle, so it tells a deferral from a manual cancel without scanning every
// historical deferred run or hydrating any run.
func (r *RunsRepo) DeferredRunIDs(runIDs []string) map[string]bool {
	ids := uniqueTrimmedIDs(runIDs)
	out := make(map[string]bool)
	const batch = 500
	for start := 0; start < len(ids); start += batch {
		end := min(start+batch, len(ids))
		var found []string
		if err := r.DB.Model(&runRow{}).Where("id IN ? AND deferral IS NOT NULL", ids[start:end]).Pluck("id", &found).Error; err != nil {
			continue
		}
		for _, id := range found {
			out[id] = true
		}
	}
	return out
}

func uniqueTrimmedIDs(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, id := range values {
		if id = strings.TrimSpace(id); id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// RunDeferrals returns the deferral of every listed run that has one, in one
// query.
func (r *RunsRepo) RunDeferrals(runIDs []string) map[string]domain.RunDeferral {
	return runDeferrals(r.deps, runIDs)
}

func runDeferrals(d *deps, runIDs []string) map[string]domain.RunDeferral {
	ids := uniqueTrimmedIDs(runIDs)
	out := map[string]domain.RunDeferral{}
	const batch = 500
	for start := 0; start < len(ids); start += batch {
		end := min(start+batch, len(ids))
		var rows []runRow
		if err := d.DB.Select("id", "deferral").Where("id IN ? AND deferral IS NOT NULL", ids[start:end]).Find(&rows).Error; err != nil {
			continue
		}
		for _, row := range rows {
			if deferral := runDeferralFromJSON(row.Deferral); deferral != nil {
				out[row.ID] = *deferral
			}
		}
	}
	return out
}
