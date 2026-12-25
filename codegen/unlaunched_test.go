package main

import (
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/heygen-com/heygen-cli/gen"
	"github.com/heygen-com/heygen-cli/internal/command"
)

// unlaunchedIn returns the places in spec where a user could read an unlaunched name.
func unlaunchedIn(spec *command.Spec) []string {
	texts := map[string]string{
		"summary": spec.Summary, "description": spec.Description,
		"request schema": spec.RequestSchema, "response schema": spec.ResponseSchema,
		"examples": strings.Join(spec.Examples, "\n"),
	}
	for _, flag := range spec.Flags {
		texts["--"+flag.Name] = flag.Help + " " + strings.Join(flag.Enum, " ")
	}
	var found []string
	for where, text := range texts {
		for _, name := range unlaunchedNames {
			if strings.Contains(text, name) {
				found = append(found, where+": "+name)
			}
		}
	}
	return found
}

func TestGeneratedCommandsOmitUnlaunchedNames(t *testing.T) {
	for group, specs := range gen.Groups {
		for _, spec := range specs {
			for _, found := range unlaunchedIn(spec) {
				t.Errorf("%s %s shows an unlaunched name in its %s", group, spec.Name, found)
			}
		}
	}
}

func TestGroupEndpoints_OmitsUnlaunchedNames(t *testing.T) {
	names := []any{"avatar_video.success"}
	for _, name := range unlaunchedNames {
		names = append(names, name)
	}
	mention := "Omit it to receive all events; list alert.triggered to receive alerts."
	events := openapi3.NewArraySchema().WithItems(openapi3.NewStringSchema().WithEnum(names...))
	events.Description = mention
	body := openapi3.NewObjectSchema().WithProperty("events", events)
	param := openapi3.NewQueryParameter("event_type").WithSchema(openapi3.NewStringSchema().WithEnum(names...))
	param.Description = mention
	ok := openapi3.NewResponse().WithDescription("ok").WithJSONSchema(body)
	op := &openapi3.Operation{
		Tags: []string{"Webhooks"}, Summary: mention, Description: mention,
		Parameters:  openapi3.Parameters{{Value: param}},
		RequestBody: &openapi3.RequestBodyRef{Value: openapi3.NewRequestBody().WithJSONSchema(body)},
		Responses:   openapi3.NewResponses(openapi3.WithStatus(200, &openapi3.ResponseRef{Value: ok})),
	}
	doc := &openapi3.T{Paths: openapi3.NewPaths(openapi3.WithPath("/v3/webhooks/endpoints", &openapi3.PathItem{Post: op}))}

	groups, _, err := GroupEndpoints(doc, Examples{})
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, specs := range groups {
		for _, spec := range specs {
			for _, found := range unlaunchedIn(spec) {
				t.Errorf("unlaunched name in %s", found)
			}
			if !strings.Contains(spec.RequestSchema, "avatar_video.success") || !strings.Contains(spec.ResponseSchema, "avatar_video.success") {
				t.Error("the launched event is missing from a schema")
			}
			for _, flag := range spec.Flags {
				checked++
				if len(flag.Enum) != 1 || flag.Enum[0] != "avatar_video.success" {
					t.Errorf("--%s values = %v, want only the launched event", flag.Name, flag.Enum)
				}
				if flag.Help != "Omit it to receive all events." {
					t.Errorf("--%s help = %q", flag.Name, flag.Help)
				}
			}
		}
	}
	if checked != 2 {
		t.Errorf("checked %d flags, want 2", checked)
	}
}

func TestLaunchedText(t *testing.T) {
	tests := map[string]string{
		"Null means all; alert.triggered is sent only when listed.": "Null means all.",
		"List alert.triggered to get alerts. Null means all.":       "Null means all.",
		"First. Sends `video_edit.success` or `video_edit.fail`.":   "First.",
		"First. Sends video_edit.fail; then stops. Last.":           "First; then stops. Last.",
		"Only alert.triggered":                                      "",
		"No unlaunched name; as is.":                                "No unlaunched name; as is.",
	}
	for in, want := range tests {
		if got := launchedText(in); got != want {
			t.Errorf("launchedText(%q) = %q, want %q", in, got, want)
		}
	}
}
