package query

import "testing"

func TestDelegationBudgetTake(t *testing.T) {
	budget := &delegationBudget{remaining: 2}

	if !budget.take() {
		t.Fatal("first expansion should be allowed")
	}
	if !budget.take() {
		t.Fatal("second expansion should be allowed")
	}
	if budget.take() {
		t.Fatal("an exhausted budget must refuse further expansions")
	}
	if budget.take() {
		t.Fatal("a refused expansion must not refill the budget")
	}

	var nilBudget *delegationBudget
	if !nilBudget.take() {
		t.Fatal("a nil budget should not limit anything")
	}
}

func TestNewDelegationBudgetStartsFull(t *testing.T) {
	budget := newDelegationBudget()
	if budget.remaining != maxDelegationExpansions {
		t.Fatalf("remaining = %d, want %d", budget.remaining, maxDelegationExpansions)
	}
}
