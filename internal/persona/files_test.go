package persona

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gitlab.com/niharokz/omnimo/internal/config"
)

func testCfg(t *testing.T) *config.Config {
	t.Helper()
	t.Setenv("OMNIMO_DATA_DIR", t.TempDir())
	t.Setenv("OMNIMO_USER_NAME", "Asha")
	cfg, err := config.Load(filepath.Join(t.TempDir(), "n.yml"), filepath.Join(t.TempDir(), "o.yml"))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestSeedCreatesAndNeverOverwrites(t *testing.T) {
	cfg := testCfg(t)
	created, err := Seed(cfg)
	if err != nil || len(created) != 2 {
		t.Fatalf("Seed = %v, %v; want 2 files", created, err)
	}
	custom := []byte("# mine\n\nBe brief.")
	if err := os.WriteFile(cfg.NimoPersonaFile(), custom, 0o644); err != nil {
		t.Fatal(err)
	}
	if created, _ := Seed(cfg); len(created) != 0 {
		t.Errorf("second Seed created %v, want nothing", created)
	}
	got, _ := os.ReadFile(cfg.NimoPersonaFile())
	if string(got) != string(custom) {
		t.Error("Seed overwrote an existing persona file")
	}
}

func TestResetBacksUp(t *testing.T) {
	cfg := testCfg(t)
	_, _ = Seed(cfg)
	_ = os.WriteFile(cfg.OmnimoVoiceFile(), []byte("## start\nhi"), 0o644)
	_, backup, err := Reset(cfg, FileOmnimo)
	if err != nil || backup == "" {
		t.Fatalf("Reset: backup=%q err=%v", backup, err)
	}
	if b, _ := os.ReadFile(backup); !strings.Contains(string(b), "hi") {
		t.Error("backup lost the edited content")
	}
	if _, _, err := Reset(cfg, "bogus"); err == nil {
		t.Error("Reset of unknown file should fail")
	}
}

func TestLoadRendersTemplate(t *testing.T) {
	cfg := testCfg(t)
	p := New(cfg, nil)
	got := p.Load() // no file yet: embedded default
	if !strings.Contains(got, "Asha") || strings.Contains(got, "{{user}}") || strings.Contains(got, "<!--") {
		t.Errorf("default persona not rendered: %q", got)
	}
	_ = os.MkdirAll(cfg.PersonaDir(), 0o755)
	_ = os.WriteFile(cfg.NimoPersonaFile(), []byte("# t\n<!-- note -->\nYou are terse, {{user}}."), 0o644)
	if got := p.Load(); got != "You are terse, Asha." {
		t.Errorf("Load = %q", got)
	}
}

func TestVoiceFallbackAndVars(t *testing.T) {
	cfg := testCfg(t)
	v := NewVoice(cfg)
	if !strings.Contains(v.Text("help", nil), "/nimo") {
		t.Error("help should fall back to the embedded default")
	}
	_ = os.MkdirAll(cfg.PersonaDir(), 0o755)
	_ = os.WriteFile(cfg.OmnimoVoiceFile(), []byte("## slowdown\nWait {{seconds}}s, {{user}}.\n\n## start\n"), 0o644)
	if got := v.Text("slowdown", map[string]string{"seconds": "7"}); got != "Wait 7s, Asha." {
		t.Errorf("slowdown = %q", got)
	}
	if v.Text("start", nil) == "" {
		t.Error("empty section should fall back to the default")
	}
}
