package handlers

import (
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestWriteJSONPolicy pins the response encoding: nil slices are [] (the spec
// says arrays, never null), map keys are sorted, and legacy invalid UTF-8 is
// replaced instead of failing the response.
func TestWriteJSONPolicy(t *testing.T) {
	type resp struct {
		Items []string       `json:"items"`
		Meta  map[string]int `json:"meta"`
		Name  string         `json:"name"`
	}
	rec := httptest.NewRecorder()
	writeJSON(rec, 200, resp{Meta: map[string]int{"z": 1, "a": 2, "m": 3}, Name: "<b>&</b>"})
	require.Equal(t, `{"items":[],"meta":{"a":2,"m":3,"z":1},"name":"<b>&</b>"}`, rec.Body.String())
	require.Equal(t, "application/json; charset=utf-8", rec.Header().Get("Content-Type"))

	rec = httptest.NewRecorder()
	writeJSON(rec, 200, resp{Name: "caf\xe9"})
	require.Contains(t, rec.Body.String(), `"name":"caf�"`)
}
