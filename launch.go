package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type player struct {
	Name, UUID, Token, XUID string
	Demo                    bool
}

var placeholder = regexp.MustCompile(`\$\{([a-z_A-Z]+)\}`)

// command builds the java command line for an installed version.
func (s store) command(v *version, pl player, memoryMB int) ([]string, error) {
	libs, _, _, err := s.libraryFiles(v)
	if err != nil {
		return nil, err
	}
	var cp []string
	seen := map[string]bool{}
	for _, l := range libs {
		if !seen[l.Path] {
			seen[l.Path] = true
			cp = append(cp, l.Path)
		}
	}
	cp = append(cp, s.clientJar(v.ID))

	assets := s.path("assets")
	gameAssets := assets
	if _, err := os.Stat(s.virtualAssets(v)); err == nil {
		gameAssets = s.virtualAssets(v)
	}
	if _, err := os.Stat(filepath.Join(s.gameDir(v.ID), "resources")); err == nil {
		gameAssets = filepath.Join(s.gameDir(v.ID), "resources")
	}
	token := pl.Token
	if token == "" {
		token = "0"
	}
	vars := map[string]string{
		"auth_player_name":    pl.Name,
		"auth_uuid":           pl.UUID,
		"auth_access_token":   token,
		"auth_session":        "token:" + token + ":" + pl.UUID,
		"auth_xuid":           pl.XUID,
		"clientid":            "",
		"user_type":           "msa",
		"user_properties":     "{}",
		"version_name":        v.ID,
		"version_type":        v.Type,
		"game_directory":      s.gameDir(v.ID),
		"assets_root":         assets,
		"game_assets":         gameAssets,
		"assets_index_name":   v.AssetIndex.ID,
		"natives_directory":   filepath.Join(s.versionDir(v.ID), "natives"),
		"library_directory":   s.path("libraries"),
		"classpath_separator": string(os.PathListSeparator),
		"classpath":           strings.Join(cp, string(os.PathListSeparator)),
		"launcher_name":       "Torch",
		"launcher_version":    appVersion,
	}
	fill := func(a string) string {
		return placeholder.ReplaceAllStringFunc(a, func(m string) string {
			if val, ok := vars[m[2:len(m)-1]]; ok {
				return val
			}
			return m
		})
	}
	features := map[string]bool{"is_demo_user": pl.Demo}
	var out []string
	add := func(args []argument) {
		for _, a := range args {
			if s.plat.allowed(a.Rules, features) {
				for _, x := range a.Values {
					out = append(out, fill(x))
				}
			}
		}
	}

	out = append(out, s.javaPath(component(v)), fmt.Sprintf("-Xmx%dM", memoryMB))
	if len(v.Arguments.JVM) > 0 {
		add(v.Arguments.JVM)
	} else {
		out = append(out, fill("-Djava.library.path=${natives_directory}"), "-cp", vars["classpath"])
		if s.plat.OS == "osx" {
			out = append(out, "-XstartOnFirstThread")
		}
	}
	if l, ok := v.Logging["client"]; ok {
		out = append(out, strings.ReplaceAll(l.Argument, "${path}", s.logConfig(v)))
	}
	out = append(out, v.MainClass)
	if v.MinecraftArguments != "" {
		for _, a := range strings.Fields(v.MinecraftArguments) {
			out = append(out, fill(a))
		}
		if pl.Demo {
			out = append(out, "--demo")
		}
	} else {
		add(v.Arguments.Game)
	}
	return out, nil
}
