package acp

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

type validator struct {
	text   string
	schema *jsonschema.Schema
}

func compile(path string) (*validator, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource(abs, doc); err != nil {
		return nil, err
	}
	schema, err := c.Compile(abs)
	if err != nil {
		return nil, err
	}
	return &validator{text: string(data), schema: schema}, nil
}

// Модели заворачивают JSON в ```json и без просьбы.
func (v *validator) check(answer string) (string, error) {
	text := strings.TrimSpace(answer)
	if inner, ok := strings.CutPrefix(text, "```"); ok {
		if _, body, found := strings.Cut(inner, "\n"); found {
			text = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(body), "```"))
		}
	}
	doc, err := jsonschema.UnmarshalJSON(strings.NewReader(text))
	if err != nil {
		return "", err
	}
	if err := v.schema.Validate(doc); err != nil {
		return "", err
	}
	return text, nil
}
