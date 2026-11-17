package bot

import (
	"testing"

	"gitlab.com/niharokz/omnimo/internal/config"
	"gitlab.com/niharokz/omnimo/internal/platform"
)

// Access is by numeric id only: a matching @username must not be enough.
func TestIsAllowedNumericIDOnly(t *testing.T) {
	t.Setenv("ALLOWED_USERS", "alice, 42")
	cfg, err := config.Load("/nonexistent/nimo.yml", "/nonexistent/omnimo.yml")
	if err != nil {
		t.Fatal(err)
	}
	b := &Bot{cfg: cfg}
	if b.isAllowed(platform.Update{UserID: "7", Username: "alice"}) {
		t.Error("username match alone must not grant access")
	}
	if b.isAllowed(platform.Update{UserID: "", Username: ""}) {
		t.Error("empty id must not grant access")
	}
	if !b.isAllowed(platform.Update{UserID: "42", Username: "whoever"}) {
		t.Error("numeric id 42 should be allowed")
	}
}

func TestHeadTailBytesKeepWholeCharacters(t *testing.T) {
	s := "कखगघ" // 3 bytes each
	if got := headBytes(s, 4); got != "क" {
		t.Errorf("headBytes = %q", got)
	}
	if got := tailBytes(s, 4); got != "घ" {
		t.Errorf("tailBytes = %q", got)
	}
}
