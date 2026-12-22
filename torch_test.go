package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type obj = map[string]any

// fakeMojang serves one tiny version and counts requests by path.
type fakeMojang struct {
	*httptest.Server
	files map[string][]byte
	hits  map[string]int
}

func (f *fakeMojang) put(path string, body []byte) obj {
	f.files[path] = body
	s := sha1.Sum(body)
	return obj{"url": f.URL + path, "sha1": hex.EncodeToString(s[:]), "size": len(body), "path": strings.TrimPrefix(path, "/lib/")}
}
func (f *fakeMojang) putJSON(path string, v any) obj {
	b, _ := json.Marshal(v)
	return f.put(path, b)
}

func newFake(t *testing.T, plat platform) (*fakeMojang, manifestEntry) {
	f := &fakeMojang{files: map[string][]byte{}, hits: map[string]int{}}
	ch := make(chan struct{}, 1)
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ch <- struct{}{}
		f.hits[r.URL.Path]++
		b, ok := f.files[r.URL.Path]
		<-ch
		if !ok {
			w.WriteHeader(404)
			return
		}
		w.Write(b)
	}))
	t.Cleanup(f.Close)

	var z bytes.Buffer
	zw := zip.NewWriter(&z)
	for _, n := range []string{"native.dll", "META-INF/MANIFEST.MF"} {
		w, _ := zw.Create(n)
		w.Write([]byte("x"))
	}
	zw.Close()

	asset := []byte("sound")
	h := sha1.Sum(asset)
	hash := hex.EncodeToString(h[:])
	f.put("/res/"+hash[:2]+"/"+hash, asset)
	idx := f.putJSON("/idx.json", obj{"virtual": true, "objects": obj{
		"sound/a.ogg": obj{"hash": hash, "size": len(asset)}, "sound/b.ogg": obj{"hash": hash, "size": len(asset)}}})
	idx["id"] = "legacy"

	java := filepath.ToSlash(strings.TrimPrefix(store{"", plat}.javaPath("jre-legacy"), filepath.Join("runtime", "jre-legacy")+string(filepath.Separator)))
	rm := f.putJSON("/jre.json", obj{"files": obj{
		"bin": obj{"type": "directory"},
		java:  obj{"type": "file", "executable": true, "downloads": obj{"raw": f.put("/java", []byte("#!/bin/sh\necho \"$@\"\n"))}},
	}})
	f.putJSON("/all.json", obj{runtimeKey(): obj{"jre-legacy": []obj{{"manifest": rm}}}})

	v := f.putJSON("/v.json", obj{
		"id": "1.5.2", "type": "release", "mainClass": "Main", "assetIndex": idx,
		"downloads":          obj{"client": f.put("/client.jar", []byte("client"))},
		"minecraftArguments": "${auth_player_name} ${auth_session} --assetsDir ${game_assets}",
		"libraries": []obj{
			{"name": "a:b:1", "downloads": obj{"artifact": f.put("/lib/a/b/1/b-1.jar", []byte("lib"))}},
			{"name": "no:no:1", "rules": []obj{{"action": "allow", "os": obj{"name": "nowhere"}}},
				"downloads": obj{"artifact": obj{"path": "no.jar", "url": f.URL + "/missing"}}},
			{"name": "n:n:1", "natives": obj{plat.OS: "nat"}, "extract": obj{"exclude": []string{"META-INF/"}},
				"downloads": obj{"classifiers": obj{"nat": f.put("/lib/n.jar", z.Bytes())}}},
		},
	})
	old := []string{runtimesURL, resourcesURL}
	runtimesURL, resourcesURL = f.URL+"/all.json", f.URL+"/res/"
	t.Cleanup(func() { runtimesURL, resourcesURL = old[0], old[1] })
	return f, manifestEntry{ID: "1.5.2", URL: v["url"].(string), SHA1: v["sha1"].(string)}
}

func noStage(string) *progress { return &progress{} }

