package service

import (
	"strings"
	"testing"
)

func TestRenderRecurringRun(t *testing.T) {
	full := TemplateVars{
		DisplayName: "Alice",
		GroupName:   "House",
		Description: "Internet",
		Amount:      "10.00 EUR",
		PayerName:   "Bob",
		Share:       "5.00 EUR",
		Date:        "2026-12-10",
		WebOrigin:   "https://split.example.com/",
		LinkPath:    "/groups/abc",
	}
	subject, body := RenderRecurringRun(full)
	if subject != "New recurring expense in House" {
		t.Fatalf("subject = %q, want %q", subject, "New recurring expense in House")
	}
	for _, want := range []string{
		"Hi Alice,",
		"    Internet\n",
		"    Total: 10.00 EUR\n",
		"    Paid by: Bob\n",
		"    Date: 2026-12-10\n",
		"    Your share: 5.00 EUR\n",
		// Trailing slash on the origin is trimmed, no double slash.
		"Open the group: https://split.example.com/groups/abc\n",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("body = %q, want it to contain %v", body, want)
		}
	}

	// Not in the split, no origin, no payer/date: optional lines drop out.
	_, body = RenderRecurringRun(TemplateVars{GroupName: "House", Description: "Internet", Amount: "10.00 EUR", LinkPath: "/groups/abc"})
	if !strings.Contains(body, "You are not part of this split.") {
		t.Fatalf("body = %q, want it to contain %v", body, "You are not part of this split.")
	}
	if !strings.Contains(body, "Hi there,") {
		t.Fatalf("body = %q, want it to contain %v", body, "Hi there,")
	}
	for _, absent := range []string{"Your share:", "Paid by:", "Date:", "Open the group:"} {
		if strings.Contains(body, absent) {
			t.Fatalf("body = %q, want it not to contain %v", body, absent)
		}
	}
}
