package main

import "github.com/heygen-com/heygen-cli/internal/command"

// defaultEngineHelp is the `video create` help paragraph for the engine a CLI
// request gets when it names none. The API applies it to requests from the
// CLI; the generated description above it describes the API's default for
// every other caller.
func defaultEngineHelp(spec *command.Spec) string {
	if spec.Group != "video" || spec.Name != "create" {
		return ""
	}
	return "\n\nCLI default (replaces the API default above): when an `avatar` or `image` request names no `engine`, the API renders it on" +
		" `heygen-avatar-6-turbo`, and `expressiveness` becomes the engine's `motion_expressiveness` (`low` is `less`, `medium` and `high`" +
		" are `default`). A `resolution` that engine does not offer keeps the API default. Set `engine` to choose another, for example" +
		" `{\"type\":\"avatar_iv\"}`."
}
