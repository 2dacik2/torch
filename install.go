package main

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

var (
	manifestURL  = "https://piston-meta.mojang.com/mc/game/version_manifest_v2.json"
	runtimesURL  = "https://piston-meta.mojang.com/v1/products/java-runtime/2ec0cc96c44e5a76b9c8b7c39df7210883d12871/all.json"
	resourcesURL = "https://resources.download.minecraft.net/"
	librariesURL = "https://libraries.minecraft.net/"
)

// store is the launcher's data folder.
type store struct {
	root string
	plat platform
}

func (s store) path(p ...string) string     { return filepath.Join(append([]string{s.root}, p...)...) }
func (s store) versionDir(id string) string { return s.path("versions", id) }
func (s store) gameDir(id string) string    { return s.path("instances", id) }
func (s store) marker(id string) string     { return filepath.Join(s.versionDir(id), ".installed") }
func (s store) installed(id string) bool {
	_, err := os.Stat(s.marker(id))
	return err == nil
}

// inside joins a path that came from a downloaded file and refuses one that
// would leave dir.
func inside(dir, rel string) (string, error) {
	rel = filepath.FromSlash(rel)
	if !filepath.IsLocal(rel) {
		return "", fmt.Errorf("недопустимый путь %q", rel)
	}
	return filepath.Join(dir, rel), nil
}

type nativeJar struct {
	path    string
	exclude []string
}

// libraryFiles lists the jars for the classpath and those with old-style
// natives to unpack.
func (s store) libraryFiles(v *version) (class []file, natives []file, unpack []nativeJar, err error) {
	dir := s.path("libraries")
	add := func(d download) (file, error) {
		p, err := inside(dir, d.Path)
		return file{URL: d.URL, Path: p, SHA1: d.SHA1, Size: d.Size}, err
	}
	for _, l := range v.Libraries {
		if !s.plat.allowed(l.Rules, nil) {
			continue
		}
		if a := l.Downloads.Artifact; a != nil {
			d := *a
			if d.Path == "" {
				d.Path = mavenPath(l.Name)
			}
			f, err := add(d)
			if err != nil {
				return nil, nil, nil, err
			}
			class = append(class, f)
		} else if l.Downloads.Classifiers == nil && l.Natives == nil {
			p := mavenPath(l.Name)
			base := l.URL
			if base == "" {
				base = librariesURL
			}
			f, err := add(download{Path: p, URL: strings.TrimRight(base, "/") + "/" + p})
			if err != nil {
				return nil, nil, nil, err
			}
			class = append(class, f)
		}
		if key, ok := l.Natives[s.plat.OS]; ok {
			bits := "64"
			if s.plat.Arch == "x86" {
				bits = "32"
			}
			d, ok := l.Downloads.Classifiers[strings.ReplaceAll(key, "${arch}", bits)]
			if !ok {
				continue
			}
			f, err := add(d)
			if err != nil {
				return nil, nil, nil, err
			}
			natives = append(natives, f)
			unpack = append(unpack, nativeJar{f.Path, l.Extract.Exclude})
		}
	}
	return
}

type assetIndex struct {
	Virtual        bool `json:"virtual"`
	MapToResources bool `json:"map_to_resources"`
	Objects        map[string]struct {
		Hash string `json:"hash"`
		Size int64  `json:"size"`
	} `json:"objects"`
}

func (s store) object(hash string) string { return s.path("assets", "objects", hash[:2], hash) }

type runtimeManifest struct {
	Files map[string]struct {
		Type       string              `json:"type"`
		Executable bool                `json:"executable"`
		Target     string              `json:"target"`
		Downloads  map[string]download `json:"downloads"`
	} `json:"files"`
}

func runtimeKey() string {
	switch runtime.GOOS + "/" + runtime.GOARCH {
	case "windows/amd64":
		return "windows-x64"
	case "windows/386":
		return "windows-x86"
	case "windows/arm64":
		return "windows-arm64"
	case "darwin/amd64":
		return "mac-os"
	case "darwin/arm64":
		return "mac-os-arm64"
	}
	return "linux"
}

func component(v *version) string {
	if c := v.JavaVersion.Component; c != "" {
		return c
	}
	return "jre-legacy"
}

func (s store) javaPath(comp string) string {
	switch runtime.GOOS {
	case "windows":
		return s.path("runtime", comp, "bin", "javaw.exe")
	case "darwin":
		return s.path("runtime", comp, "jre.bundle", "Contents", "Home", "bin", "java")
	}
	return s.path("runtime", comp, "bin", "java")
}

func (s store) installJava(ctx context.Context, comp string, full bool, p *progress) error {
	dir, err := inside(s.path("runtime"), comp)
	if err != nil {
		return err
	}
	marker := filepath.Join(dir, ".installed")
	if _, err := os.Stat(marker); err == nil && !full {
		return nil
	}
	var all map[string]map[string][]struct {
		Manifest download `json:"manifest"`
	}
	index := file{URL: runtimesURL, Path: s.path("runtime", "all.json")}
	os.Remove(index.Path) // has no hash to check it by, so always take a fresh one
	if err := readJSON(ctx, index, &all); err != nil {
		return err
	}
	builds := all[runtimeKey()][comp]
	if len(builds) == 0 {
		return fmt.Errorf("у Mojang нет Java «%s» для этой системы", comp)
	}
	m := builds[0].Manifest
	var rm runtimeManifest
	if err := readJSON(ctx, file{URL: m.URL, Path: s.path("runtime", comp+".json"), SHA1: m.SHA1, Size: m.Size}, &rm); err != nil {
		return err
	}
	var files []file
	links := map[string]string{}
	for name, e := range rm.Files {
		path, err := inside(dir, name)
		if err != nil {
			return err
		}
		switch e.Type {
		case "directory":
			if err := os.MkdirAll(path, 0o755); err != nil {
				return err
			}
		case "file":
			d := e.Downloads["raw"]
			files = append(files, file{URL: d.URL, Path: path, SHA1: d.SHA1, Size: d.Size, Exec: e.Executable})
		case "link":
			if _, err := inside(dir, filepath.Join(filepath.Dir(name), e.Target)); err != nil {
				return err
			}
			links[path] = e.Target
		}
	}
	if err := fetchAll(ctx, files, full, p); err != nil {
		return err
	}
	for path, target := range links {
		os.MkdirAll(filepath.Dir(path), 0o755)
		os.Remove(path)
		if err := os.Symlink(target, path); err != nil {
			return err
		}
	}
	return os.WriteFile(marker, nil, 0o644)
}