func TestInstallRepairAndCommand(t *testing.T) {
	s := store{t.TempDir(), currentPlatform()}
	f, e := newFake(t, s.plat)
	ctx := context.Background()
	v, err := s.install(ctx, e, false, noStage)
	if err != nil {
		t.Fatal(err)
	}
	if !s.installed(e.ID) {
		t.Error("not marked installed")
	}
	nat := filepath.Join(s.versionDir(e.ID), "natives")
	if _, err := os.Stat(filepath.Join(nat, "native.dll")); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(nat, "META-INF")); err == nil {
		t.Error("excluded file was unpacked")
	}
	if b, _ := os.ReadFile(s.path("assets", "virtual", "legacy", "sound", "b.ogg")); string(b) != "sound" {
		t.Error("virtual asset missing")
	}

	// Same size, wrong bytes: only a full check notices.
	lib := s.path("libraries", "a", "b", "1", "b-1.jar")
	os.WriteFile(lib, []byte("bad"), 0o644)
	if _, err := s.install(ctx, e, true, noStage); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(lib); string(b) != "lib" {
		t.Error("damaged file was not repaired")
	}
	if f.hits["/client.jar"] != 1 {
		t.Errorf("client downloaded %d times", f.hits["/client.jar"])
	}

	args, err := s.command(v, player{Name: "Имя", UUID: "u", Demo: true}, 2048)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"-Xmx2048M", "Main", "Имя", "token:0:u", "--demo", s.path("assets", "virtual", "legacy")} {
		if !slices.Contains(args, want) {
			t.Errorf("no %q in %q", want, args)
		}
	}
	if cp := args[slices.Index(args, "-cp")+1]; cp != lib+string(os.PathListSeparator)+s.clientJar(e.ID) {
		t.Errorf("classpath %q", cp)
	}
}

func TestDamagedDownloadIsRejected(t *testing.T) {
	s := store{t.TempDir(), currentPlatform()}
	f, _ := newFake(t, s.plat)
	dst := s.path("x")
	var p progress
	if err := fetchOnce(context.Background(), file{URL: f.URL + "/client.jar", Path: dst, SHA1: strings.Repeat("0", 40)}, &p.Done); err == nil {
		t.Error("accepted a wrong hash")
	}
	left, _ := os.ReadDir(s.root)
	if len(left) != 0 || p.Done.Load() != 0 {
		t.Error("left something behind")
	}
}

