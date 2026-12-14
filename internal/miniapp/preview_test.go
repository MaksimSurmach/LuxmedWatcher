package miniapp

import (
	"encoding/json"
	"os/exec"
	"testing"
)

func TestPreviewScheduleContract(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("preview requires python3")
	}
	cmd := exec.CommandContext(t.Context(), "python3", "-B", "-c", `import json,server
state=server.session(None,"booking")
print(json.dumps(server.schedule(state,server.slots("booking",state),{})))`)
	cmd.Dir = "../../tools/miniapp/preview"
	data, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var s scheduleResponse
	if err := json.Unmarshal(data, &s); err != nil {
		t.Fatal(err)
	}
	if s.Revision == "" || s.ConfigVersion < 1 || s.SelectedWatchID < 1 || s.TotalUnique == 0 ||
		len(s.Slots) == 0 || s.Matched.Slots != len(s.Slots) || len(s.Days) == 0 || len(s.Facilities) == 0 ||
		len(s.Doctors) == 0 || s.Slots[0].ID <= 0 || s.Slots[0].WatchID != s.SelectedWatchID {
		t.Fatal("preview no longer matches the dashboard schedule contract")
	}
}
