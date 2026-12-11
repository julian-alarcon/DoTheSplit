// Package apigen holds code generated from docs/openapi.yaml by oapi-codegen.
package apigen

import _ "embed"

//go:generate go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen -config config.yaml ../../../docs/openapi.yaml
//go:generate cp ../../../docs/openapi.yaml openapi.yaml

// Spec is docs/openapi.yaml, copied here by go generate (go:embed can't reach
// outside the module). The request validator and the contract tests read it.
//
//go:embed openapi.yaml
var Spec []byte