func TestPathsStayInside(t *testing.T) {
	for _, bad := range []string{"../x", "/etc/x", "a/../../x", ""} {
		if _, err := inside("/root", bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestArgumentsAndRules(t *testing.T) {
	var v version
	err := json.Unmarshal([]byte(`{"id":"26.1","mainClass":"M","arguments":{"game":["--username","${auth_player_name}",
	 {"rules":[{"action":"allow","features":{"is_demo_user":true}}],"value":"--demo"},
	 {"rules":[{"action":"allow","features":{"has_custom_resolution":true}}],"value":["--width","1"]}],
	 "jvm":[{"rules":[{"action":"allow","os":{"name":"windows"}}],"value":"-Dwin"},"-cp","${classpath}"]}}`), &v)
	if err != nil {
		t.Fatal(err)
	}
	s := store{t.TempDir(), platform{OS: "windows", Arch: "x86_64"}}
	args, _ := s.command(&v, player{Name: "N"}, 1024)
	got := strings.Join(args[2:], " ")
	if want := "-Dwin -cp " + s.clientJar("26.1") + " M --username N"; got != want {
		t.Errorf("got %q want %q", got, want)
	}
	rules := []rule{{Action: "allow"}, {Action: "disallow"}}
	rules[1].OS = &struct {
		Name    string `json:"name"`
		Arch    string `json:"arch"`
		Version string `json:"version"`
	}{Name: "osx"}
	if !(platform{OS: "windows"}).allowed(rules, nil) || (platform{OS: "osx"}).allowed(rules, nil) {
		t.Error("disallow rule")
	}
}

func TestOfficialProfileKeepsTheRest(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "launcher_profiles.json")
	if addOfficialProfile(d, "1.0", "g", 2048) == nil {
		t.Error("no launcher, but no error")
	}
	os.WriteFile(p, []byte(`{"profiles":{"mine":{"name":"Мой"}},"settings":{"x":1},"version":3}`), 0o644)
	if err := addOfficialProfile(d, "1.20.1", "g", 3072); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	var doc struct {
		Profiles map[string]map[string]string
		Settings map[string]int
		Version  int
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Profiles["mine"]["name"] != "Мой" || doc.Settings["x"] != 1 || doc.Version != 3 || doc.Profiles["torch-1.20.1"]["lastVersionId"] != "1.20.1" || doc.Profiles["torch-1.20.1"]["javaArgs"] != "-Xmx3072M" {
		t.Errorf("%s", b)
	}
}

func TestAPINeedsToken(t *testing.T) {
	a, err := newApp(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	try := func(host, token string) int {
		r := httptest.NewRequest("GET", "/api/state", nil)
		r.Host = host
		r.Header.Set("X-Torch", token)
		w := httptest.NewRecorder()
		a.handler().ServeHTTP(w, r)
		return w.Code
	}
	if try("127.0.0.1:1", a.token) != 200 || try("127.0.0.1:1", "") != 403 || try("evil.example:1", a.token) != 403 {
		t.Error("wrong access")
	}
}

func TestPlayWithoutAccount(t *testing.T) {
	a, err := newApp(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, e := newFake(t, a.store.plat)
	e.ReleaseTime = demoSince.Add(-time.Hour)
	if a.start(e, false, true) == nil {
		t.Error("a version without demo mode started with no account")
	}
	e.ReleaseTime = demoSince.Add(time.Hour)
	if err := a.start(e, false, true); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(a.store.gameDir(e.ID), "torch-output.log")
	for range 100 {
		if b, _ := os.ReadFile(log); strings.Contains(string(b), "--demo") {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Error("the game did not start in demo mode: ", a.state()["error"])
}

func TestSettingsSurviveRestart(t *testing.T) {
	root := t.TempDir()
	a, err := newApp(root)
	if err != nil {
		t.Fatal(err)
	}
	a.settings.Last = "1.12.2"
	if err := a.action("settings", "", request{settings: settings{MemoryMB: 3072}}); err != nil {
		t.Fatal(err)
	}
	b, err := newApp(root)
	if err != nil {
		t.Fatal(err)
	}
	if b.settings.MemoryMB != 3072 || b.settings.Last != "1.12.2" {
		t.Errorf("%+v", b.settings)
	}
	if got := clampMemory(1 << 30); got >= totalMemoryMB() || got%512 != 0 {
		t.Errorf("too much memory allowed: %d", got)
	}
}

func waitJob(t *testing.T, a *app) {
	t.Helper()
	for range 200 {
		a.mu.Lock()
		done := a.job == nil
		a.mu.Unlock()
		if done {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the job did not end")
}

func TestChooseDataDir(t *testing.T) {
	for _, otherDrive := range []bool{false, true} {
		if otherDrive {
			rename = func(a, b string) error { return errors.New("another drive") }
			defer func() { rename = os.Rename }()
		}
		conf, target := t.TempDir(), t.TempDir()
		a, err := newApp(conf)
		if err != nil {
			t.Fatal(err)
		}
		_, e := newFake(t, a.store.plat)
		if _, err := a.store.install(context.Background(), e, false, noStage); err != nil {
			t.Fatal(err)
		}
		world := filepath.Join("instances", e.ID, "saves", "Мир")
		os.MkdirAll(filepath.Dir(filepath.Join(conf, world)), 0o755)
		os.WriteFile(filepath.Join(conf, world), []byte("w"), 0o644)
		os.WriteFile(filepath.Join(target, "photo.jpg"), []byte("p"), 0o644)

		if err := a.setDataDir(target, true); err != nil {
			t.Fatal(err)
		}
		waitJob(t, a)
		root := filepath.Join(target, "Torch") // the picked folder was not empty
		if a.store.root != root || a.err != "" || !a.store.installed(e.ID) {
			t.Fatalf("root %q, error %q", a.store.root, a.err)
		}
		if b, _ := os.ReadFile(filepath.Join(root, world)); string(b) != "w" {
			t.Error("the world did not move")
		}
		if hasData(conf) {
			t.Error("old files were left behind")
		}
		b, err := newApp(conf)
		if err != nil || b.store.root != root || !b.store.installed(e.ID) {
			t.Error("the folder is forgotten after a restart")
		}
		if err := b.setDataDir("", true); err != nil {
			t.Fatal(err)
		}
		waitJob(t, b)
		if b.store.root != conf || b.settings.DataDir != "" || !b.store.installed(e.ID) {
			t.Error("could not go back to the usual folder")
		}
	}
}

func TestStoppedMoveKeepsEverything(t *testing.T) {
	from, to := t.TempDir(), t.TempDir()
	for _, d := range dataDirs {
		os.MkdirAll(filepath.Join(from, d), 0o755)
		os.WriteFile(filepath.Join(from, d, "f"), []byte("x"), 0o644)
	}
	n := 0
	rename = func(a, b string) error {
		if n++; n < 3 {
			return os.Rename(a, b)
		}
		return errors.New("another drive")
	}
	defer func() { rename = os.Rename }()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := moveData(ctx, from, to, &progress{}); err == nil {
		t.Fatal("no error")
	}
	for _, d := range dataDirs {
		if b, _ := os.ReadFile(filepath.Join(from, d, "f")); string(b) != "x" {
			t.Errorf("%s was lost", d)
		}
	}
	if hasData(to) {
		t.Error("copies were left in the new folder")
	}
}

func TestBadDataDirs(t *testing.T) {
	a, err := newApp(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(a.conf, "plain"), nil, 0o644)
	for _, bad := range []string{"relative", filepath.Join(a.conf, "versions", "x"), filepath.Join(a.conf, "plain")} {
		if a.setDataDir(bad, false) == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	full := t.TempDir()
	os.MkdirAll(filepath.Join(full, "versions", "1.0"), 0o755)
	if _, _, err := moveData(context.Background(), a.conf, full, &progress{}); err == nil {
		t.Error("would overwrite another Torch folder")
	}
}

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{"1.10.0", "1.9.2", true}, {"1.3.0", "1.3.0", false}, {"1.2.9", "1.3.0", false}, {"2.0.0", "1.9.9", true}, {"", "1.0.0", false}, {"9.x.0", "1.0.0", false}} {
		if newer(c.a, c.b) != c.want {
			t.Errorf("newer(%q, %q)", c.a, c.b)
		}
	}
}

func TestSelfUpdate(t *testing.T) {
	a, err := newApp(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f, _ := newFake(t, a.store.plat)
	usual := releasesURL
	releasesURL = f.URL + "/"
	defer func() { releasesURL = usual }()
	a.exe = filepath.Join(t.TempDir(), "Torch.exe")
	os.WriteFile(a.exe, []byte("old"), 0o755)
	is := func(want string) {
		t.Helper()
		if b, _ := os.ReadFile(a.exe); string(b) != want {
			t.Errorf("program is %q, want %q", b, want)
		}
		if _, err := os.Stat(a.exe + ".new"); err == nil {
			t.Error("the download was left behind")
		}
	}
	program := []byte("new")
	sum := sha256.Sum256(program)
	f.put("/download/v99.0.0/"+updateProgram, program)
	offer := func(version, hash string) {
		f.putJSON("/latest/download/latest.json", release{Version: version, SHA256: hash})
	}
	good := hex.EncodeToString(sum[:])

	if a.checkUpdate(context.Background()) == nil {
		t.Error("said there are no updates when it could not look")
	}
	offer(appVersion, good)
	if err := a.checkUpdate(context.Background()); err != nil {
		t.Error(err)
	}
	is("old")
	offer("99.0.0", strings.Repeat("0", 64))
	if a.checkUpdate(context.Background()) == nil {
		t.Error("accepted a damaged program")
	}
	is("old")
	if a.update != nil {
		t.Error("announced an update that was not made")
	}
	offer("99.0.0", good)
	if err := a.checkUpdate(context.Background()); err != nil {
		t.Fatal(err)
	}
	is("new")
	if a.update == nil || a.update.Version != "99.0.0" {
		t.Error("the window is not told")
	}
	if b, _ := os.ReadFile(a.exe + ".old"); string(b) != "old" {
		t.Error("the running program was not set aside")
	}
}

func TestLook(t *testing.T) {
	conf := t.TempDir()
	a, err := newApp(conf)
	if err != nil {
		t.Fatal(err)
	}
	if a.settings.Look != defaultLook {
		t.Errorf("first look %+v", a.settings.Look)
	}
	want := look{Theme: "nether", Accent: "#12ab9f", Dim: 70}
	if err := a.action("look", "", request{settings: settings{Look: want}}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []look{{Theme: "x"}, {Theme: "coal", Accent: "red"}, {Theme: "coal", Dim: 100}} {
		if a.setLook(bad) == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	if a.savePicture(strings.NewReader("<svg onload=x>")) == nil {
		t.Error("accepted something that is not a picture")
	}
	if a.pictureStamp() != 0 {
		t.Error("a refused picture was kept")
	}
	if err := a.savePicture(strings.NewReader("\x89PNG\r\n\x1a\nrest")); err != nil {
		t.Error(err)
	}
	b, err := newApp(conf)
	if err != nil {
		t.Fatal(err)
	}
	if b.settings.Look != want || b.pictureStamp() == 0 {
		t.Error("the look is forgotten after a restart")
	}
}

func TestDiagnose(t *testing.T) {
	half := clampMemory(4096)
	for name, c := range map[string]struct {
		ev     evidence
		action string
		memory int
	}{
		"heap":           {evidence{report: "Description: Unexpected error\n\njava.lang.OutOfMemoryError: Java heap space\n\tat a.b(X)"}, "memory", clampMemory(half + 2048)},
		"no free memory": {evidence{log: "Error occurred during initialization of VM\nCould not reserve enough space for 4194304KB object heap"}, "memory", 2048},
		"java says so":   {evidence{jvm: "# There is insufficient memory for the Java Runtime Environment to continue."}, "memory", 2048},
		"driver crash":   {evidence{jvm: "# Problematic frame:\n# C  [ig9icd64.dll+0x1234]"}, "driver", 0},
		"no opengl":      {evidence{report: "Description: Initializing game\n\njava.lang.IllegalStateException: GLFW error 65542: WGL: The driver does not appear to support OpenGL"}, "driver", 0},
		"main class":     {evidence{log: "Error: Could not find or load main class net.minecraft.client.main.Main"}, "repair", 0},
		"world":          {evidence{report: "Description: Ticking entity\n\njava.lang.NullPointerException: x"}, "folder", 0},
		"disk":           {evidence{log: "java.io.IOException: No space left on device"}, "settings", 0},
		"windows fault":  {evidence{exit: 0xC0000005}, "driver", 0},
		"unknown":        {evidence{exit: 1}, "repair", 0},
		// A report outweighs the harmless errors that every log has.
		"report first": {evidence{report: "Description: Ticking entity\n\njava.lang.NullPointerException", log: "java.lang.UnsatisfiedLinkError: narrator"}, "folder", 0},
	} {
		got := diagnose(c.ev, "1.20.1", half)
		if got.Action != c.action || got.Memory != c.memory || got.Title == "" || got.Why == "" || got.Fix == "" {
			t.Errorf("%s: %+v", name, got)
		}
	}
	got := diagnose(evidence{report: "Description: Ticking entity\n\njava.lang.NullPointerException: Cannot invoke\n\tat x"}, "1", half)
	if got.Detail != "Ticking entity\njava.lang.NullPointerException: Cannot invoke" {
		t.Errorf("detail %q", got.Detail)
	}
}

func TestCollectIgnoresOldReports(t *testing.T) {
	dir := t.TempDir()
	os.Mkdir(filepath.Join(dir, "crash-reports"), 0o755)
	old, fresh := filepath.Join(dir, "crash-reports", "a.txt"), filepath.Join(dir, "crash-reports", "b.txt")
	os.WriteFile(old, []byte("old"), 0o644)
	os.Chtimes(old, time.Now().Add(-time.Hour), time.Now().Add(-time.Hour))
	if ev := collect(dir, "log", time.Now(), 1); ev.report != "" || ev.path != "log" {
		t.Errorf("took an old report: %+v", ev)
	}
	os.WriteFile(fresh, []byte("new\n-- System Details --\nOutOfMemoryError"), 0o644)
	if ev := collect(dir, "log", time.Now(), 1); ev.report != "new\n" || ev.path != fresh {
		t.Errorf("%+v", ev)
	}
}

func TestGraphicsWindowIsACrash(t *testing.T) {
	log := `<log4j:Throwable><![CDATA[com.mojang.blaze3d.platform.Window$WindowInitFailed: No supported graphics backend was found.`
	ev := evidence{log: log}
	if c := diagnose(ev, "26.4.1", 4096); !ev.failed() || c.Action != "driver" || !strings.HasPrefix(c.Detail, "com.mojang.blaze3d") {
		t.Errorf("%+v", c)
	}
	if (evidence{log: "Stopping!"}).failed() {
		t.Error("a normal exit looks like a crash")
	}
}

func TestPlaytime(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	s := session{ID: "1.0", Seen: t0}
	for i := 1; i <= 6; i++ {
		s.count(t0.Add(time.Duration(i) * countEvery))
	}
	if s.Seconds != 60 {
		t.Errorf("counted %d s in a minute", s.Seconds)
	}
	s.count(t0.Add(9 * time.Hour)) // the computer slept
	if s.Seconds > 80 {
		t.Errorf("counted sleep: %d s", s.Seconds)
	}
	p := playtime{Versions: map[string]played{"1.0": {Seconds: 100}}, Session: &s}
	p.finish()
	if p.Versions["1.0"].Seconds != 100+s.Seconds || p.Session != nil {
		t.Errorf("%+v", p)
	}
}

func TestPlaytimeAfterTorchWasClosed(t *testing.T) {
	conf := t.TempDir()
	seen := time.Now().Add(-time.Hour).Round(0)
	b, _ := json.Marshal(playtime{Versions: map[string]played{"1.0": {Seconds: 5}}, Session: &session{ID: "1.0", PID: 1 << 30, Started: seen, Seconds: 60, Seen: seen}})
	os.WriteFile(filepath.Join(conf, "playtime.json"), b, 0o600)
	log := filepath.Join(conf, "instances", "1.0", outputLog)
	os.MkdirAll(filepath.Dir(log), 0o755)
	os.WriteFile(log, nil, 0o644)
	os.Chtimes(log, seen.Add(30*time.Minute), seen.Add(30*time.Minute))
	for range 2 { // the second start must not add it again
		a, err := newApp(conf)
		if err != nil {
			t.Fatal(err)
		}
		if got := a.playedNow()["1.0"].Seconds; got < 5+60+1799 || got > 5+60+1801 {
			t.Errorf("played %d s", got)
		}
	}
	os.WriteFile(filepath.Join(conf, "playtime.json"), []byte("{oops"), 0o600)
	if a, err := newApp(conf); err != nil || len(a.playedNow()) != 0 {
		t.Error("a damaged file stops Torch")
	}
}
