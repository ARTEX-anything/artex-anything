package tinyrepo

import "testing"

func TestSum(t *testing.T) {
	if got := Sum(2, 3); got != 5 {
		t.Errorf("Sum(2, 3) = %d, want 5", got)
	}
}

func TestSumZero(t *testing.T) {
	if got := Sum(0, 0); got != 0 {
		t.Errorf("Sum(0, 0) = %d, want 0", got)
	}
}
