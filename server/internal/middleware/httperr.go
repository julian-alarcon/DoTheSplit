package middleware

import (
	jsonv2 "encoding/json/v2"
	"net/http"
)

// writeJSONError emits the same {code,message} error envelope the handlers use.
// It lives here because middleware can't import the handlers package (that would
// be a cycle), yet needs to reject requests with an identical body shape.
func writeJSONError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = jsonv2.MarshalWrite(w, struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}{Code: code, Message: message})
}
