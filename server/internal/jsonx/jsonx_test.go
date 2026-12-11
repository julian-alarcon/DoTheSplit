package jsonx

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestMarshalPolicy pins the output options every response and stored blob gets.
func TestMarshalPolicy(t *testing.T) {
	type resp struct {
		Items []string       `json:"items"`
		Meta  map[string]int `json:"meta"`
		Name  string         `json:"name"`
	}

	// Nil slices are [] (the spec says arrays, never null); maps are sorted.
	b, err := Marshal(resp{Meta: map[string]int{"z": 1, "a": 2, "m": 3}, Name: "<b>&</b>"})
	require.NoError(t, err)
	require.Equal(t, `{"items":[],"meta":{"a":2,"m":3,"z":1},"name":"<b>&</b>"}`, string(b))

	// Legacy invalid UTF-8 is replaced, not a 500.
	b, err = Marshal(resp{Name: "caf\xe9"})
	require.NoError(t, err)
	require.Contains(t, string(b), "caf�")

	var buf bytes.Buffer
	require.NoError(t, MarshalWrite(&buf, map[string]int{"b": 1, "a": 2}))
	require.Equal(t, `{"a":2,"b":1}`, buf.String())
}

// TestUnmarshalIsCaseSensitive documents the v2 default for stored JSON.
func TestUnmarshalIsCaseSensitive(t *testing.T) {
	var v struct {
		UserID string `json:"user_id"`
	}
	require.NoError(t, Unmarshal([]byte(`{"USER_ID":"x"}`), &v))
	require.Empty(t, v.UserID)
	require.NoError(t, Unmarshal([]byte(`{"user_id":"x"}`), &v))
	require.Equal(t, "x", v.UserID)
}
