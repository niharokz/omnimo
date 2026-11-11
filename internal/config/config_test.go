package config

import (
	"path/filepath"
	"testing"
)

func load(t *testing.T) *Config {
	t.Helper()
	c, err := Load(filepath.Join(t.TempDir(), "n.yml"), filepath.Join(t.TempDir(), "o.yml"))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestDataLayoutFollowsEnv(t *testing.T) {
	t.Setenv("OMNIMO_DATA_DIR", "/srv/x")
	c := load(t)
	want := map[string]string{
		c.EventsFile(): "/srv/x/event.md", c.PendingFile(): "/srv/x/pending.json",
		c.NoteFile(): "/srv/x/notes.md", c.NotesDir(): "/srv/x/notes",
		c.LTMFile(): "/srv/x/memory.jsonl", c.OutboxDir(): "/srv/x/outbox",
		c.NimoPersonaFile(): "/srv/x/persona/nimo.md", c.OmnimoVoiceFile(): "/srv/x/persona/omnimo.md",
	}
	for got, w := range want {
		if got != w {
			t.Errorf("got %q, want %q", got, w)
		}
	}
}

func TestDefaultsAreGeneric(t *testing.T) {
	t.Setenv("OMNIMO_DATA_DIR", "")
	t.Setenv("OMNIMO_USER_NAME", "")
	t.Setenv("OMNIMO_USER_NICKNAMES", "")
	c := load(t)
	if c.DataDir() != "/data" || c.UserName() != "friend" {
		t.Errorf("DataDir=%q UserName=%q", c.DataDir(), c.UserName())
	}
	if n := c.PersonaNicknames(); len(n) != 1 || n[0] != "friend" {
		t.Errorf("nicknames = %v", n)
	}
}

func TestEnvOverridesModels(t *testing.T) {
	t.Setenv("OLLAMA_MODEL_FAST", "a:1b")
	t.Setenv("OLLAMA_MODEL_DEEP", " b:7b ")
	t.Setenv("OLLAMA_MEM_LIMIT_GB", "8")
	t.Setenv("OMNIMO_USER_NICKNAMES", "Ash, A")
	c := load(t)
	if c.ModelFast() != "a:1b" || c.ModelDeep() != "b:7b" || c.OllamaMemLimitGB() != 8 {
		t.Errorf("fast=%q deep=%q mem=%v", c.ModelFast(), c.ModelDeep(), c.OllamaMemLimitGB())
	}
	if n := c.PersonaNicknames(); len(n) != 2 || n[1] != "A" {
		t.Errorf("nicknames = %v", n)
	}
}
