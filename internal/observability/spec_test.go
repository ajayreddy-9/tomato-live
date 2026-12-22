package observability

import (
	"github.com/getkin/kin-openapi/openapi3"
	"testing"
)

func TestSpec(t *testing.T) {
	d, err := openapi3.NewLoader().LoadFromData(spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Validate(t.Context()); err != nil {
		t.Fatal(err)
	}
}
