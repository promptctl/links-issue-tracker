package model

import (
	"fmt"
	"slices"
)

// Settle is one leaf carried off the status it stood in onto the status set
// in force, by an apply or by a sync landing a write made under another
// config: the leaf as it stood, and as it lands. Its history records the move
// as a settle event whose rows are the diff of the two (storage.StatusChanges).
type Settle struct{ Before, After Issue }

// Record is the settle as its caller reports it.
func (s Settle) Record() StatusSettle {
	return StatusSettle{IssueID: s.After.ID, From: s.Before.StatusName(), To: s.After.StatusName()}
}

// SettleRecords is each settle as its caller reports it, in order, and the
// empty list for none.
func SettleRecords(settles []Settle) []StatusSettle {
	records := make([]StatusSettle, len(settles))
	for i, settle := range settles {
		records[i] = settle.Record()
	}
	return records
}

// StatusSettle is a settle as a command reports it: the ticket, the status it
// left and the one it entered.
type StatusSettle struct {
	IssueID ID         `json:"issue_id"`
	From    StatusName `json:"from"`
	To      StatusName `json:"to"`
}

// CarryBetween is the carrier from the status set config from put in force to
// the one config to puts in force, over the applies a store holds. The path
// runs up the graph of Over from from to the nearest config both descend
// from, then down to to: each step up undoes the renames of the apply it
// leaves (CarryBack), each step down takes the renames of the apply it enters
// (Carry), so a status renamed on one side of a concurrent apply and kept on
// the other lands where each apply put it. The defaults are the root every
// apply decided over nothing hangs from, so two configs always share one.
// Among equally near ancestors, and equally short ways up to one, the earliest
// applies by ConfigApplyOrdering are taken, so every clone carries a status
// the same way.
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
	up, down := ancestry(nodes, source), ancestry(nodes, target)
	meet := defaultsKey
	for key, hop := range up {
		other, shared := down[key]
		if !shared {
			continue
		}
		if best := up[meet].depth + down[meet].depth; hop.depth+other.depth < best || hop.depth+other.depth == best && configOrder(nodes, key, meet) < 0 {
			meet = key
		}
	}
	var steps []StatusCarrier
	ascent := chainFrom(up, meet)
	for i := len(ascent) - 1; i > 0; i-- {
		child, parent := nodes[ascent[i]], nodes[ascent[i-1]]
		steps = append(steps, func(name StatusName, c Category) StatusName { return child.set.CarryBack(name, c, parent.set) })
	}
	descent := chainFrom(down, meet)
	for _, key := range descent[1:] {
		child := nodes[key]
		steps = append(steps, func(name StatusName, c Category) StatusName { return child.set.Carry(name, c) })
	}
	return func(name StatusName, c Category) StatusName {
		for _, step := range steps {
			name = step(name, c)
		}
		return name
	}, nil
}

// statusNode is one config in the graph: the defaults, or an apply, with the
// configs it was decided over.
type statusNode struct {
	key     string
	set     StatusSet
	parents []string
	order   ConfigApply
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
	// gap in the graph a path would silently route around. A rename across
	// categories is refused too: a carry keeps a ticket's category, so no path
	// could honor it, and an apply minted elsewhere than this lit's own
	// (SettleOnto refuses one before it is recorded) reaches a carry only here.
	for _, node := range nodes {
		for _, parent := range node.parents {
			p, ok := nodes[parent]
			if !ok {
				return nil, fmt.Errorf("carry statuses: config apply %s was decided over apply %s, which the store does not hold", node.key, parent)
			}
			if err := node.set.CheckRenamesOver(p.set); err != nil {
				return nil, fmt.Errorf("carry statuses: config apply %s: %w", node.key, err)
			}
		}
		slices.SortFunc(node.parents, func(a, b string) int { return configOrder(nodes, a, b) })
	}
	return nodes, nil
}

// configOrder orders two configs of the graph: the defaults first, then the
// applies by ConfigApplyOrdering, so every clone breaks a tie the same way.
func configOrder(nodes map[string]*statusNode, a, b string) int {
	if a == defaultsKey || b == defaultsKey {
		return boolOrder(b == defaultsKey) - boolOrder(a == defaultsKey)
	}
	return ConfigApplyOrdering(nodes[a].order, nodes[b].order)
}

func boolOrder(b bool) int {
	if b {
		return 1
	}
	return 0
}

// hop is how a breadth-first walk up the graph first reached a config: how
// many steps up it is, and the config one step back toward the start.
type hop struct {
	depth int
	from  string
}

// ancestry is every config start descends from, start included, each with the
// hop that first reached it, walking each config's parents in configOrder.
func ancestry(nodes map[string]*statusNode, start string) map[string]hop {
	reached := map[string]hop{start: {from: start}}
	for queue := []string{start}; len(queue) > 0; queue = queue[1:] {
		here := queue[0]
		for _, parent := range nodes[here].parents {
			if _, seen := reached[parent]; !seen {
				reached[parent] = hop{depth: reached[here].depth + 1, from: here}
				queue = append(queue, parent)
			}
		}
	}
	return reached
}

// chainFrom is the configs from key back down to the walk's start, key first.
func chainFrom(reached map[string]hop, key string) []string {
	chain := []string{key}
	for reached[key].from != key {
		key = reached[key].from
		chain = append(chain, key)
	}
	return chain
}
