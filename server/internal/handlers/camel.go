package handlers

import "strings"

// camelCase maps a snake_case name stored in the DB (audit metadata keys,
// expense revision fields) to the API's camelCase wire name.
func camelCase(s string) string {
	parts := strings.Split(s, "_")
	for i := 1; i < len(parts); i++ {
		if p := parts[i]; p != "" {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, "")
}

// camelKeys rewrites the keys of decoded JSON objects to camelCase, recursively.
func camelKeys(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			out[camelCase(k)] = camelKeys(val)
		}
		return out
	case []any:
		for i, val := range t {
			t[i] = camelKeys(val)
		}
		return t
	default:
		return v
	}
}
