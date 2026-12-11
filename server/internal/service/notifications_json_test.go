package service

import (
	jsonv2 "encoding/json/v2"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestNotificationPrefsStoredShape pins the stored blob: off flags are omitted
// (omitzero; under json/v2 omitempty would no longer drop false).
func TestNotificationPrefsStoredShape(t *testing.T) {
	b, err := jsonv2.Marshal(NotificationPrefs{})
	require.NoError(t, err)
	require.Equal(t, `{}`, string(b))

	b, err = jsonv2.Marshal(NotificationPrefs{NotifySettlement: true})
	require.NoError(t, err)
	require.Equal(t, `{"notify_settlement":true}`, string(b))
}
