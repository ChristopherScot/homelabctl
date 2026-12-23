package config

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
	"gopkg.in/yaml.v3"
)

// Compile the embedded schema once. A broken schema fails package
// initialisation, including in tests.
var compiled = mustCompileSchema()

func mustCompileSchema() *jsonschema.Schema {
	doc, err := jsonschema.UnmarshalJSON(strings.NewReader(Schema))
	if err != nil {
		panic(fmt.Sprintf("config.Schema is not valid JSON: %v", err))
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource(schemaFile, doc); err != nil {
		panic(fmt.Sprintf("config.Schema: %v", err))
	}
	s, err := c.Compile(schemaFile)
	if err != nil {
		panic(fmt.Sprintf("config.Schema does not compile: %v", err))
	}
	return s
}

const schemaFile = "config.schema.json"

// LocalizedString needs a non-nil printer even for English messages.
var printer = message.NewPrinter(language.English)

// validateAgainstSchema checks the YAML before decoding into Config would lose
// the distinction between zero and an omitted field. [Config.Validate] checks
// relationships between fields after defaulting.
func validateAgainstSchema(b []byte) error {
	var doc any
	if err := yaml.Unmarshal(b, &doc); err != nil {
		// Let the decoder in Load report malformed YAML with its
		// location.
		return nil
	}
	if doc == nil {
		// For empty input, Validate lists the missing fields by name.
		return nil
	}

	err := compiled.Validate(doc)
	if err == nil {
		return nil
	}
	var ve *jsonschema.ValidationError
	if !errors.As(err, &ve) {
		return err
	}
	return fmt.Errorf("invalid config:\n%s", strings.Join(schemaProblems(ve), "\n"))
}

// clarifyBound spells out inclusive bounds so an error like "want 1" cannot
// read as a requirement for one replica.
func clarifyBound(msg string) string {
	switch {
	case strings.HasPrefix(msg, "minimum: "):
		return strings.Replace(msg, ", want ", ", want at least ", 1)
	case strings.HasPrefix(msg, "maximum: "):
		return strings.Replace(msg, ", want ", ", want at most ", 1)
	}
	return msg
}

// schemaProblems returns one sorted list of messages from the leaves of the
// validation tree.
func schemaProblems(ve *jsonschema.ValidationError) []string {
	var out []string
	var walk func(*jsonschema.ValidationError)
	walk = func(e *jsonschema.ValidationError) {
		if len(e.Causes) == 0 {
			loc := e.InstanceLocation
			where := strings.TrimPrefix(strings.Join(loc, "."), ".")
			if where == "" {
				where = "config"
			}
			out = append(out, fmt.Sprintf("  - %s: %s", where,
				clarifyBound(e.ErrorKind.LocalizedString(printer))))
			return
		}
		for _, c := range e.Causes {
			walk(c)
		}
	}
	walk(ve)
	sort.Strings(out)
	return out
}
