// Package jsonx is the app's single JSON policy, built on encoding/json/v2.
//
//   - Marshal / MarshalWrite: stable map key order, and invalid UTF-8 in
//     legacy data becomes U+FFFD instead of failing the whole response.
//   - Unmarshal: v2 defaults, for JSON this app wrote itself (DB columns,
//     pg_notify payloads). Field names match case-sensitively.
//
// Request bodies are not decoded here: use handlers.bindStrictJSON, which also
// rejects unknown fields.
package jsonx

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"io"
)

var marshalOpts = jsonv2.JoinOptions(
	jsonv2.Deterministic(true),
	jsontext.AllowInvalidUTF8(true),
)

// Marshal encodes v with the app's output options.
func Marshal(v any) ([]byte, error) { return jsonv2.Marshal(v, marshalOpts) }

// MarshalWrite encodes v straight to w with the app's output options.
func MarshalWrite(w io.Writer, v any) error { return jsonv2.MarshalWrite(w, v, marshalOpts) }

// Unmarshal decodes trusted, app-written JSON into v.
func Unmarshal(data []byte, v any) error { return jsonv2.Unmarshal(data, v) }
