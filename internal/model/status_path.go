package model

import (
	"fmt"
	"slices"
)

// StatusSettle is a ticket carried off the status it stood in onto the
// status set in force, by an apply or by a sync landing a write made under
// another config: the move its history records as a settle event.
type StatusSettle struct {
	IssueID  ID
	From, To StatusName
}

// StatusCarrier is where a ticket in a status of category c, written under one
// config, stands under another: the composition of the steps along the path
// between them. Every step keeps the category (StatusSet.Carry), so the
// composition does too.
type StatusCarrier func(name StatusName, c Category) StatusName

// CarryBetween is the carrier from the status set config from put in force to
// the one config to puts in force, over the applies a store holds. The path
// runs through their common ancestor in the graph of Over: each step toward an
// ancestor undoes the renames of the apply it leaves (CarryBack), each step
// away from one takes the renames of the apply it enters (Carry), so a status
// renamed on one side of a concurrent apply and kept on the other lands where
// each apply put it. The defaults are the root every apply decided over
// nothing hangs from. Among equally short paths, the one whose steps reach the
// earliest applies by ConfigApplyOrdering is taken, so every clone carries a
// status the same way.
// [LAW:one-source-of-truth] the source set is the config the writing side ran
// on, never guessed from the status name.
func CarryBetween(applies []ConfigApply, from, to ConfigInForce) (StatusCarrier, error) {
	nodes, err := statusNodes(applies)
	if err != nil {
		return nil, err
	}
	source, target := nodeKey(from), nodeKey(to)
	for _, key := range []string{source, target} {
		if _, ok := nodes[key]; !ok {
			return nil, fmt.Errorf("carry statuses: config %s is not among the store's applies", key)
		}
	}
	path, joined := shortestPath(nodes, source, target)
	if !joined {
		return nil, fmt.Errorf("carry statuses: no chain of applies joins config %q to config %q", source, target)
	}
	steps := make([]StatusCarrier, 0, len(path))
	for i := 1; i < len(path); i++ {
		here, next := nodes[path[i-1]], nodes[path[i]]
		if slices.Contains(here.parents, next.key) {
			steps = append(steps, func(name StatusName, c Category) StatusName { return here.set.CarryBack(name, c, next.set) })
		} else {
			steps = append(steps, func(name StatusName, c Category) StatusName { return next.set.Carry(name, c) })
		}
	}
	return func(name StatusName, c Category) StatusName {
		for _, step := range steps {
			name = step(name, c)
		}
		return name
	}, nil
}

// statusNode is one config in the graph: the defaults, or an apply.
type statusNode struct {
	key       string
	set       StatusSet
	parents   []string
	neighbors []string
	order     ConfigApply
}

const defaultsKey = ""

func nodeKey(held ConfigInForce) string {
	if applied, ok := held.(ConfigApplied); ok {
		return applied.Apply.ID.Raw()
	}
	return defaultsKey
}

func statusNodes(applies []ConfigApply) (map[string]*statusNode, error) {
	nodes := map[string]*statusNode{defaultsKey: {key: defaultsKey, set: DefaultStatuses()}}
	for _, apply := range applies {
		set, err := StatusesOf([]byte(apply.Content))
		if err != nil {
			return nil, fmt.Errorf("config apply %s: %w", apply.ID.Raw(), err)
		}
		node := &statusNode{key: apply.ID.Raw(), set: set, order: apply}
		for _, over := range apply.Over {
			node.parents = append(node.parents, over.Raw())
		}
		if len(node.parents) == 0 {
			node.parents = []string{defaultsKey}
		}
		nodes[node.key] = node
	}
	// [LAW:no-silent-failure] every apply is decided over applies the store
	// already holds, and nothing removes one, so a parent the store lacks is a
	// gap in the graph a path would silently route around.
	for _, node := range nodes {
		for _, parent := range node.parents {
			p, ok := nodes[parent]
			if !ok {
				return nil, fmt.Errorf("carry statuses: config apply %s was decided over apply %s, which the store does not hold", node.key, parent)
			}
			node.neighbors = append(node.neighbors, parent)
			p.neighbors = append(p.neighbors, node.key)
		}
	}
	for _, node := range nodes {
		slices.SortFunc(node.neighbors, func(a, b string) int {
			if a == defaultsKey || b == defaultsKey {
				return boolOrder(b == defaultsKey) - boolOrder(a == defaultsKey)
			}
			return ConfigApplyOrdering(nodes[a].order, nodes[b].order)
		})
		node.neighbors = slices.Compact(node.neighbors)
	}
	return nodes, nil
}

func boolOrder(b bool) int {
	if b {
		return 1
	}
	return 0
}

// shortestPath is the breadth-first path from source to target over neighbors,
// visiting each node's neighbors in their sorted order; false when no path
// joins them.
func shortestPath(nodes map[string]*statusNode, source, target string) ([]string, bool) {
	prev := map[string]string{source: source}
	for queue := []string{source}; len(queue) > 0; queue = queue[1:] {
		for _, next := range nodes[queue[0]].neighbors {
			if _, seen := prev[next]; !seen {
				prev[next] = queue[0]
				queue = append(queue, next)
			}
		}
	}
	if _, reached := prev[target]; !reached {
		return nil, false
	}
	path := []string{target}
	for path[0] != source {
		path = append([]string{prev[path[0]]}, path...)
	}
	return path, true
}
