package main

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/heygen-com/heygen-cli/internal/command"
	"github.com/iancoleman/strcase"
	"github.com/jinzhu/inflection"
)

// GroupEndpoints converts an OpenAPI document into CLI command definitions.
//
// The naming algorithm derives the command hierarchy from the URL path:
//
//  1. Group name from OpenAPI tag: lowercase, spaces→hyphens, singularize.
//     "Video Translate" → "video-translate", "Avatars" → "avatar"
//
//  2. Parse path segments after the version prefix and group root.
//     Literal segments become sub-groups; {param} segments become positional args.
//
//  3. Append a terminal verb from the HTTP method (GET→list/get, POST→create,
//     DELETE→delete, PATCH/PUT→update). This ensures every command ends with
//     an action — an agent can construct commands by combining resource + verb.
//
//  4. Exception: endpoints marked x-cli-action: true in the spec skip the
//     terminal verb. The last path segment IS the verb (e.g., /stop, /rotate-secret).
//     Without x-cli-action, /stop would produce "stop create" — nonsensical.
//
// Automation: group name, command name, flags, args, pagination, multipart,
// and body encoding are all derived automatically. The only manual inputs are:
//   - x-cli-visible in the spec (15 v1/v2 endpoints, set by API team)
//   - x-cli-action in the spec (3 action endpoints, set by API team)
//   - examples.yaml in the CLI repo (curated usage examples for every command)
//
// Common case — standard CRUD:
//
//	GET /v3/videos/{video_id}
//	  → group: "video" (from tag "Videos")
//	  → remaining segments: [{video_id}]
//	  → {video_id} is a param → positional arg
//	  → last segment is param → terminal verb from GET → "get"
//	  → result: heygen video get <video-id>
//
// Edge case — nested sub-resource with action:
//
//	POST /v3/webhooks/endpoints/{endpoint_id}/rotate-secret  [x-cli-action: true]
//	  → group: "webhook" (from tag "Webhooks")
//	  → remaining segments: [endpoints, {endpoint_id}, rotate-secret]
//	  → endpoints → sub-group, {endpoint_id} → arg, rotate-secret → literal
//	  → x-cli-action: true → no terminal verb appended
//	  → result: heygen webhook endpoints rotate-secret <endpoint-id>
//
// GroupDescriptions maps group name → description from the OpenAPI tag.
// Used by the builder for group command help text.
type GroupDescriptions map[string]string

// versionSegment enforces that the leading path segment naming skips really is a
// version. buildSpec drops segment 0 unconditionally; this is what makes that safe.
var versionSegment = regexp.MustCompile(`^v\d+$`)

var descriptionOverrides = GroupDescriptions{
	"voice":   "Create speech audio and manage voices",
	"webhook": "Create, list, and manage webhook endpoints and events",
}

// nameOverrides maps "METHOD /path" to a custom command name.
//
// Reach for this only when the derived *verb* is semantically wrong, i.e. the
// HTTP method doesn't mean what it usually means for this endpoint. Telling two
// resources in one group apart is not a reason: buildSpec keeps the path root
// as a sub-group when a group spans several resources, so those name themselves.
var nameOverrides = map[string]string{
	// POST /v3/video-agents/{session_id} sends a message to an existing session,
	// not "create". Without this, it conflicts with POST /v3/video-agents (create).
	"POST /v3/video-agents/{session_id}": "send",
	// GET /v3/video-agents/{session_id}/videos returns a list of videos, not a
	// single resource. The default heuristic sees {session_id} and uses "get".
	"GET /v3/video-agents/{session_id}/videos": "list",
	// POST /v3/templates/{template_id} generates a video FROM an existing
	// template (EF handler: template_generate); it does not create a template.
	// The default POST→"create" verb is misleading — there is no create-template
	// endpoint in the API (templates are authored in the HeyGen app), so "create"
	// would imply a capability that doesn't exist.
	"POST /v3/templates/{template_id}": "generate",
	// POST /v3/videos/{video_id} edits an existing video's scenes and re-renders
	// it under the same id; it does not create a video. Without this, it
	// conflicts with POST /v3/videos (create).
	"POST /v3/videos/{video_id}": "edit",
}

