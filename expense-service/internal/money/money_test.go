package money

import (
	"reflect"
	"testing"
)

func TestFormatCents(t *testing.T) {
	cases := []struct {
		in   int64
		want string
	}{
		{0, "0.00"},
		{5, "0.05"},
		{100, "1.00"},
		{1250, "12.50"},
		{-5, "-0.05"},
		{-12345, "-123.45"},
	}

	for _, tc := range cases {
		if got := FormatCents(tc.in); got != tc.want {
			t.Errorf("FormatCents(%d) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSplitEqual(t *testing.T) {
	shares, err := SplitEqual(10000, 3)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []int64{3334, 3333, 3333}
	if !reflect.DeepEqual(shares, want) {
		t.Fatalf("SplitEqual(10000, 3) = %v, want %v", shares, want)
	}

	var sum int64
	for _, s := range shares {
		sum += s
	}
	if sum != 10000 {
		t.Fatalf("sum = %d, want 10000", sum)
	}

	if _, err := SplitEqual(0, 2); err == nil {
		t.Errorf("expected error for non-positive totalCents")
	}
	if _, err := SplitEqual(100, 0); err == nil {
		t.Errorf("expected error for non-positive count")
	}
}
