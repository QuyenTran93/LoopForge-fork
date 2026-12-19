package engine

import (
	"agentflow/internal/apperr"
	"agentflow/internal/domain"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// unchangedRoutingLatest adds a step after the CI gate but leaves vote-route
// and every edge leaving it exactly as frozen.
func unchangedRoutingLatest(wf domain.WorkflowDefinition) domain.WorkflowDefinition {
	latest := wf
	latest.Version, latest.Revision = 2, 1
	latest.Nodes = append(slices.Clone(wf.Nodes), domain.WorkflowNode{ID: "ci-other", Name: "Other CI", Type: "script"})
	latest.Edges = append(slices.Clone(wf.Edges), domain.WorkflowEdge{ID: "e9", Source: "ci-gate", Target: "ci-other"})
	return latest
}

func TestRefreshSOPKeepsRouteDecisionWhenEdgesUnchanged(t *testing.T) {
	t.Parallel()
	wf := incidentWorkflow("remap-keep")
	e, s := newRewindFixture(t, wf, incidentRun("run-remap-keep", wf), unchangedRoutingLatest(wf))
	p, err := e.RefreshSOPPreview("run-remap-keep")
	if err != nil {
		t.Fatal(err)
	}
	if p.Blocked || p.UpToDate || p.Code != "route_decision_remapped" || !slices.Equal(p.RemappedNodes, []string{"vote-route"}) || len(p.RewindCandidates) != 0 || !strings.Contains(p.Message, "vote-route") {
		t.Fatalf("preview = %+v", p)
	}
	if err := e.RefreshRunSOP("run-remap-keep"); err != nil {
		t.Fatalf("refresh without rewind: %v", err)
	}
	got, _ := s.Run("run-remap-keep")
	vote := got.Nodes["vote-route"]
	if got.WorkflowSnapshot.Version != 2 || got.Status != "waiting" || vote.Status != "succeeded" || vote.ReworkCount != 0 {
		t.Fatalf("refreshed run = %+v / %+v", got, vote)
	}
	if vote.RouteDecision == nil || vote.RouteDecision.EdgeKeyVersion != 1 || !vote.RouteDecision.SelectedEdges["id:skip"] || vote.RouteDecision.SelectedEdges["id:run"] || !slices.Equal(vote.RouteDecision.Values, domain.RouteValues{"skip"}) {
		t.Fatalf("route decision = %+v", vote.RouteDecision)
	}
	if got.Nodes["ci-gate"].Status != "waiting_approval" || got.Nodes["ci-run"].Status != "skipped" || got.Nodes["ci-other"].Status != "pending" {
		t.Fatalf("nodes after refresh = %+v", got.Nodes)
	}
	found := false
	for _, ev := range got.Events {
		if ev.Type == "run.workflow_refreshed" && strings.Contains(ev.Message, "kept routing decisions of vote-route") {
			found = true
		}
	}
	if !found {
		t.Fatalf("refresh event does not mention the kept decision: %+v", got.Events)
	}
}

func TestRefreshSOPRemapsLegacyIndexKeyedDecision(t *testing.T) {
	t.Parallel()
	wf := incidentWorkflow("remap-legacy")
	run := incidentRun("run-remap-legacy", wf)
	// Legacy decisions key edges by their index in the frozen snapshot; edge 2
	// is the "skip" branch.
	run.Nodes["vote-route"].RouteDecision = &domain.RouteDecision{Values: domain.RouteValues{"skip"}, SelectedEdges: map[string]bool{"2": true, "3": false}}
	latest := unchangedRoutingLatest(wf)
	// Reorder the edges so the old indexes would now point elsewhere.
	slices.Reverse(latest.Edges)
	e, s := newRewindFixture(t, wf, run, latest)
	if err := e.RefreshRunSOP(run.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Run(run.ID)
	d := got.Nodes["vote-route"].RouteDecision
	if d == nil || d.EdgeKeyVersion != 1 || !d.SelectedEdges["id:skip"] || d.SelectedEdges["id:run"] {
		t.Fatalf("remapped decision = %+v", d)
	}
	for i, edge := range got.WorkflowSnapshot.Edges {
		if edge.Source == "vote-route" && routeEdgeSelected(d, edge, i) != (edge.ID == "skip") {
			t.Fatalf("edge %s selection after remap = %v", edge.ID, routeEdgeSelected(d, edge, i))
		}
	}
}

func TestRefreshSOPChangedRoutingEdgeStillNeedsRewind(t *testing.T) {
	t.Parallel()
	edgeIndex := func(wf domain.WorkflowDefinition, id string) int {
		for i, edge := range wf.Edges {
			if edge.ID == id {
				return i
			}
		}
		t.Fatalf("edge %s missing", id)
		return -1
	}
	cases := map[string]func(*domain.WorkflowDefinition){
		"target changed": func(l *domain.WorkflowDefinition) {
			l.Edges[edgeIndex(*l, "run")] = routeEdgeTo("run", "vote-route", "ci-other", "run")
		},
		"condition value changed": func(l *domain.WorkflowDefinition) {
			l.Edges[edgeIndex(*l, "skip")] = routeEdgeTo("skip", "vote-route", "ci-gate", "bypass")
		},
		"condition type changed": func(l *domain.WorkflowDefinition) {
			l.Edges[edgeIndex(*l, "run")] = domain.WorkflowEdge{ID: "run", Source: "vote-route", Target: "ci-run", Condition: &domain.WorkflowCondition{Type: "artifact", Artifact: "vote.json", Pointer: "/run", Equals: json.RawMessage(`true`)}}
		},
		"edge id changed": func(l *domain.WorkflowDefinition) {
			l.Edges[edgeIndex(*l, "run")] = routeEdgeTo("run-2", "vote-route", "ci-run", "run")
		},
		"edge removed": func(l *domain.WorkflowDefinition) {
			l.Edges = slices.Delete(l.Edges, edgeIndex(*l, "run"), edgeIndex(*l, "run")+1)
		},
		"edge added": func(l *domain.WorkflowDefinition) {
			l.Edges = append(l.Edges, routeEdgeTo("other", "vote-route", "ci-other", "other"))
		},
		"routing node script changed": func(l *domain.WorkflowDefinition) {
			for i := range l.Nodes {
				if l.Nodes[i].ID == "vote-route" {
					l.Nodes[i].Script = "echo run"
				}
			}
		},
		"default target changed": func(l *domain.WorkflowDefinition) {
			for i := range l.Nodes {
				if l.Nodes[i].ID == "vote-route" {
					l.Nodes[i].DefaultTarget = "ci-run"
				}
			}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			id := "remap-changed-" + strings.ReplaceAll(name, " ", "-")
			wf := incidentWorkflow(id)
			latest := unchangedRoutingLatest(wf)
			latest.Edges = slices.Clone(latest.Edges)
			latest.Nodes = slices.Clone(latest.Nodes)
			mutate(&latest)
			e, s := newRewindFixture(t, wf, incidentRun("run-"+id, wf), latest)
			p, err := e.RefreshSOPPreview("run-" + id)
			if err != nil {
				t.Fatal(err)
			}
			if !p.Blocked || p.Code != "routing_decision" || len(p.RemappedNodes) != 0 || !slices.Contains(candidateIDs(p.RewindCandidates), "vote-route") {
				t.Fatalf("preview = %+v", p)
			}
			before, _ := s.Run("run-" + id)
			err = e.RefreshRunSOP("run-" + id)
			if ae, ok := apperr.As(err); !ok || ae.Kind != apperr.Conflict || ae.Fields["code"] != "routing_decision" {
				t.Fatalf("refresh error = %#v", err)
			}
			after, _ := s.Run("run-" + id)
			if after.Revision != before.Revision || after.WorkflowSnapshot.Version != 1 {
				t.Fatalf("blocked refresh changed the run")
			}
			if err := e.RefreshRunSOPWith("run-"+id, RefreshSOPOptions{RewindTo: "vote-route"}); err != nil {
				t.Fatalf("rewind refresh: %v", err)
			}
			got, _ := s.Run("run-" + id)
			if got.WorkflowSnapshot.Version != 2 || got.Nodes["vote-route"].RouteDecision != nil {
				t.Fatalf("rewound run = %+v", got.Nodes["vote-route"])
			}
		})
	}
}

func TestRefreshSOPOnlyChangedRoutingNodeBlocks(t *testing.T) {
	t.Parallel()
	wf := domain.WorkflowDefinition{ID: "remap-mixed", Name: "mixed", Version: 1, Revision: 1, Nodes: []domain.WorkflowNode{
		{ID: "start", Type: "script"}, {ID: "route-a", Type: "script"}, {ID: "route-b", Type: "script"},
		{ID: "a-yes", Type: "script"}, {ID: "b-yes", Type: "approval"},
	}, Edges: []domain.WorkflowEdge{
		{ID: "s-a", Source: "start", Target: "route-a"}, {ID: "s-b", Source: "start", Target: "route-b"},
		routeEdgeTo("ay", "route-a", "a-yes", "yes"), routeEdgeTo("by", "route-b", "b-yes", "yes"),
	}}
	decision := func(edge string) *domain.RouteDecision {
		return &domain.RouteDecision{Values: domain.RouteValues{"yes"}, SelectedEdges: map[string]bool{"id:" + edge: true}, EdgeKeyVersion: 1}
	}
	run := domain.Run{ID: "run-remap-mixed", WorkflowID: wf.ID, WorkflowSnapshot: wf, Status: "waiting", Nodes: map[string]*domain.NodeRun{
		"start":   {NodeID: "start", Status: "succeeded"},
		"route-a": {NodeID: "route-a", Status: "succeeded", RouteDecision: decision("ay")},
		"route-b": {NodeID: "route-b", Status: "succeeded", RouteDecision: decision("by")},
		"a-yes":   {NodeID: "a-yes", Status: "succeeded"},
		"b-yes":   {NodeID: "b-yes", Status: "waiting_approval"},
	}}
	latest := wf
	latest.Version = 2
	latest.Nodes = append(slices.Clone(wf.Nodes), domain.WorkflowNode{ID: "b-no", Type: "script"})
	latest.Edges = append(slices.Clone(wf.Edges), routeEdgeTo("bn", "route-b", "b-no", "no"))
	e, s := newRewindFixture(t, wf, run, latest)
	p, err := e.RefreshSOPPreview(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Blocked || p.Code != "routing_decision" || !slices.Equal(p.RemappedNodes, []string{"route-a"}) || strings.Contains(p.Message, "route-a") || !strings.Contains(p.Message, "route-b") {
		t.Fatalf("preview = %+v", p)
	}
	if got := candidateIDs(p.RewindCandidates); !slices.Equal(got, []string{"start", "route-b"}) || p.DefaultRewindTo != "route-b" {
		t.Fatalf("candidates = %v default %q", got, p.DefaultRewindTo)
	}
	if err := e.RefreshRunSOPWith(run.ID, RefreshSOPOptions{RewindTo: "route-b"}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Run(run.ID)
	if got.WorkflowSnapshot.Version != 2 || got.Nodes["route-b"].RouteDecision != nil || got.Nodes["route-a"].RouteDecision == nil || !got.Nodes["route-a"].RouteDecision.SelectedEdges["id:ay"] || got.Nodes["a-yes"].Status != "succeeded" {
		t.Fatalf("refreshed run = %+v", got.Nodes)
	}
}

func TestEquivalentRouteEdgeComparesConditionValues(t *testing.T) {
	t.Parallel()
	artifact := func(pointer, equals string) domain.WorkflowEdge {
		return domain.WorkflowEdge{ID: "a", Source: "s", Target: "t", Condition: &domain.WorkflowCondition{Type: "artifact", Artifact: "vote.json", Pointer: pointer, Equals: json.RawMessage(equals)}}
	}
	if !equivalentRouteEdge(artifact("/ok", `{"a":1,"b":true}`), artifact("/ok", ` {"b": true, "a": 1}`)) {
		t.Fatal("formatting-only change counted as a different edge")
	}
	if equivalentRouteEdge(artifact("/ok", `true`), artifact("/ok", `false`)) || equivalentRouteEdge(artifact("/ok", `true`), artifact("/other", `true`)) {
		t.Fatal("changed artifact condition counted as the same edge")
	}
	plain := domain.WorkflowEdge{Source: "s", Target: "t"}
	if equivalentRouteEdge(plain, plain) {
		t.Fatal("edges without IDs cannot be matched across versions")
	}
	legacy := domain.WorkflowNode{ID: "r", Type: "command", Command: "echo hi"}
	stored := domain.WorkflowNode{ID: "r", Type: "script", Script: "echo hi", ScriptLanguage: "shell"}
	if !equivalentRoutingNode(legacy, stored) {
		t.Fatal("catalog normalisation counted as a changed routing node")
	}
}
