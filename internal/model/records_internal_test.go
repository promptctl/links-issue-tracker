package model

import "testing"

// A store-wide declaration states its tie and its restore rule, and one
// missing either fails where it is declared, not in the first merge or
// restore that reaches the rule. The declared collections stating both is the
// control: the registry was built at init.
func TestStoreWideRefusesAMissingRule(t *testing.T) {
	for name, declare := range map[string]func(){
		"no tie":          func() { StoreWide(configApplies.spec, Tie[ConfigApply]{}, ReplaceWhenCarried) },
		"no restore rule": func() { StoreWide(configApplies.spec, Conflicting[ConfigApply](), 0) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("declared without panicking")
				}
			}()
			declare()
		})
	}
	StoreWide(configApplies.spec, Conflicting[ConfigApply](), ReplaceWhenCarried)
}
