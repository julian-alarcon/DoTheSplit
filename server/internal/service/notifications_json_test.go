package service

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/julian-alarcon/dothesplit/server/internal/jsonx"
)

// TestNotificationPrefsStoredShape pins the stored blob: off flags are omitted
// (omitzero; under json/v2 omitempty would no longer drop false).
func TestNotificationPrefsStoredShape(t *testing.T) {
	b, err := jsonx.Marshal(NotificationPrefs{})
	require.NoError(t, err)
	require.Equal(t, `{}`, string(b))

	b, err = jsonx.Marshal(NotificationPrefs{NotifySettlement: true})
	require.NoError(t, err)
	require.Equal(t, `{"notify_settlement":true}`, string(b))
}
