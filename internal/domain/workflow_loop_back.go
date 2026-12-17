package domain

import "strings"

// LoopBackStep reports a node that exists only to send work back: it has a
// RejectTo target, no success edge to follow, it is reached only through a
// routed (conditional) edge, and the LOOP ends at another node (one with no
// outgoing edge and no RejectTo). The router picked this branch instead of
// the one leading to the real end, so approving or passing the node would end
// the run as if the work were done. A person can only retry it or send the
// work back. A step that ends one of several parallel branches is reached
// without a condition and keeps its approve action.
// Keep in step with loopBackStep in web/app/approvals.js.
func (w WorkflowDefinition) LoopBackStep(nodeID string) bool {
	var node *WorkflowNode
	for i := range w.Nodes {
		if w.Nodes[i].ID == nodeID {
			node = &w.Nodes[i]
		}
	}
	if node == nil || strings.TrimSpace(node.RejectTo) == "" {
		return false
	}
	continues := map[string]bool{}
	for _, edge := range w.Edges {
		if edge.When == "" || edge.When == "success" {
			continues[edge.Source] = true
		}
	}
	if continues[nodeID] || !w.reachedOnlyByRoute(nodeID, map[string]int{}) {
		return false
	}
	for _, other := range w.Nodes {
		if other.ID != nodeID && !continues[other.ID] && strings.TrimSpace(other.RejectTo) == "" {
			return true
		}
	}
	return false
}

// reachedOnlyByRoute reports whether every path from a start node to id
// passes through a conditional edge. seen memoizes: 1 true, 2 false, 3 in
// progress (a cycle counts as not routed).
func (w WorkflowDefinition) reachedOnlyByRoute(id string, seen map[string]int) bool {
	switch seen[id] {
	case 1:
		return true
	case 2, 3:
		return false
	}
	seen[id] = 3
	incoming := 0
	routed := true
	for _, edge := range w.Edges {
		if edge.Target != id {
			continue
		}
		incoming++
		if edge.Condition == nil && !w.reachedOnlyByRoute(edge.Source, seen) {
			routed = false
		}
	}
	routed = routed && incoming > 0
	seen[id] = 2
	if routed {
		seen[id] = 1
	}
	return routed
}
