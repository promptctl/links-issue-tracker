package lifecycle

// AllOf is deliberately not Actionable: a container's state derives from its
// children, so there is no action to apply. The model dispatch boundary owns
// the rejection (and its wording), since it holds the issue identity and
// child-progress facts a useful message needs.
// [LAW:types-are-the-program] "Containers cannot be acted on" is structural —
// the type does not satisfy Actionable — not a runtime error string here.
type AllOf struct {
	Members []Lifecycle
}

func (a AllOf) Children() []Lifecycle {
	return append([]Lifecycle(nil), a.Members...)
}

func (a AllOf) Category() Category {
	progress := a.Progress()
	switch {
	case progress.Total > 0 && progress.Finished == progress.Total:
		return Finished
	case progress.Active > 0 || progress.Finished > 0:
		return Active
	default:
		return NotStarted
	}
}

func (a AllOf) Progress() Progress {
	var out Progress
	// [LAW:dataflow-not-control-flow] Container progress is one recursive data fold over leaf lifecycle progress values, so future primitive leaves contribute without per-type branches.
	for _, progress := range Progresses(a) {
		out.NotStarted += progress.NotStarted
		out.Active += progress.Active
		out.Finished += progress.Finished
		out.Total += progress.Total
	}
	return out
}
