package accounts

import "testing"

func TestProductionHashesPasswordsAtCostTwelve(t *testing.T) {
	if productionPasswordCost != 12 {
		t.Fatalf("production password cost is %d", productionPasswordCost)
	}
}