// groupPrimaryRoots pins the path root that restates a group, for the groups
// where the OpenAPI tag and the path noun are different words and normalizing
// the root therefore can't recognize it.
//
// One entry per irregular group, not per endpoint, and it does not change as
// endpoints are added — that stability is the point. A group absent here has
// its primary root derived by normalization (see isPrimaryRoot); add an entry
// only when a group's own root is wrongly kept as a sub-group.
//
// An umbrella group whose tag spans several resources ("brand" over
// /v3/brand-kits and /v3/brand-glossaries) correctly has NO primary root — every
// root becomes a sub-group and the resources name themselves. Don't add an entry
// to force one.
var groupPrimaryRoots = map[string]string{
	// Tag "Video Translate" → group "video-translate", but the paths are
	// /v3/video-translations, which normalizes to "video-translation".
	"video-translate": "video-translations",
}

// groupOverrides reassigns an endpoint to a different CLI group than its
// OpenAPI tag would otherwise produce. Keyed by "METHOD /path".
//
// Resource-specific batch/status endpoints get their own OpenAPI tag
// ("Batches", "Asset Batches", "Lipsync Batches", "Video Translation Batches"),
// which would land them in standalone groups that double the noun
// ("heygen lipsync-batch batches create") and split them off from the
// single-item commands they belong with. Fold each into its resource group
// instead, so batches read as a sub-command of the resource
// ("heygen video batches create", "heygen lipsync batches create") — matching
// the path and the existing single-item naming in each group (e.g.
// "heygen asset direct-uploads create" already sits next to its batch form).
// The derived names need no nameOverride: the path segments after the resource
// root produce the right sub-command names on their own. Drop an entry if the
// spec re-tags that endpoint into the resource's own tag; codegen then follows
// the tag automatically.
var groupOverrides = map[string]string{
	"POST /v3/videos/batches":           "video",
	"GET /v3/videos/batches/{batch_id}": "video",
	"GET /v3/videos/statuses":           "video",

	"POST /v3/video-translations/batches":           "video-translate",
	"GET /v3/video-translations/batches/{batch_id}": "video-translate",
	"GET /v3/video-translations/statuses":           "video-translate",
	"POST /v3/lipsyncs/batches":                     "lipsync",
	"GET /v3/lipsyncs/batches/{batch_id}":           "lipsync",
	"GET /v3/lipsyncs/statuses":                     "lipsync",
	"POST /v3/assets/direct-uploads/batches":        "asset",
	"POST /v3/assets/complete/batches":              "asset",
	"GET /v3/assets/batches/{batch_id}":             "asset",
	"GET /v3/assets/statuses":                       "asset",
}

func GroupEndpoints(doc *openapi3.T, examples Examples) (command.Groups, GroupDescriptions, error) {
	groups := make(command.Groups)
	descriptions := make(GroupDescriptions)

	// Collect tag descriptions from the spec's top-level tags array
	for _, tag := range doc.Tags {
		groupName := deriveGroupName(tag.Name)
		if override, ok := descriptionOverrides[groupName]; ok {
			descriptions[groupName] = override
			continue
		}
		if tag.Description != "" {
			descriptions[groupName] = tag.Description
		}
	}

	for _, path := range sortedMapKeys(doc.Paths.Map()) {
		pathItem := doc.Paths.Find(path)
		if pathItem == nil {
			continue
		}
		for _, method := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
			op := pathItem.GetOperation(method)
			if op == nil || !isCliVisible(op) {
				continue
			}

			groupName := resolveGroupName(path, method, op)
			// Naming assumes /<version>/<resource>/...: segment 0 is the version and
			// segment 1 is a literal resource root. None of these violations collides
			// with anything, so each would otherwise ship as a quietly wrong name — a
			// missing resource segment collapses the command to a bare verb, an
			// unrecognized prefix rides along as a sub-group on every command in the
			// spec, and a {param} root is the one shape where buildSpec's reconcile
			// and validateRootSubGroups would disagree about what the root even is.
			segments := pathSegments(path)
			if len(segments) < 2 {
				return nil, nil, fmt.Errorf("path %q has no resource segment after the version prefix", path)
			}
			if !versionSegment.MatchString(segments[0]) {
				return nil, nil, fmt.Errorf(
					"path %q does not begin with a version segment (got %q): teach buildSpec the new prefix shape instead of letting every command inherit it as a sub-group",
					path, segments[0])
			}
			if strings.HasPrefix(segments[1], "{") {
				return nil, nil, fmt.Errorf(
					"path %q has a parameter (%q) where the resource root belongs: the command would be a bare verb naming no resource",
					path, segments[1])
			}
			spec := buildSpec(path, method, op, pathItem, groupName, examples)
			groups[groupName] = append(groups[groupName], spec)
		}
	}

	// Sort commands within each group for deterministic output
	for _, specs := range groups {
		slices.SortFunc(specs, func(a, b *command.Spec) int {
			return strings.Compare(a.Name, b.Name)
		})
	}

	if err := validateRootSubGroups(groups); err != nil {
		return nil, nil, err
	}

	if err := validateCommandNames(groups); err != nil {
		return nil, nil, err
	}

	if err := validateFlags(groups); err != nil {
		return nil, nil, err
	}

	if err := validateFlagNames(groups); err != nil {
		return nil, nil, err
	}

	return groups, descriptions, nil
}

