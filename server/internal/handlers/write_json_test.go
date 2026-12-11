package handlers

import (
	"net/http/httptest"
	"strings"
	"testing"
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
	if got := rec.Body.String(); got != `{"items":[],"meta":{"a":2,"m":3,"z":1},"name":"<b>&</b>"}` {
		t.Fatalf("rec.Body.String() = %q, want %q", got, `{"items":[],"meta":{"a":2,"m":3,"z":1},"name":"<b>&</b>"}`)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Fatalf(`rec.Header().Get("Content-Type") = %q, want %q`, got, "application/json; charset=utf-8")
	}

	rec = httptest.NewRecorder()
	writeJSON(rec, 200, resp{Name: "caf\xe9"})
	if got := rec.Body.String(); !strings.Contains(got, `"name":"caf�"`) {
		t.Fatalf("rec.Body.String() = %q, want it to contain %v", got, `"name":"caf�"`)
	}
}
