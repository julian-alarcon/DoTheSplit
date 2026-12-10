package service

import (
	"testing"

	"github.com/stretchr/testify/require"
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
	require.Equal(t, "New recurring expense in House", subject)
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
		require.Contains(t, body, want)
	}

	// Not in the split, no origin, no payer/date: optional lines drop out.
	_, body = RenderRecurringRun(TemplateVars{GroupName: "House", Description: "Internet", Amount: "10.00 EUR", LinkPath: "/groups/abc"})
	require.Contains(t, body, "You are not part of this split.")
	require.Contains(t, body, "Hi there,")
	for _, absent := range []string{"Your share:", "Paid by:", "Date:", "Open the group:"} {
		require.NotContains(t, body, absent)
	}
}
