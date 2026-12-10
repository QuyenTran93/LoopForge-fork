package repo

import (
	"strings"

	"agentflow/internal/domain"
)

// DeferredRunIDs lists the runs that ended with a Run.Deferral. Task
// reconciliation reads it next to RunStatuses to tell a deferral from a
// manual cancel without hydrating any run.
func (r *RunsRepo) DeferredRunIDs() map[string]bool {
	var ids []string
	if err := r.DB.Model(&runRow{}).Where("deferral IS NOT NULL").Pluck("id", &ids).Error; err != nil {
		return map[string]bool{}
	}
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out
}

// RunDeferrals returns the deferral of every listed run that has one, in one
// query.
func (r *RunsRepo) RunDeferrals(runIDs []string) map[string]domain.RunDeferral {
	return runDeferrals(r.deps, runIDs)
}

func runDeferrals(d *deps, runIDs []string) map[string]domain.RunDeferral {
	ids := make([]string, 0, len(runIDs))
	for _, id := range runIDs {
		if id = strings.TrimSpace(id); id != "" {
			ids = append(ids, id)
		}
	}
	out := map[string]domain.RunDeferral{}
	if len(ids) == 0 {
		return out
	}
	var rows []runRow
	if err := d.DB.Select("id", "deferral").Where("id IN ? AND deferral IS NOT NULL", ids).Find(&rows).Error; err != nil {
		return out
	}
	for _, row := range rows {
		if deferral := runDeferralFromJSON(row.Deferral); deferral != nil {
			out[row.ID] = *deferral
		}
	}
	return out
}
