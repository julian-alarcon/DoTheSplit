package server_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/julian-alarcon/dothesplit/server/internal/apigen"
	"github.com/pb33f/libopenapi"
	"github.com/pb33f/libopenapi/datamodel/high/base"
)

// TestOpenAPIRequestBounds is the CI gate for input bounds: every request
// parameter and request-body field in docs/openapi.yaml must be bounded, and the
// request validator enforces those bounds at runtime.
//   - string: maxLength, an enum/const, or a fixed-shape format (uuid, dates)
//   - integer: a format plus minimum and maximum, or an enum
//   - array: maxItems
func TestOpenAPIRequestBounds(t *testing.T) {
	doc, err := libopenapi.NewDocument(apigen.Spec)
	if err != nil {
		t.Fatalf("parse spec: %v", err)
	}
	model, err := doc.BuildV3Model()
	if err != nil {
		t.Fatalf("build model: %v", err)
	}
	var problems []string
	for path, item := range model.Model.Paths.PathItems.FromOldest() {
		for method, op := range item.GetOperations().FromOldest() {
			where := fmt.Sprintf("%s %s", method, path)
			for _, p := range slices.Concat(item.Parameters, op.Parameters) {
				problems = checkBounds(p.Schema, where+" ?"+p.Name, problems)
			}
			if op.RequestBody != nil {
				for _, mt := range op.RequestBody.Content.FromOldest() {
					problems = checkBounds(mt.Schema, where+" body", problems)
				}
			}
		}
	}
	for _, p := range problems {
		t.Errorf("unbounded request input: %s", p)
	}
}

var fixedFormats = []string{"uuid", "date-time", "date"}

func checkBounds(proxy *base.SchemaProxy, where string, problems []string) []string {
	if proxy == nil {
		return problems
	}
	s := proxy.Schema()
	if s == nil {
		return problems
	}
	for _, sub := range slices.Concat(s.AllOf, s.OneOf, s.AnyOf) {
		problems = checkBounds(sub, where, problems)
	}
	bounded := len(s.Enum) > 0 || s.Const != nil
	switch {
	case slices.Contains(s.Type, "string"):
		if !bounded && s.MaxLength == nil && !slices.Contains(fixedFormats, s.Format) {
			problems = append(problems, where+": string without maxLength")
		}
	case slices.Contains(s.Type, "integer"):
		if !bounded && (s.Format == "" || s.Minimum == nil || s.Maximum == nil) {
			problems = append(problems, where+": integer without format, minimum and maximum")
		}
	case slices.Contains(s.Type, "array"):
		if s.MaxItems == nil {
			problems = append(problems, where+": array without maxItems")
		}
		if s.Items != nil && s.Items.IsA() {
			problems = checkBounds(s.Items.A, where+"[]", problems)
		}
	}
	if s.Properties != nil {
		for name, prop := range s.Properties.FromOldest() {
			problems = checkBounds(prop, where+"."+name, problems)
		}
	}
	if s.AdditionalProperties != nil && s.AdditionalProperties.IsA() {
		problems = checkBounds(s.AdditionalProperties.A, where+".*", problems)
	}
	return problems
}