// pathSegments splits an endpoint into its segments, version prefix first. The
// one place this parse lives: GroupEndpoints, buildSpec, and validateRootSubGroups
// all index the same way, and them drifting apart is what let a {param} root mean
// different things to the builder and the validator.
func pathSegments(path string) []string {
	return strings.Split(strings.Trim(path, "/"), "/")
}

// resolveGroupName maps an operation to its CLI group: the first OpenAPI tag,
// unless groupOverrides reassigns the endpoint.
func resolveGroupName(path, method string, op *openapi3.Operation) string {
	tag := "Other"
	if len(op.Tags) > 0 {
		tag = op.Tags[0]
	}
	if override, ok := groupOverrides[method+" "+path]; ok {
		return override
	}
	return deriveGroupName(tag)
}

// rootSubGroup returns the sub-group token a path root contributes to a command
// name: "" when the root is the group's own and is dropped, otherwise the root
// minus the group prefix so the noun doesn't double.
func rootSubGroup(groupName, root string) string {
	if isPrimaryRoot(groupName, root) {
		return ""
	}
	return strings.TrimPrefix(root, groupName+"-")
}

// validateRootSubGroups rejects a group where two distinct path roots produce the
// same sub-group token, which would present two REST resources as one.
//
// Both halves of the root transformation are many-to-one. Normalization maps
// "asset" and "assets" onto the same group, so both can look primary and both get
// dropped. Prefix trimming maps "brand-kits" and "kits" onto the same token. In
// either case the resources only collide, and so only fail loudly, when their
// terminal verbs happen to match; with a GET on one and a POST on the other the
// names differ and nothing catches it. Checking the mapping itself does.
// builderFlagName reports whether the builder registers flagName on this spec's
// command, in which case a spec parameter of the same name would panic pflag at
// tree construction rather than fail generation.
//
// Each case mirrors a guard in buildCobraCommand, so a parameter is rejected
// only where the clash is real: "force" is free on anything but a DELETE. The
// exception is --wait/--timeout, which the builder keys off poll_configs.go in
// cmd/heygen; codegen cannot see that table, so a parameter named for either
// one is left to fail loudly at runtime instead of being rejected here on a
// guess.
func builderFlagName(spec *command.Spec, flagName string) bool {
	switch flagName {
	case "help", "human", "headers":
		return true
	case "data":
		return spec.BodyEncoding == "json"
	case "force":
		return spec.Destructive
	case "request-schema":
		return spec.RequestSchema != ""
	case "response-schema":
		return spec.ResponseSchema != ""
	default:
		return false
	}
}

// validateFlags rejects spec shapes that would otherwise generate a command that
// misbehaves at runtime rather than failing the build.
//
// Header values are serialized by getFlagAsString, which handles every scalar
// type but falls through to GetString for a slice, so a string-slice header
// would register fine and then send an empty value. Comma-joined simple style is
// the real fix if a spec ever needs one; until then, failing names the gap
// instead of shipping a silent drop.
//
// A name collision is checked against both namespaces the command draws from:
// other spec parameters, and the flags the builder adds for that spec.
func validateFlags(groups command.Groups) error {
	for _, group := range sortedMapKeys(groups) {
		for _, spec := range groups[group] {
			seen := make(map[string]string, len(spec.Flags))
			for _, flag := range spec.Flags {
				if flag.Source == "header" && flag.Type == "string-slice" {
					return fmt.Errorf(
						"%s %s: header parameter %q generates a string-slice flag, but header values are serialized as a single string; add OpenAPI header serialization before using an array-typed header",
						group, spec.Name, flag.JSONName)
				}
				if builderFlagName(spec, flag.Name) {
					return fmt.Errorf(
						"%s %s: parameter %q becomes --%s, which the builder already registers on every command",
						group, spec.Name, flag.JSONName, flag.Name)
				}
				if prev, dup := seen[flag.Name]; dup {
					return fmt.Errorf(
						"%s %s: parameters %q and %q both become --%s: one would shadow the other",
						group, spec.Name, prev, flag.JSONName, flag.Name)
				}
				seen[flag.Name] = flag.JSONName
			}
		}
	}
	return nil
}

