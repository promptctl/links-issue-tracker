package main

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// The verdict: which probes broke the latency budget, and by how much.
//
// It is what turns this tool from a table someone has to read into a gate that
// fails on its own. `lit backlog` reached 11.3 seconds on 2026-08-25 with every
// row correct and the whole suite green, and it was a human noticing that
// caught it. The budget is the scale epic's destination, so a breach here is a
// breach anywhere: in the CI job, and on a developer's machine running `just
// perf`.
//
// WHAT IT CANNOT SEE. A generated store has no git remote, so a command's
// receive path (the automatic fetch a live workspace pays) never runs here,
// and a slowdown confined to it passes this gate.

// breach is one probe over budget against one store. Its String is the one
// rendering of a verdict: the line written to progress the moment the verdict
// is reached and the line in the report's BUDGET section are the same text.
// [LAW:one-source-of-truth]
type breach struct {
	store   size
	probe   string
	outcome outcome
	budget  time.Duration
}

func (b breach) String() string {
	at := fmt.Sprintf("store %s: %s", b.store, b.probe)
	switch o := b.outcome.(type) {
	case completed:
		return fmt.Sprintf("%s took %s, %.1fx its %s budget", at, formatDuration(o.min), o.min.Seconds()/b.budget.Seconds(), b.budget)
	case killed:
		return fmt.Sprintf("%s was killed in its %s, still running at %s, over %.0fx its %s budget",
			at, roundName(o.round), o.after, o.after.Seconds()/b.budget.Seconds(), b.budget)
	default:
		panic(fmt.Sprintf("breach: unknown outcome %T", b.outcome))
	}
}

// budgeted splits r's samples into those the latency budget judges at r's
// size and those it does not, each in the order measured. What goes unjudged
// is a completed figure of a probe the budget does not hold at this size
// (probe.budgetedAt); a kill is judged at every size, because a command that
// never finished left no figure to exempt.
// [LAW:single-enforcer] The verdict and the report's account of what it did
// not judge read this one split.
func (r result) budgeted() (judged, unjudged []sample) {
	for _, s := range r.samples {
		_, finished := s.outcome.(completed)
		if !finished || s.probe.budgetedAt(r.size.rows) {
			judged = append(judged, s)
		} else {
			unjudged = append(unjudged, s)
		}
	}
	return judged, unjudged
}

// breaches judges one store's budgeted samples against budget. A completed
// probe breaches when its min is over budget. A killed one always does, since
// the kill limit is far above any budget.
func breaches(r result, budget time.Duration) []breach {
	var out []breach
	judged, _ := r.budgeted()
	for _, s := range judged {
		if over(s.outcome, budget) {
			out = append(out, breach{store: r.size, probe: s.probe.name, outcome: s.outcome, budget: budget})
		}
	}
	return out
}

func over(o outcome, budget time.Duration) bool {
	switch o := o.(type) {
	case completed:
		return o.min > budget
	case killed:
		return true
	default:
		panic(fmt.Sprintf("over: unknown outcome %T", o))
	}
}

// gateError is a run that measured everything it was asked to and found the
// gate failed: probes over budget, ceiling inputs over their allowance, storm
// writers that did not complete, or any mix. It is its own type so main can
// give it its own exit status: a failed gate is the gate doing its job, and a
// caller has to be able to tell it from the tool failing to do its job.
// [LAW:no-silent-failure] It is also one store's verdict, which run joins
// store by store.
type gateError struct {
	breaches []breach
	inputs   []inputBreach
	writers  []writerFailure
}

func (e gateError) join(o gateError) gateError {
	return gateError{
		breaches: slices.Concat(e.breaches, o.breaches),
		inputs:   slices.Concat(e.inputs, o.inputs),
		writers:  slices.Concat(e.writers, o.writers),
	}
}

func (e gateError) failed() bool {
	return len(e.breaches)+len(e.inputs)+len(e.writers) > 0
}

func (e gateError) Error() string {
	var lines []string
	for _, b := range e.breaches {
		lines = append(lines, "  "+b.String())
	}
	for _, in := range e.inputs {
		lines = append(lines, "  "+in.String())
	}
	for _, w := range e.writers {
		lines = append(lines, "  "+w.String())
	}
	return fmt.Sprintf("the gate failed: %d probe(s) over budget, %d ceiling input(s) over allowance, %d storm writer(s) that did not complete:\n%s",
		len(e.breaches), len(e.inputs), len(e.writers), strings.Join(lines, "\n"))
}

// exitGateFailed is the exit status of a run whose only failure is the gate's
// verdict; any other failure exits 1.
const exitGateFailed = 2
