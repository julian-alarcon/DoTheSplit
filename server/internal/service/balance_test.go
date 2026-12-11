package service

import (
	"testing"
	"uuid"

	"github.com/julian-alarcon/dothesplit/server/internal/repo"
)

func TestSimplifyTwoWay(t *testing.T) {
	a := uuid.New()
	b := uuid.New()
	debts := Simplify([]repo.NetBalance{
		{UserID: a, NetCents: 100},
		{UserID: b, NetCents: -100},
	})
	if len(debts) != 1 {
		t.Fatalf("len(debts) = %d, want %d", len(debts), 1)
	}
	if debts[0].FromUserID != b {
		t.Fatalf("debts[0].FromUserID = %v, want %v", debts[0].FromUserID, b)
	}
	if debts[0].ToUserID != a {
		t.Fatalf("debts[0].ToUserID = %v, want %v", debts[0].ToUserID, a)
	}
	if debts[0].AmountCents != 100 {
		t.Fatalf("debts[0].AmountCents = %v, want %v", debts[0].AmountCents, 100)
	}
}

func TestSimplifyChain(t *testing.T) {
	// A is owed 100, B is owed 50, C owes 150.
	a := uuid.New()
	b := uuid.New()
	c := uuid.New()
	debts := Simplify([]repo.NetBalance{
		{UserID: a, NetCents: 100},
		{UserID: b, NetCents: 50},
		{UserID: c, NetCents: -150},
	})
	// Expect two transfers from C: one to A for 100 and one to B for 50.
	if len(debts) != 2 {
		t.Fatalf("len(debts) = %d, want %d", len(debts), 2)
	}
	var total int64
	for _, d := range debts {
		if d.FromUserID != c {
			t.Fatalf("d.FromUserID = %v, want %v", d.FromUserID, c)
		}
		total += d.AmountCents
	}
	if total != 150 {
		t.Fatalf("total = %v, want %v", total, 150)
	}
}

func TestSimplifyAllSettled(t *testing.T) {
	if got := Simplify([]repo.NetBalance{
		{UserID: uuid.New(), NetCents: 0},
		{UserID: uuid.New(), NetCents: 0},
	}); len(got) != 0 {
		t.Fatalf("Simplify([]repo.NetBalance{ {UserID: uuid.New(), NetCents: 0}, {UserID: uuid.New(), NetCents: 0}, }) = %v, want empty", got)
	}
}
