package repo

import (
	"errors"
	"testing"

	"agentflow/internal/domain"
)

// Review eea02b62 F3: an asset created or saved after the plan is never
// replaced by the import: creates are plain inserts, overwrites compare the
// locked row with the planned one.
func TestImportBundleNeverReplacesAssetsChangedAfterPlan(t *testing.T) {
	racers := map[string]func(s *Store) error{
		"rule": func(s *Store) error {
			return s.PutRule(domain.RuleDefinition{ID: "r1", Name: "Racing", ProjectID: "pB"})
		},
		"skill": func(s *Store) error {
			return s.PutSkill(domain.SkillDefinition{ID: "s1", Name: "Racing", ProjectID: "pB"})
		},
		"agent": func(s *Store) error {
			return s.PutAgent(domain.AgentDefinition{ID: "a1", Name: "Racing", ProjectID: "pB", ExecutorID: "mock"})
		},
		"workflow": func(s *Store) error {
			return s.PutWorkflow(domain.WorkflowDefinition{ID: "wf", Name: "Racing", ProjectID: "pB", Version: 1, SandboxProfileID: TestNativeSandboxID,
				Nodes: []domain.WorkflowNode{{ID: "n", Name: "N", Type: "approval", TaskPrompt: "ok", MaxAttempts: 1}}})
		},
	}
	name := func(s *Store, kind string) string {
		switch kind {
		case "rule":
			v, _ := s.Rule("r1")
			return v.Name
		case "skill":
			v, _ := s.Skill("s1")
			return v.Name
		case "agent":
			v, _ := s.Agent("a1")
			return v.Name
		}
		v, _ := s.Workflow("wf")
		return v.Name
	}
	for kind, race := range racers {
		t.Run("create "+kind, func(t *testing.T) {
			s := importTestStore(t)
			plan := planImport(t, s, importTestBundle(t, nil), nil, nil)
			if !plan.OK {
				t.Fatalf("plan: %+v", plan.Items)
			}
			if err := race(s); err != nil {
				t.Fatal(err)
			}
			_, err := s.ImportBundle(plan.Writes)
			var be *domain.BundleError
			if !errors.As(err, &be) || be.Code != domain.BundleErrConflict {
				t.Fatalf("err = %v", err)
			}
			if got := name(s, kind); got != "Racing" {
				t.Fatalf("%s replaced: %q", kind, got)
			}
		})
	}
	t.Run("overwrite after a save", func(t *testing.T) {
		s := importTestStore(t)
		if err := s.PutRule(domain.RuleDefinition{ID: "r1", Name: "Old", ProjectID: "pB"}); err != nil {
			t.Fatal(err)
		}
		plan := planImport(t, s, importTestBundle(t, nil), map[string]domain.BundleImportDecision{"rule/r1": {Action: domain.BundleActionOverwrite}}, nil)
		if !plan.OK {
			t.Fatalf("plan: %+v", plan.Items)
		}
		if err := s.PutRule(domain.RuleDefinition{ID: "r1", Name: "Saved meanwhile", ProjectID: "pB"}); err != nil {
			t.Fatal(err)
		}
		_, err := s.ImportBundle(plan.Writes)
		var be *domain.BundleError
		if !errors.As(err, &be) || be.Code != domain.BundleErrConflict {
			t.Fatalf("err = %v", err)
		}
		if v, _ := s.Rule("r1"); v.Name != "Saved meanwhile" {
			t.Fatalf("rule = %+v", v)
		}
	})
	t.Run("plain inserts", func(t *testing.T) {
		s := importTestStore(t)
		if err := s.PutRule(domain.RuleDefinition{ID: "r1", Name: "Kept", ProjectID: "pB"}); err != nil {
			t.Fatal(err)
		}
		if err := s.insertRule(domain.RuleDefinition{ID: "r1", Name: "New"}); !errors.Is(err, errCatalogRowExists) {
			t.Fatalf("insertRule = %v", err)
		}
		if err := s.PutAgent(domain.AgentDefinition{ID: "a1", Name: "Kept", ExecutorID: "mock"}); err != nil {
			t.Fatal(err)
		}
		if err := s.putAgent(domain.AgentDefinition{ID: "a1", Name: "New", ExecutorID: "mock"}, true); !errors.Is(err, errCatalogRowExists) {
			t.Fatalf("putAgent insert = %v", err)
		}
		if v, _ := s.Rule("r1"); v.Name != "Kept" {
			t.Fatalf("rule = %+v", v)
		}
	})
}
