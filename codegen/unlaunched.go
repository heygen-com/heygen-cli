package main

import (
	"regexp"
	"slices"
	"strings"
)

// unlaunchedNames are values the API spec already lists for features that are not announced yet.
// The generator leaves them out of flag values, help text and schemas. Remove an entry when its
// feature launches; the next resync then brings the value in.
var unlaunchedNames = []string{"alert.triggered", "video_edit.success", "video_edit.fail"}

// clauseEnd is punctuation followed by a space or the end, so the dot inside a name does not count.
var clauseEnd = regexp.MustCompile(`[;.](\s|$)`)

// launchedValues returns vals without the unlaunched names.
func launchedValues(vals []any) []any {
	return slices.DeleteFunc(slices.Clone(vals), func(v any) bool {
		s, ok := v.(string)
		return ok && slices.Contains(unlaunchedNames, s)
	})
}

// launchedText drops each clause of text that mentions an unlaunched name. A clause ends at "; "
// or ". ", so the rest of the sentence stays.
func launchedText(text string) string {
	for _, name := range unlaunchedNames {
		for {
			at := strings.Index(text, name)
			if at < 0 {
				break
			}
			before, after := text[:at], text[at+len(name):]
			start := max(strings.LastIndex(before, "; "), strings.LastIndex(before, ". "), 0)
			if end := clauseEnd.FindStringIndex(after); end != nil {
				after = after[end[0]:]
			} else {
				after = ""
			}
			if start == 0 {
				after = strings.TrimLeft(after, ";. ")
			}
			text = before[:start] + after
		}
	}
	return text
}