func validateRootSubGroups(groups command.Groups) error {
	for _, group := range slices.Sorted(maps.Keys(groups)) {
		owner := make(map[string]string) // sub-group token → the root that claimed it
		for _, spec := range groups[group] {
			root := pathSegments(spec.Endpoint)[1]
			sub := rootSubGroup(group, root)
			prev, seen := owner[sub]
			if !seen {
				owner[sub] = root
				continue
			}
			if prev == root {
				continue
			}
			a, b := min(prev, root), max(prev, root)
			if sub == "" {
				return fmt.Errorf(
					"group %q has two primary path roots (%q and %q): pin the group's own root in groupPrimaryRoots so the other becomes a sub-group",
					group, a, b)
			}
			return fmt.Errorf(
				"group %q maps path roots %q and %q onto the same sub-group %q: distinct resources would share a command prefix",
				group, a, b, sub)
		}
	}
	return nil
}

// isPrimaryRoot reports whether root is the one path root that restates
// groupName and is therefore dropped from command names.
//
// Deliberately a function of (group, root) alone — never of which other roots
// happen to exist. Deciding by comparing a group's endpoints against each other
// would make naming cardinality-dependent: the first endpoint to arrive under a
// second root would push the group off its "all roots agree" case and rename
// every command already in it, with no collision to fail the build.
func isPrimaryRoot(groupName, root string) bool {
	if pinned, ok := groupPrimaryRoots[groupName]; ok {
		return root == pinned
	}
	return deriveGroupName(root) == groupName
}

