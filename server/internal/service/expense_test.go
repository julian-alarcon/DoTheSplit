package service

import (
	"reflect"
	"testing"
	"time"
	"uuid"
)

func makeInputs(values ...int64) []SplitInput {
	out := make([]SplitInput, len(values))
	for i, v := range values {
		out[i] = SplitInput{UserID: uuid.New(), Value: v}
	}
	return out
}

func sum(ss []SplitInput) int64 {
	var s int64
	for _, x := range ss {
		s += x.Value
	}
	return s
}

func TestResolveSplitsEqual(t *testing.T) {
	in := makeInputs(0, 0, 0)
	out, err := resolveSplits(SplitEqual, 1000, in)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(out) != 3 {
		t.Fatalf("len(out) = %d, want %d", len(out), 3)
	}
	// 1000 / 3 = 333 r 1 → shares: 334,333,333
	if out[0].ShareCents != 334 {
		t.Fatalf("out[0].ShareCents = %v, want %v", out[0].ShareCents, 334)
	}
	if out[1].ShareCents != 333 {
		t.Fatalf("out[1].ShareCents = %v, want %v", out[1].ShareCents, 333)
	}
	if out[2].ShareCents != 333 {
		t.Fatalf("out[2].ShareCents = %v, want %v", out[2].ShareCents, 333)
	}
}

func TestResolveSplitsExact(t *testing.T) {
	in := makeInputs(200, 800)
	out, err := resolveSplits(SplitExact, 1000, in)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out[0].ShareCents != 200 {
		t.Fatalf("out[0].ShareCents = %v, want %v", out[0].ShareCents, 200)
	}
	if out[1].ShareCents != 800 {
		t.Fatalf("out[1].ShareCents = %v, want %v", out[1].ShareCents, 800)
	}

	// Mismatch fails
	_, err = resolveSplits(SplitExact, 999, makeInputs(200, 800))
	if err == nil {
		t.Fatalf("err: expected an error, got nil")
	}
}

func TestResolveSplitsPercent(t *testing.T) {
	in := makeInputs(3333, 3333, 3334) // basis points summing to 10000
	out, err := resolveSplits(SplitPercent, 1000, in)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var total int64
	for _, s := range out {
		total += s.ShareCents
	}
	if total != 1000 {
		t.Fatalf("total = %v, want %v", total, 1000)
	}

	_, err = resolveSplits(SplitPercent, 1000, makeInputs(5000, 5001))
	if err == nil {
		t.Fatalf("err: expected an error, got nil")
	}
}

func TestResolveSplitsShares(t *testing.T) {
	in := makeInputs(1, 2, 3)
	out, err := resolveSplits(SplitShares, 600, in)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out[0].ShareCents != 100 {
		t.Fatalf("out[0].ShareCents = %v, want %v", out[0].ShareCents, 100)
	}
	if out[1].ShareCents != 200 {
		t.Fatalf("out[1].ShareCents = %v, want %v", out[1].ShareCents, 200)
	}
	if out[2].ShareCents != 300 {
		t.Fatalf("out[2].ShareCents = %v, want %v", out[2].ShareCents, 300)
	}

	// With rounding: 100 cents, 3 shares -> 33,33,33 + rem 1 on first
	in2 := makeInputs(1, 1, 1)
	out2, err := resolveSplits(SplitShares, 100, in2)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var total int64
	for _, s := range out2 {
		total += s.ShareCents
	}
	if total != 100 {
		t.Fatalf("total = %v, want %v", total, 100)
	}

	_ = sum // silence unused
}

func TestResolveSplitsDuplicateUser(t *testing.T) {
	id := uuid.New()
	_, err := resolveSplits(SplitEqual, 100, []SplitInput{{UserID: id}, {UserID: id}})
	if err == nil {
		t.Fatalf("err: expected an error, got nil")
	}
}

func TestDefaultOccurredAtAnchorsNoonUTC(t *testing.T) {
	got := defaultOccurredAt()
	now := time.Now().UTC()
	if got, want := got.Year(), now.Year(); got != want {
		t.Fatalf("got.Year() = %v, want %v", got, want)
	}
	if got, want := got.Month(), now.Month(); got != want {
		t.Fatalf("got.Month() = %v, want %v", got, want)
	}
	if got, want := got.Day(), now.Day(); got != want {
		t.Fatalf("got.Day() = %v, want %v", got, want)
	}
	if got := got.Hour(); got != 12 {
		t.Fatalf("got.Hour() = %v, want %v", got, 12)
	}
	if got := got.Minute(); got != 0 {
		t.Fatalf("got.Minute() = %v, want %v", got, 0)
	}
	if got := got.Second(); got != 0 {
		t.Fatalf("got.Second() = %v, want %v", got, 0)
	}
	if got := got.Location(); !reflect.DeepEqual(got, time.UTC) {
		t.Fatalf("got.Location() = %v, want %v", got, time.UTC)
	}
}