func unzipNatives(jar nativeJar, dir string) error {
	z, err := zip.OpenReader(jar.path)
	if err != nil {
		return err
	}
	defer z.Close()
next:
	for _, e := range z.File {
		for _, x := range jar.exclude {
			if strings.HasPrefix(e.Name, x) {
				continue next
			}
		}
		if e.FileInfo().IsDir() {
			continue
		}
		dst, err := inside(dir, e.Name)
		if err != nil {
			return err
		}
		if st, err := os.Stat(dst); err == nil && uint64(st.Size()) == e.UncompressedSize64 {
			continue
		}
		in, err := e.Open()
		if err != nil {
			return err
		}
		err = writeFrom(dst, in)
		in.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func writeFrom(dst string, in io.Reader) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

func (s store) loadVersion(ctx context.Context, e manifestEntry) (*version, error) {
	v := &version{}
	f := file{URL: e.URL, Path: filepath.Join(s.versionDir(e.ID), e.ID+".json"), SHA1: e.SHA1}
	return v, readJSON(ctx, f, v)
}

func (s store) clientJar(id string) string { return filepath.Join(s.versionDir(id), id+".jar") }
func (s store) logConfig(v *version) string {
	return s.path("assets", "log_configs", filepath.Base(v.Logging["client"].File.ID))
}

// install downloads everything one version needs. With full set, files
// already on disk are compared by hash and replaced when damaged.
func (s store) install(ctx context.Context, e manifestEntry, full bool, stage func(string) *progress) (*version, error) {
	p := stage("Читаю описание версии")
	v, err := s.loadVersion(ctx, e)
	if err != nil {
		return nil, err
	}
	client, ok := v.Downloads["client"]
	if !ok {
		return nil, errors.New("у этой версии нет клиента для скачивания")
	}
	var ai assetIndex
	a := v.AssetIndex
	if a.URL != "" {
		err := readJSON(ctx, file{URL: a.URL, Path: s.path("assets", "indexes", a.ID+".json"), SHA1: a.SHA1, Size: a.Size}, &ai)
		if err != nil {
			return nil, err
		}
	}

	p = stage("Скачиваю Java")
	if err := s.installJava(ctx, component(v), full, p); err != nil {
		return nil, err
	}

	p = stage("Скачиваю игру")
	files, natives, unpack, err := s.libraryFiles(v)
	if err != nil {
		return nil, err
	}
	files = append(files, natives...)
	files = append(files, file{URL: client.URL, Path: s.clientJar(e.ID), SHA1: client.SHA1, Size: client.Size})
	if l, ok := v.Logging["client"]; ok {
		files = append(files, file{URL: l.File.URL, Path: s.logConfig(v), SHA1: l.File.SHA1, Size: l.File.Size})
	}
	for _, o := range ai.Objects {
		if len(o.Hash) != 40 || strings.ContainsAny(o.Hash, `/\.`) {
			return nil, errors.New("повреждён список ресурсов")
		}
		files = append(files, file{URL: resourcesURL + o.Hash[:2] + "/" + o.Hash, Path: s.object(o.Hash), SHA1: o.Hash, Size: o.Size})
	}
	if err := fetchAll(ctx, files, full, p); err != nil {
		return nil, err
	}

	stage("Распаковываю")
	ndir := filepath.Join(s.versionDir(e.ID), "natives")
	if err := os.MkdirAll(ndir, 0o755); err != nil {
		return nil, err
	}
	for _, n := range unpack {
		if err := unzipNatives(n, ndir); err != nil {
			return nil, err
		}
	}
	// Versions before 1.7.3 read assets by name rather than by hash.
	var named string
	if ai.MapToResources {
		named = filepath.Join(s.gameDir(e.ID), "resources")
	} else if ai.Virtual {
		named = s.virtualAssets(v)
	}
	if named != "" {
		for name, o := range ai.Objects {
			dst, err := inside(named, name)
			if err != nil {
				return nil, err
			}
			if (file{Path: dst, Size: o.Size, SHA1: o.Hash}).present(full) {
				continue
			}
			in, err := os.Open(s.object(o.Hash))
			if err != nil {
				return nil, err
			}
			err = writeFrom(dst, in)
			in.Close()
			if err != nil {
				return nil, err
			}
		}
	}
	if err := os.MkdirAll(s.gameDir(e.ID), 0o755); err != nil {
		return nil, err
	}
	return v, os.WriteFile(s.marker(e.ID), nil, 0o644)
}

func (s store) virtualAssets(v *version) string {
	return s.path("assets", "virtual", v.AssetIndex.ID)
}