// buildSpec creates a command.Spec from an OpenAPI operation.
func buildSpec(
	path, method string,
	op *openapi3.Operation,
	pathItem *openapi3.PathItem,
	groupName string,
	examples Examples,
) *command.Spec {
	contentType := detectContentType(op)

	// Parse path segments after the version prefix, then reconcile the root
	// segment against the group.
	//
	// Usually the root restates the group ("/v3/videos" in group "video") and is
	// dropped, so the name is built from what follows. But a group is an OpenAPI
	// tag, not a path prefix, and one tag can span several resources: "Brand"
	// covers both /v3/brand-kits and /v3/brand-glossaries. There the root is the
	// only thing distinguishing them, so keep it as a sub-group, minus the group
	// prefix so the noun doesn't double ("brand-glossaries" → "glossaries",
	// giving "brand glossaries get" rather than "brand brand-glossaries get").
	//
	// Which root counts as the group's own is decided per (group, root) by
	// isPrimaryRoot, independently of what else the spec contains, so adding a
	// resource to a group never renames the commands already in it.
	segments := pathSegments(path)
	remaining := append([]string(nil), segments[1:]...)
	if !strings.HasPrefix(remaining[0], "{") {
		if sub := rootSubGroup(groupName, remaining[0]); sub == "" {
			remaining = remaining[1:]
		} else {
			remaining[0] = sub
		}
	}

	// Walk segments: literals → sub-groups, params → args
	var subGroups []string
	var args []command.ArgSpec
	for _, seg := range remaining {
		if strings.HasPrefix(seg, "{") {
			paramName := strings.Trim(seg, "{}")
			args = append(args, command.ArgSpec{
				Name:  strcase.ToKebab(paramName),
				Param: paramName,
			})
		} else {
			subGroups = append(subGroups, seg)
		}
	}

	spec := &command.Spec{
		Group:          groupName,
		Name:           deriveCommandName(path, method, subGroups, remaining, op),
		Summary:        launchedText(op.Summary),
		Description:    launchedText(op.Description),
		Endpoint:       path,
		Method:         method,
		Args:           args,
		Examples:       examples[method+" "+path],
		RequestSchema:  schemaJSON(bodySchemaRef(op, contentType)),
		ResponseSchema: schemaJSON(successResponseSchemaRef(op)),
		Deprecated:     op.Deprecated,
	}

	// Body encoding
	switch contentType {
	case "application/json":
		spec.BodyEncoding = "json"
	case "multipart/form-data":
		spec.BodyEncoding = "multipart"
	}

	// Pagination — only sets Paginated bool. The cursor field names and data
	// field are API conventions hardcoded in the client package.
	spec.Paginated = detectPagination(op, pathItem)
	spec.Destructive = method == "DELETE"

	// Flags from query and header params.
	for _, paramRef := range collectParams(pathItem, op) {
		param := paramRef.Value
		if param == nil || (param.In != "query" && param.In != "header") {
			continue
		}
		flag := command.FlagSpec{
			Name:       strcase.ToKebab(param.Name),
			Type:       schemaToFlagType(param.Schema),
			Help:       paramHelp(param),
			Required:   param.Required,
			Source:     param.In,
			JSONName:   param.Name,
			Deprecated: param.Deprecated,
		}
		if param.Schema != nil && param.Schema.Value != nil {
			s := param.Schema.Value
			flag.Enum = schemaEnum(s)
			flag.Min = floatToIntPtr(s.Min)
			flag.Max = floatToIntPtr(s.Max)
			// OpenAPI allows `deprecated` on the parameter or on its schema.
			// EF authors it on the Pydantic field, so it lands on the schema.
			flag.Deprecated = flag.Deprecated || s.Deprecated
			if d, ok, fromExt := schemaCliDefault(s); ok {
				flag.Default = formatDefault(d)
				flag.SendDefaultWhenOmitted = fromExt
			}
		}
		spec.Flags = append(spec.Flags, flag)
	}

	// Flags from request body
	if contentType == "multipart/form-data" {
		// Multipart: file fields → Source:"file" (routes to inv.FilePath)
		if schema := bodySchema(op, contentType); schema != nil {
			for _, name := range sortedMapKeys(schema.Properties) {
				propRef := schema.Properties[name]
				if propRef == nil || propRef.Value == nil || !isSchemaCliVisible(propRef) {
					continue
				}
				spec.Flags = append(spec.Flags, command.FlagSpec{
					Name:     strcase.ToKebab(name),
					Type:     "string",
					Help:     propRef.Value.Description,
					Required: true,
					Source:   "file",
					JSONName: name,
				})
			}
		}
	} else if schema := bodySchema(op, contentType); schema != nil {
		// JSON: complex fields skipped (covered by -d/--data)
		required := make(map[string]bool)
		for _, r := range schema.Required {
			required[r] = true
		}
		for _, name := range sortedMapKeys(schema.Properties) {
			propRef := schema.Properties[name]
			if propRef == nil || propRef.Value == nil || !isSchemaCliVisible(propRef) {
				continue
			}
			prop := propRef.Value
			if isComplexField(prop) {
				continue
			}
			flag := command.FlagSpec{
				Name:       strcase.ToKebab(name),
				Type:       schemaToFlagType(propRef),
				Help:       launchedText(prop.Description),
				Required:   required[name],
				Enum:       schemaEnum(prop),
				Min:        floatToIntPtr(prop.Min),
				Max:        floatToIntPtr(prop.Max),
				Source:     "body",
				JSONName:   name,
				Deprecated: prop.Deprecated,
			}
			if d, ok, fromExt := schemaCliDefault(prop); ok {
				flag.Default = formatDefault(d)
				flag.SendDefaultWhenOmitted = fromExt
			}
			spec.Flags = append(spec.Flags, flag)
		}
	}

	return spec
}

// --- Naming ---

// deriveCommandName builds the command name from sub-groups + terminal verb.
// Exception: x-cli-action endpoints where the last literal IS the verb.
func deriveCommandName(path, method string, subGroups, allRemaining []string, op *openapi3.Operation) string {
	// Check for manual override first (resolves naming conflicts).
	// The override replaces only the terminal verb. Sub-groups are preserved.
	if override, ok := nameOverrides[method+" "+path]; ok {
		if len(subGroups) == 0 {
			return override
		}
		return strings.Join(subGroups, " ") + " " + override
	}

	if isCliAction(op) && len(subGroups) > 0 {
		return strings.Join(subGroups, " ")
	}

	verb := terminalVerb(method, allRemaining, op)
	if len(subGroups) == 0 {
		return verb
	}
	return strings.Join(subGroups, " ") + " " + verb
}

