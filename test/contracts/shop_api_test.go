package contracts_test

import (
	"slices"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
)

var cardFieldNames = []string{"card", "card_number", "number", "pan", "cvv", "cvc", "expiry"}

// walk reports the path of every property named like a card field, in a schema and everything under it.
func walk(ref *openapi3.SchemaRef, path string, seen map[*openapi3.Schema]bool, found *[]string) {
	if ref == nil || ref.Value == nil || seen[ref.Value] {
		return
	}
	seen[ref.Value] = true
	s := ref.Value
	for name, prop := range s.Properties {
		if slices.Contains(cardFieldNames, name) {
			*found = append(*found, path+"."+name)
		}
		walk(prop, path+"."+name, seen, found)
	}
	walk(s.Items, path+"[]", seen, found)
	if s.AdditionalProperties.Schema != nil {
		walk(s.AdditionalProperties.Schema, path+".*", seen, found)
	}
	for _, group := range []openapi3.SchemaRefs{s.AllOf, s.AnyOf, s.OneOf} {
		for _, member := range group {
			walk(member, path, seen, found)
		}
	}
}

func TestP3_ShopAPISchemaHasNoCardField(t *testing.T) {
	doc, err := openapi3.NewLoader().LoadFromFile("../../internal/api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[*openapi3.Schema]bool{}
	var found []string
	for name, schema := range doc.Components.Schemas {
		walk(schema, name, seen, &found)
	}
	for path, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			if op.RequestBody != nil && op.RequestBody.Value != nil {
				for _, media := range op.RequestBody.Value.Content {
					walk(media.Schema, method+" "+path, seen, &found)
				}
			}
		}
	}
	if len(seen) < 5 {
		t.Fatalf("walked only %d schemas, the walk is not reaching the document", len(seen))
	}
	if len(found) > 0 {
		t.Fatalf("the shop's own API names a card field: %v", found)
	}
}

// Proves the walk finds a card field, also one buried under an array.
func TestP3_WalkFindsABuriedCardField(t *testing.T) {
	var s openapi3.Schema
	if err := s.UnmarshalJSON([]byte(`{"type":"object","properties":{"payment":{"type":"array","items":{"type":"object","properties":{"number":{"type":"string"}}}}}}`)); err != nil {
		t.Fatal(err)
	}
	var found []string
	walk(&openapi3.SchemaRef{Value: &s}, "body", map[*openapi3.Schema]bool{}, &found)
	if len(found) != 1 || found[0] != "body.payment[].number" {
		t.Fatalf("found %v", found)
	}
}
