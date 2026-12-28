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

// Review 52a0adaa F4/F5: an overwrite of a LOOP or an MCP server whose row
// was saved after the plan is a conflict; the save is kept and nothing of the
// import is written.
func TestImportBundleOverwriteDetectsLOOPAndMCPSavedAfterPlan(t *testing.T) {
	mcpID := domain.MCPInstallID("custom-gh", "project", "pB")
	seed := func(t *testing.T) *Store {
		t.Helper()
		s := importTestStore(t)
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		must(s.PutMCPServer(domain.MCPServerDefinition{ID: mcpID, Key: "gh", Name: "GH v1", Scope: "project", ProjectID: "pB", Transport: "http", URL: "https://old.example/mcp"}))
		must(s.PutAgent(domain.AgentDefinition{ID: "a1", Name: "Dev v1", ProjectID: "pB", ExecutorID: "mock"}))
		must(s.PutWorkflow(domain.WorkflowDefinition{ID: "wf", Name: "Main v1", ProjectID: "pB", Version: 1, SandboxProfileID: TestNativeSandboxID,
			Nodes: []domain.WorkflowNode{{ID: "dev", Name: "Dev", Type: "agent", AgentID: "a1", MaxAttempts: 1}}}))
		return s
	}
	decisions := map[string]domain.BundleImportDecision{
		"workflow/wf": {Action: domain.BundleActionOverwrite},
		"agent/a1":    {Action: domain.BundleActionOverwrite},
		"mcp/gh":      {Action: domain.BundleActionOverwrite},
	}
	cases := map[string]struct {
		race  func(t *testing.T, s *Store)
		check func(t *testing.T, s *Store)
	}{
		"workflow": {
			race: func(t *testing.T, s *Store) {
				wf, _ := s.Workflow("wf")
				wf.Name = "Saved meanwhile"
				if err := s.PutWorkflow(wf); err != nil {
					t.Fatal(err)
				}
			},
			check: func(t *testing.T, s *Store) {
				if wf, _ := s.Workflow("wf"); wf.Name != "Saved meanwhile" {
					t.Fatalf("workflow = %+v", wf)
				}
			},
		},
		"mcp": {
			race: func(t *testing.T, s *Store) {
				v, _ := s.MCPServer(mcpID)
				v.Name, v.URL = "Edited meanwhile", "https://edited.example/mcp"
				if err := s.PutMCPServer(v); err != nil {
					t.Fatal(err)
				}
			},
			check: func(t *testing.T, s *Store) {
				if v, _ := s.MCPServer(mcpID); v.Name != "Edited meanwhile" || v.URL != "https://edited.example/mcp" {
					t.Fatalf("mcp = %+v", v)
				}
			},
		},
	}
	for kind, tc := range cases {
		t.Run(kind, func(t *testing.T) {
			s := seed(t)
			plan := planImport(t, s, importTestBundle(t, nil), decisions, nil)
			if !plan.OK {
				t.Fatalf("plan: %+v", plan.Items)
			}
			tc.race(t, s)
			before := importTableCounts(t, s)
			_, err := s.ImportBundle(plan.Writes)
			var be *domain.BundleError
			if !errors.As(err, &be) || be.Code != domain.BundleErrConflict {
				t.Fatalf("err = %v", err)
			}
			tc.check(t, s)
			after := importTableCounts(t, s)
			for table, n := range before {
				if after[table] != n {
					t.Errorf("%s rows %d -> %d after a conflicting import", table, n, after[table])
				}
			}
		})
	}
}