func terminalVerb(method string, remaining []string, op *openapi3.Operation) string {
	switch method {
	case "GET":
		hasParam := slices.ContainsFunc(remaining, func(s string) bool {
			return strings.HasPrefix(s, "{")
		})
		if hasParam {
			return "get"
		}
		// Singleton GET endpoints (e.g., GET /v3/user/me with summary "Get current user info")
		// are "get" not "list". We detect this from the summary because the URL structure
		// alone can't distinguish a singleton from a collection when there's no {param}.
		if strings.HasPrefix(strings.ToLower(op.Summary), "get ") {
			return "get"
		}
		return "list"
	case "POST":
		return "create"
	case "DELETE":
		return "delete"
	case "PATCH", "PUT":
		return "update"
	default:
		return strings.ToLower(method)
	}
}

func deriveGroupName(tag string) string {
	name := strings.ToLower(tag)
	name = strings.ReplaceAll(name, " ", "-")
	return inflection.Singular(name)
}

// --- OpenAPI helpers ---

func isCliVisible(op *openapi3.Operation) bool {
	if vis, ok := op.Extensions["x-cli-visible"]; ok {
		if b, ok := vis.(bool); ok {
			return b
		}
	}
	return true // default: visible
}

func isSchemaCliVisible(ref *openapi3.SchemaRef) bool {
	if ref == nil || ref.Value == nil {
		return true
	}
	if vis, ok := ref.Value.Extensions["x-cli-visible"]; ok {
		if b, ok := vis.(bool); ok {
			return b
		}
	}
	return true
}

func isCliAction(op *openapi3.Operation) bool {
	if v, ok := op.Extensions["x-cli-action"]; ok {
		if b, ok := v.(bool); ok {
			return b
		}
	}
	return false
}

// schemaCliDefault returns the effective default value for a CLI flag.
//
// Some fields legitimately need a different default in the CLI than in the HTTP
// API. “aspect_ratio“ is the canonical example: the API defaults to “16:9“
// for backwards compatibility, but agent-driven CLI/MCP flows are better off
// defaulting to “auto“ so the canvas tracks the source orientation. Authors
// signal this from the EF Pydantic field via
// “json_schema_extra={"x-cli-default": "auto"}“; the value lands verbatim on
// the schema property in the OpenAPI spec.
//
// Precedence: “x-cli-default“ (if present) wins over “default“. Returns
// (value, ok, fromExtension). “fromExtension“ is true only when the value
// came from “x-cli-default“; the codegen uses it to flip
// “FlagSpec.SendDefaultWhenOmitted“ so the CLI default is actually written
// into the request body when the user omits the flag (non-destructively —
// see the field doc). Ordinary OpenAPI “default“ values keep the existing
// omit-unless-changed behavior — the CLI shouldn't echo every server default
// back to the server.
func schemaCliDefault(s *openapi3.Schema) (value interface{}, ok bool, fromExtension bool) {
	if s == nil {
		return nil, false, false
	}
	if v, ok := s.Extensions["x-cli-default"]; ok {
		return v, true, true
	}
	if s.Default != nil {
		return s.Default, true, false
	}
	return nil, false, false
}

func detectContentType(op *openapi3.Operation) string {
	if op.RequestBody == nil || op.RequestBody.Value == nil {
		return ""
	}
	// Prefer multipart, then JSON
	for _, ct := range []string{"multipart/form-data", "application/json"} {
		if _, ok := op.RequestBody.Value.Content[ct]; ok {
			return ct
		}
	}
	for ct := range op.RequestBody.Value.Content {
		return ct
	}
	return ""
}

func collectParams(pathItem *openapi3.PathItem, op *openapi3.Operation) openapi3.Parameters {
	seen := make(map[string]bool)
	var result openapi3.Parameters
	// Operation params take precedence over path-item params
	for _, p := range op.Parameters {
		if p.Value != nil {
			seen[p.Value.In+":"+p.Value.Name] = true
			result = append(result, p)
		}
	}
	for _, p := range pathItem.Parameters {
		if p.Value != nil && !seen[p.Value.In+":"+p.Value.Name] {
			result = append(result, p)
		}
	}
	return result
}

func bodySchema(op *openapi3.Operation, contentType string) *openapi3.Schema {
	ref := bodySchemaRef(op, contentType)
	if ref == nil {
		return nil
	}
	return ref.Value
}

