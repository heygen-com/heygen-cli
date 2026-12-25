package main

import (
	"testing"

	"github.com/heygen-com/heygen-cli/gen"
)

// arrivesWithResync lists poll configs written ahead of the resync that adds their command.
// Remove an entry once its command is in gen/.
var arrivesWithResync = map[string]bool{"video-generation/create": true}

func TestPollConfigs_AllReferencedCommandsExist(t *testing.T) {
	for key := range pollConfigs {
		found := false
		for group, specs := range gen.Groups {
			for _, spec := range specs {
				if key == group+"/"+spec.Name {
					found = true
					break
				}
			}
			if found {
				break
			}
		}

		if !found && !arrivesWithResync[key] {
			t.Errorf("poll config key %q does not match any generated spec", key)
		}
	}
}
