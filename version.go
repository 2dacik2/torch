package main

import (
	"encoding/json"
	"regexp"
	"runtime"
	"strings"
	"time"
)

type manifestEntry struct {
	ID          string    `json:"id"`
	Type        string    `json:"type"`
	URL         string    `json:"url"`
	SHA1        string    `json:"sha1"`
	ReleaseTime time.Time `json:"releaseTime"`
}

type manifest struct {
	Latest struct {
		Release  string `json:"release"`
		Snapshot string `json:"snapshot"`
	} `json:"latest"`
	Versions []manifestEntry `json:"versions"`
}

type download struct {
	Path string `json:"path"`
	SHA1 string `json:"sha1"`
	Size int64  `json:"size"`
	URL  string `json:"url"`
}

type rule struct {
	Action string `json:"action"`
	OS     *struct {
		Name    string `json:"name"`
		Arch    string `json:"arch"`
		Version string `json:"version"`
	} `json:"os"`
	Features map[string]bool `json:"features"`
}

type library struct {
	Name      string `json:"name"`
	URL       string `json:"url"`
	Downloads struct {
		Artifact    *download           `json:"artifact"`
		Classifiers map[string]download `json:"classifiers"`
	} `json:"downloads"`
	Natives map[string]string `json:"natives"`
	Extract struct {
		Exclude []string `json:"exclude"`
	} `json:"extract"`
	Rules []rule `json:"rules"`
}

// argument is either a plain string or {rules, value}, where value is a
// string or a list of strings.
type argument struct {
	Rules  []rule
	Values []string
}

func (a *argument) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		a.Values = []string{s}
		return nil
	}
	var o struct {
		Rules []rule          `json:"rules"`
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(b, &o); err != nil {
		return err
	}
	a.Rules = o.Rules
	if json.Unmarshal(o.Value, &s) == nil {
		a.Values = []string{s}
		return nil
	}
	return json.Unmarshal(o.Value, &a.Values)
}

type version struct {
	ID         string `json:"id"`
	Type       string `json:"type"`
	MainClass  string `json:"mainClass"`
	Assets     string `json:"assets"`
	AssetIndex struct {
		ID   string `json:"id"`
		SHA1 string `json:"sha1"`
		Size int64  `json:"size"`
		URL  string `json:"url"`
	} `json:"assetIndex"`
	Downloads   map[string]download `json:"downloads"`
	Libraries   []library           `json:"libraries"`
	JavaVersion struct {
		Component string `json:"component"`
	} `json:"javaVersion"`
	Logging map[string]struct {
		Argument string `json:"argument"`
		File     struct {
			ID   string `json:"id"`
			SHA1 string `json:"sha1"`
			Size int64  `json:"size"`
			URL  string `json:"url"`
		} `json:"file"`
	} `json:"logging"`
	MinecraftArguments string `json:"minecraftArguments"`
	Arguments          struct {
		Game []argument `json:"game"`
		JVM  []argument `json:"jvm"`
	} `json:"arguments"`
	ReleaseTime time.Time `json:"releaseTime"`
}

type platform struct{ OS, Arch, Version string }

func currentPlatform() platform {
	p := platform{OS: runtime.GOOS, Arch: runtime.GOARCH, Version: osVersion()}
	if p.OS == "darwin" {
		p.OS = "osx"
	}
	switch p.Arch {
	case "amd64":
		p.Arch = "x86_64"
	case "386":
		p.Arch = "x86"
	}
	return p
}

// allowed applies Mojang's rule lists: the last matching rule wins, and an
// empty list allows.
func (p platform) allowed(rules []rule, features map[string]bool) bool {
	if len(rules) == 0 {
		return true
	}
	ok := false
	for _, r := range rules {
		match := true
		if r.OS != nil {
			if r.OS.Name != "" && r.OS.Name != p.OS || r.OS.Arch != "" && r.OS.Arch != p.Arch {
				match = false
			}
			if r.OS.Version != "" {
				re, err := regexp.Compile(r.OS.Version)
				if err != nil || !re.MatchString(p.Version) {
					match = false
				}
			}
		}
		for k, v := range r.Features {
			if features[k] != v {
				match = false
			}
		}
		if match {
			ok = r.Action == "allow"
		}
	}
	return ok
}

// mavenPath turns group:artifact:version[:classifier] into a repository path.
func mavenPath(name string) string {
	p := strings.Split(name, ":")
	if len(p) < 3 {
		return ""
	}
	f := p[1] + "-" + p[2]
	if len(p) > 3 {
		f += "-" + p[3]
	}
	return strings.ReplaceAll(p[0], ".", "/") + "/" + p[1] + "/" + p[2] + "/" + f + ".jar"
}

// demoSince is when 1.3.1 came out, the first version that knows --demo.
var demoSince = time.Date(2012, 7, 31, 0, 0, 0, 0, time.UTC)