func bodySchemaRef(op *openapi3.Operation, contentType string) *openapi3.SchemaRef {
	if op.RequestBody == nil || op.RequestBody.Value == nil {
		return nil
	}
	ct := contentType
	if ct == "" {
		ct = "application/json"
	}
	mt := op.RequestBody.Value.Content.Get(ct)
	if mt == nil || mt.Schema == nil || mt.Schema.Value == nil {
		return nil
	}
	return mt.Schema
}

// --- Schema type mapping ---

// openAPITypeToFlag maps OpenAPI type strings to CLI flag type strings.
var openAPITypeToFlag = map[string]string{
	"string":  "string",
	"integer": "int",
	"number":  "float64",
	"boolean": "bool",
	"array":   "string-slice",
}

func schemaToFlagType(ref *openapi3.SchemaRef) string {
	if ref == nil || ref.Value == nil {
		return "string"
	}
	s := ref.Value
	// Handle nullable anyOf by unwrapping to the concrete promoted type.
	if unwrapped := unwrapNullableType(s); unwrapped != nil {
		if t := mapSchemaType(unwrapped); t != "" {
			return t
		}
		return "string"
	}
	// Handle other anyOf patterns by picking the first mappable branch.
	if len(s.AnyOf) > 0 {
		for _, a := range s.AnyOf {
			if a.Value != nil {
				if t := mapSchemaType(a.Value); t != "" {
					return t
				}
			}
		}
		return "string"
	}
	if t := mapSchemaType(s); t != "" {
		return t
	}
	return "string"
}

func mapSchemaType(s *openapi3.Schema) string {
	if s.Type == nil {
		return ""
	}
	for _, t := range s.Type.Slice() {
		if flagType, ok := openAPITypeToFlag[t]; ok {
			return flagType
		}
	}
	return ""
}

func schemaEnum(s *openapi3.Schema) []string {
	if len(s.Enum) > 0 {
		return formatEnum(s.Enum)
	}
	if s.Items != nil && s.Items.Value != nil && len(s.Items.Value.Enum) > 0 {
		return formatEnum(s.Items.Value.Enum)
	}
	if unwrapped := unwrapNullableType(s); unwrapped != nil {
		if len(unwrapped.Enum) > 0 {
			return formatEnum(unwrapped.Enum)
		}
		if unwrapped.Items != nil && unwrapped.Items.Value != nil && len(unwrapped.Items.Value.Enum) > 0 {
			return formatEnum(unwrapped.Items.Value.Enum)
		}
	}
	return nil
}

func isComplexField(s *openapi3.Schema) bool {
	if s.Type == nil {
		if unwrapNullableType(s) != nil {
			return false
		}
		return len(s.AnyOf) > 0 || len(s.OneOf) > 0 || len(s.AllOf) > 0
	}
	return isComplexType(s)
}

func formatEnum(vals []any) []string {
	result := make([]string, 0, len(vals))
	for _, v := range launchedValues(vals) {
		result = append(result, fmt.Sprintf("%v", v))
	}
	return result
}

func unwrapNullableType(s *openapi3.Schema) *openapi3.Schema {
	if len(s.AnyOf) != 2 {
		return nil
	}
	var nullCount int
	var candidate *openapi3.Schema
	for _, branch := range s.AnyOf {
		if branch == nil || branch.Value == nil {
			return nil
		}
		if isNullType(branch.Value) {
			nullCount++
			continue
		}
		candidate = branch.Value
	}
	if nullCount != 1 || candidate == nil {
		return nil
	}
	if isComplexType(candidate) {
		return nil
	}
	return candidate
}

func isNullType(s *openapi3.Schema) bool {
	if s.Type == nil {
		return false
	}
	for _, t := range s.Type.Slice() {
		if t == "null" {
			return true
		}
	}
	return false
}

func isComplexType(s *openapi3.Schema) bool {
	if s.Type == nil {
		return true
	}
	for _, t := range s.Type.Slice() {
		if t == "object" {
			return true
		}
		if t == "array" && s.Items != nil && s.Items.Value != nil {
			if s.Items.Value.Type == nil {
				return true
			}
			for _, it := range s.Items.Value.Type.Slice() {
				if it == "object" {
					return true
				}
			}
		} else if t == "array" {
			return true
		}
	}
	return false
}

// --- Response analysis ---

