package main

import (
	"encoding/json"
	"testing"

	"lownotes/internal/backend"
)

func TestNothingReachesTheInterfaceAsNull(t *testing.T) {
	t.Setenv("LOWNOTES_CONFIG_DIR", t.TempDir())
	bridge := &Bridge{app: backend.New(&host{})}
	for _, command := range []string{"take_open_request", "network_get_pair_info"} {
		result, err := bridge.Invoke(command, nil)
		if data, _ := json.Marshal(result); err != nil || result == nil || string(data) != "null" {
			t.Errorf("%s: %#v %v", command, result, err)
		}
	}
}
