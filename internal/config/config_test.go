package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadCreatesDefaultsAndUpdatePersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "config.yaml")
	store, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	got := store.Get()
	if got.Voice != "" || got.Rate != DefaultRate || got.Volume != DefaultVolume || got.Pitch != DefaultPitch {
		t.Fatalf("unexpected defaults: %#v", got)
	}

	want := Config{Voice: "zh-CN-XiaoxiaoNeural", Rate: "+20%", Volume: "-5%", Pitch: "+3Hz"}
	if _, err := store.Update(want); err != nil {
		t.Fatal(err)
	}
	store, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := store.Get(); got != want {
		t.Fatalf("got %#v, want %#v", got, want)
	}

	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 {
		t.Fatalf("config was not persisted: %v", err)
	}
}

func TestValidateProsody(t *testing.T) {
	if err := ValidateProsody(Config{Rate: "0", Volume: "+0%", Pitch: "+0Hz"}); err == nil {
		t.Fatal("expected invalid rate error")
	}
}