// detectPagination returns true if the endpoint supports cursor-based pagination.
// An endpoint is paginated when both: (1) the response has a cursor field
// (next_token) and (2) the request has a cursor query param (token).
// paramHelp returns a parameter's help text with its spec example appended,
// unless the description already quotes it.
func paramHelp(param *openapi3.Parameter) string {
	help := launchedText(param.Description)
	example, ok := param.Example.(string)
	if !ok || example == "" || strings.Contains(help, example) {
		return help
	}
	if help != "" && !strings.HasSuffix(help, " ") {
		help += " "
	}
	return help + "Example: " + example
}

func detectPagination(op *openapi3.Operation, pathItem *openapi3.PathItem) bool {
	respSchema := successResponseSchema(op)
	if respSchema == nil {
		return false
	}

	// Check for cursor field in response (at root or inside data wrapper).
	hasCursorField := false
	schemasToCheck := []*openapi3.Schema{respSchema}
	if dataProp := respSchema.Properties["data"]; dataProp != nil && dataProp.Value != nil {
		schemasToCheck = append(schemasToCheck, dataProp.Value)
	}
	for _, schema := range schemasToCheck {
		if _, ok := schema.Properties["next_token"]; ok {
			hasCursorField = true
			break
		}
	}
	if !hasCursorField {
		return false
	}

	return detectCursorParam(pathItem, op) != ""
}

func detectCursorParam(pathItem *openapi3.PathItem, op *openapi3.Operation) string {
	params := collectParams(pathItem, op)
	for _, paramRef := range params {
		param := paramRef.Value
		if param == nil || param.In != "query" {
			continue
		}
		if param.Name == "token" {
			return param.Name
		}
	}
	return ""
}

func successResponseSchema(op *openapi3.Operation) *openapi3.Schema {
	ref := successResponseSchemaRef(op)
	if ref == nil {
		return nil
	}
	return ref.Value
}

func successResponseSchemaRef(op *openapi3.Operation) *openapi3.SchemaRef {
	if op.Responses == nil {
		return nil
	}
	for _, code := range []string{"200", "201"} {
		resp := op.Responses.Value(code)
		if resp == nil || resp.Value == nil {
			continue
		}
		ct := resp.Value.Content.Get("application/json")
		if ct == nil || ct.Schema == nil || ct.Schema.Value == nil {
			continue
		}
		return ct.Schema
	}
	return nil
}

// --- Helpers ---

func floatToIntPtr(f *float64) *int {
	if f == nil {
		return nil
	}
	v := int(*f)
	return &v
}

// sortedMapKeys returns sorted keys from any map[string]V.
func sortedMapKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}

func formatDefault(v interface{}) string {
	if v == nil {
		return ""
	}
	switch val := v.(type) {
	case float64:
		if val == float64(int64(val)) {
			return fmt.Sprintf("%d", int64(val))
		}
		return fmt.Sprintf("%g", val)
	case bool:
		return fmt.Sprintf("%t", val)
	case string:
		return val
	default:
		return fmt.Sprintf("%v", val)
	}
}

// --- Validation ---

var reservedFlags = map[string]bool{
	"data": true, "d": true,
	"help": true, "h": true,
	"version": true, "v": true,
}

// validateCommandNames checks for duplicate command names within a group.
// If two endpoints produce the same name, codegen would generate duplicate
// Go variable declarations. This catches the conflict early with an actionable
// error message pointing to the nameOverrides map.
func validateCommandNames(groups command.Groups) error {
	for groupName, specs := range groups {
		seen := make(map[string]string) // name → endpoint
		for _, spec := range specs {
			if prev, ok := seen[spec.Name]; ok {
				return fmt.Errorf(
					"naming conflict in group %q: two endpoints map to %q\n"+
						"  %s\n  %s %s\n"+
						"Add an entry to nameOverrides in codegen/grouper.go to disambiguate",
					groupName, spec.Name, prev, spec.Method, spec.Endpoint)
			}
			seen[spec.Name] = spec.Method + " " + spec.Endpoint
		}
	}
	return nil
}

func validateFlagNames(groups command.Groups) error {
	for _, specs := range groups {
		for _, spec := range specs {
			for _, flag := range spec.Flags {
				if reservedFlags[flag.Name] {
					return fmt.Errorf(
						"flag %q for %s %s collides with reserved flag",
						flag.Name, spec.Method, spec.Endpoint)
				}
			}
		}
	}
	return nil
}
