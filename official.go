package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// addOfficialProfile adds (or updates) a profile for one version in the
// official launcher's profile files, leaving everything else in them as is.
func addOfficialProfile(mcDir, id, gameDir string, memoryMB int) error {
	found := false
	for _, name := range []string{"launcher_profiles.json", "launcher_profiles_microsoft_store.json"} {
		path := filepath.Join(mcDir, name)
		b, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		var doc, profiles map[string]json.RawMessage
		if err := json.Unmarshal(b, &doc); err != nil {
			return errors.New("не получилось прочитать профили официального лаунчера")
		}
		if raw, ok := doc["profiles"]; ok {
			if err := json.Unmarshal(raw, &profiles); err != nil {
				return errors.New("не получилось прочитать профили официального лаунчера")
			}
		}
		if profiles == nil {
			profiles = map[string]json.RawMessage{}
		}
		now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
		profiles["torch-"+id], _ = json.Marshal(map[string]string{
			"name": "Torch " + id, "type": "custom", "icon": "Furnace",
			"lastVersionId": id, "gameDir": gameDir, "javaArgs": fmt.Sprintf("-Xmx%dM", memoryMB), "created": now, "lastUsed": now,
		})
		doc["profiles"], _ = json.Marshal(profiles)
		out, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(path+".torch-backup", b, 0o600); err != nil {
			return err
		}
		if err := writeAtomic(path, out); err != nil {
			return err
		}
		found = true
	}
	if !found {
		return errors.New("официальный лаунчер не найден: установите его с minecraft.net и запустите один раз")
	}
	return nil
}

func writeAtomic(path string, b []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
