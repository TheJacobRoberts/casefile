package casework_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/TheJacobRoberts/casefile/internal/platform/devusers"
)

func TestMeReturnsTheCaller(t *testing.T) {
	url, _, auditRows := newServer(t)

	for _, u := range devusers.All {
		status, body := call(t, http.MethodGet, url+"/v1/me", u.Token, "")
		if status != http.StatusOK {
			t.Fatalf("%s: %d %s", u.ID, status, body)
		}
		var me struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
			Role        string `json:"role"`
			Kind        string `json:"kind"`
		}
		if err := json.Unmarshal([]byte(body), &me); err != nil {
			t.Fatal(err)
		}
		if me.ID != u.ID || me.DisplayName != u.DisplayName || me.Role != string(u.Role) || me.Kind != "human" {
			t.Errorf("%s: got %+v", u.ID, me)
		}
	}

	if status, _ := call(t, http.MethodGet, url+"/v1/me", "", ""); status != http.StatusUnauthorized {
		t.Errorf("no token: %d, want 401", status)
	}
	if status, _ := call(t, http.MethodGet, url+"/v1/me", "bogus", ""); status != http.StatusUnauthorized {
		t.Errorf("bad token: %d, want 401", status)
	}
	if n := len(auditRows()); n != 0 {
		t.Errorf("reading /v1/me wrote %d audit rows, want 0", n)
	}
}
