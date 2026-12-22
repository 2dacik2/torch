package main

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ncruces/zenity"
)

// outputLog is what the game prints, kept in the version's folder.
const outputLog = "torch-output.log"

const appVersion = "1.7.0"

//go:embed ui
var uiFiles embed.FS

type settings struct {
	MemoryMB int    `json:"memoryMB"`
	ClientID string `json:"clientId"`
	Last     string `json:"last"`    // the version used last, selected on the next start
	DataDir  string `json:"dataDir"` // where versions are kept; empty for the launcher's own folder
	Look     look   `json:"look"`
}

type job struct {
	ID     string
	Play   bool
	P      *progress
	cancel context.CancelFunc
}

type app struct {
	conf   string // settings and the account
	token  string
	window uintptr // owner of the folder dialog
	exe    string  // this program's file
	quit   func()

	updating sync.Mutex // held for a whole check

	store store // changes only under mu, and never during a job

	mu       sync.Mutex
	settings settings
	acc      *account
	man      *manifest
	manErr   string
	offline  bool
	job      *job
	playtime playtime
	crash    *crash // the last one, until the game is started again
	crashes  int
	update   *release // in place, starts working after a restart
	running  string
	proc     *os.Process
	login    *deviceCode
	loginOff context.CancelFunc
	err      string
	errSeq   int
	lastSeen time.Time
}

func newApp(root string) (*app, error) {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	b := make([]byte, 24)
	rand.Read(b)
	a := &app{conf: root, store: store{root, currentPlatform()}, token: hex.EncodeToString(b), lastSeen: time.Now()}
	a.quit = func() { os.Exit(0) }
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	a.exe = exe
	a.settings.MemoryMB, a.settings.Look = defaultMemory(), defaultLook
	if b, err := os.ReadFile(filepath.Join(a.conf, "settings.json")); err == nil {
		json.Unmarshal(b, &a.settings)
	}
	a.settings.MemoryMB = clampMemory(a.settings.MemoryMB)
	if !a.settings.Look.valid() {
		a.settings.Look = defaultLook
	}
	if d := a.settings.DataDir; d != "" {
		if writable(d) == nil {
			a.store.root = d
		} else {
			a.err, a.errSeq = "папка с версиями недоступна: "+d+". Подключите диск и перезапустите Torch или выберите другую папку в настройках", 1
		}
	}
	a.loadPlaytime()
	if b, err := os.ReadFile(filepath.Join(a.conf, "account.dat")); err == nil {
		if b, err = unprotect(b); err == nil {
			var acc account
			if json.Unmarshal(b, &acc) == nil && acc.Name != "" {
				a.acc = &acc
			}
		}
	}
	return a, nil
}

func defaultMemory() int { return min(4096, clampMemory(totalMemoryMB()/2)) }

// clampMemory leaves at least a gigabyte to Windows and keeps to the
// half-gigabyte steps of the slider.
func clampMemory(mb int) int {
	return max(1024, min(mb, totalMemoryMB()-1024)/512*512)
}

func (a *app) fail(err error) {
	if err == nil || errors.Is(err, context.Canceled) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.err = err.Error()
	a.errSeq++
}

// loadManifest takes the version list from Mojang, or the copy saved last
// time when there is no connection.
func (a *app) loadManifest(ctx context.Context) {
	saved := filepath.Join(a.conf, "manifest.json")
	var m manifest
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	offline := false
	res, err := get(ctx, manifestURL)
	if err == nil {
		err = json.NewDecoder(res.Body).Decode(&m)
		res.Body.Close()
	}
	if err == nil && len(m.Versions) > 0 {
		if b, err := json.Marshal(m); err == nil {
			writeAtomic(saved, b)
		}
	} else {
		offline = true
		m = manifest{}
		if b, e := os.ReadFile(saved); e == nil {
			json.Unmarshal(b, &m)
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.offline = offline
	a.manErr = ""
	if len(m.Versions) > 0 {
		a.man = &m
	} else {
		a.manErr = "Не удалось загрузить список версий. Проверьте интернет."
	}
}

func (a *app) entry(id string) (manifestEntry, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.man != nil {
		for _, e := range a.man.Versions {
			if e.ID == id && filepath.IsLocal(id) && !strings.ContainsAny(id, `/\`) {
				return e, nil
			}
		}
	}
	return manifestEntry{}, errors.New("нет такой версии")
}

var errBusy = errors.New("уже идёт установка, дождитесь её конца")

// start installs a version in the background and, with play set, runs it.
func (a *app) start(e manifestEntry, full, play bool) error {
	ctx, cancel := context.WithCancel(context.Background())
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.job != nil {
		cancel()
		return errBusy
	}
	if play && a.running != "" {
		cancel()
		return errors.New("игра уже запущена")
	}
	if play && a.acc == nil && e.ReleaseTime.Before(demoSince) {
		cancel()
		return errors.New("у этой версии нет демо-режима: войдите в аккаунт или запустите её через официальный лаунчер")
	}
	a.settings.Last = e.ID
	if err := a.saveSettings(); err != nil {
		cancel()
		return err
	}
	a.job = &job{ID: e.ID, Play: play, P: &progress{Stage: "Начинаю"}, cancel: cancel}
	go func() {
		defer cancel()
		err := a.run(ctx, e, full, play)
		a.mu.Lock()
		a.job = nil
		a.mu.Unlock()
		a.fail(err)
	}()
	return nil
}

// saveSettings is called with the lock held.
func (a *app) saveSettings() error {
	b, err := json.Marshal(a.settings)
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(a.conf, "settings.json"), b)
}

func (a *app) stage(name string) *progress {
	p := &progress{Stage: name}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.job != nil {
		a.job.P = p
	}
	return p
}

func (a *app) run(ctx context.Context, e manifestEntry, full, play bool) error {
	v, err := a.store.install(ctx, e, full, a.stage)
	if err != nil || !play {
		return err
	}
	a.stage("Запускаю")
	pl, err := a.player(ctx)
	if err != nil {
		return err
	}
	a.mu.Lock()
	mem := a.settings.MemoryMB
	a.mu.Unlock()
	args, err := a.store.command(v, pl, mem)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return a.launch(e.ID, args)
}

func (a *app) player(ctx context.Context) (player, error) {
	a.mu.Lock()
	acc, clientID := a.acc, a.settings.ClientID
	a.mu.Unlock()
	if acc == nil {
		return player{Name: "Player", UUID: strings.Repeat("0", 32), Demo: true}, nil
	}
	if time.Until(acc.Expires) < 10*time.Minute {
		fresh, err := refreshLogin(ctx, clientID, acc)
		var ae *apiError
		if errors.As(err, &ae) && ae.Status < 500 {
			return player{}, errors.New("вход в аккаунт устарел, войдите заново")
		}
		if err == nil {
			if err := a.setAccount(fresh); err != nil {
				return player{}, err
			}
			acc = fresh
		}
		// Without a connection the known player still gets single player.
	}
	return player{Name: acc.Name, UUID: acc.UUID, Token: acc.Token, XUID: acc.XUID}, nil
}

func (a *app) setAccount(acc *account) error {
	path := filepath.Join(a.conf, "account.dat")
	a.mu.Lock()
	a.acc = acc
	a.mu.Unlock()
	if acc == nil {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	b, err := json.Marshal(acc)
	if err != nil {
		return err
	}
	if b, err = protect(b); err != nil {
		return err
	}
	return writeAtomic(path, b)
}

func (a *app) launch(id string, args []string) error {
	dir := a.store.gameDir(id)
	logPath := filepath.Join(dir, outputLog)
	log, err := os.Create(logPath)
	if err != nil {
		return err
	}
	defer log.Close()
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, log, log
	started := time.Now()
	if err := cmd.Start(); err != nil {
		a.setCrash(brokenJava(id, err))
		return nil
	}
	a.mu.Lock()
	mem := a.settings.MemoryMB
	a.running, a.proc, a.crash = id, cmd.Process, nil
	a.startSession(id, cmd.Process.Pid)
	playing := a.playtime.Session
	a.mu.Unlock()
	go func() {
		over := make(chan struct{})
		go a.countSession(playing, over)
		cmd.Wait()
		close(over)
		a.mu.Lock()
		stopped := a.proc == nil
		a.running, a.proc = "", nil
		a.mu.Unlock()
		if stopped {
			return
		}
		ev := collect(dir, logPath, started, cmd.ProcessState.ExitCode())
		if ev.failed() {
			a.setCrash(diagnose(ev, id, mem))
		}
	}()
	return nil
}

func (a *app) beginLogin() error {
	a.mu.Lock()
	id, busy := a.settings.ClientID, a.login != nil
	a.mu.Unlock()
	if busy {
		return nil
	}
	if id == "" {
		return errors.New("сначала укажите Client ID в настройках")
	}
	d, err := startLogin(context.Background(), id)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.mu.Lock()
	a.login, a.loginOff = &d, cancel
	a.mu.Unlock()
	go func() {
		defer cancel()
		acc, err := waitLogin(ctx, id, d)
		a.mu.Lock()
		if a.login == &d {
			a.login = nil
		}
		a.mu.Unlock()
		if err == nil {
			err = a.setAccount(acc)
		}
		a.fail(err)
	}()
	return nil
}

func (a *app) busyWith(id string) bool {
	return a.running == id || a.job != nil && a.job.ID == id
}

var guid = regexp.MustCompile(`^[0-9a-fA-F-]{36}$`)

type request struct {
	ID   string `json:"id"`
	Path string `json:"path"`
	Move bool   `json:"move"`
	settings
}

func (a *app) action(name, id string, body request) error {
	switch name {
	case "cancel":
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.job != nil {
			a.job.cancel()
		}
		return nil
	case "stop":
		a.mu.Lock()
		defer a.mu.Unlock()
		if p := a.proc; p != nil {
			a.proc = nil
			return p.Kill()
		}
		return nil
	case "refresh":
		a.loadManifest(context.Background())
		return nil
	case "login":
		return a.beginLogin()
	case "login-open":
		return openURL("https://www.microsoft.com/link")
	case "login-cancel":
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.loginOff != nil {
			a.loginOff()
		}
		a.login = nil
		return nil
	case "logout":
		return a.setAccount(nil)
	case "settings":
		body.ClientID = strings.TrimSpace(body.ClientID)
		if body.ClientID != "" && !guid.MatchString(body.ClientID) {
			return errors.New("Client ID должен выглядеть так: 00000000-0000-0000-0000-000000000000")
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		a.settings.MemoryMB, a.settings.ClientID = clampMemory(body.MemoryMB), body.ClientID
		return a.saveSettings()
	case "game-folder":
		return openFolder(a.files().root)
	case "driver":
		return openURL("https://aka.ms/mcdriver")
	case "report":
		return a.openReport()
	case "look":
		return a.setLook(body.Look)
	case "picture-remove":
		if err := os.Remove(a.picturePath()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	case "update-check":
		return a.checkUpdate(context.Background())
	case "restart":
		return a.restart()
	case "data-dir":
		return a.setDataDir(body.Path, body.Move)
	}

	e, err := a.entry(id)
	if err != nil {
		return err
	}
	switch name {
	case "install":
		return a.start(e, false, false)
	case "repair":
		return a.start(e, true, false)
	case "play":
		return a.start(e, false, true)
	case "repair-play":
		return a.start(e, true, true)
	case "delete":
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.busyWith(id) {
			return errors.New("версия сейчас используется")
		}
		return os.RemoveAll(a.store.versionDir(id))
	case "folder":
		dir := a.files().gameDir(id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		return openFolder(dir)
	case "official":
		if officialRunning() {
			return errors.New("закройте официальный лаунчер и нажмите ещё раз, иначе он сотрёт новый профиль")
		}
		dir := a.files().gameDir(id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		a.mu.Lock()
		mem := a.settings.MemoryMB
		a.mu.Unlock()
		if err := addOfficialProfile(officialDir(), id, dir, mem); err != nil {
			return err
		}
		return openOfficial()
	}
	return errors.New("неизвестная команда")
}

func (a *app) state() map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.lastSeen = time.Now()
	s := map[string]any{
		"running": a.running, "offline": a.offline, "loaded": a.man != nil, "listError": a.manErr,
		"settings": a.settings, "maxMemory": clampMemory(1 << 30), "totalMemory": totalMemoryMB(), "error": a.err, "errorSeq": a.errSeq,
		"version": appVersion, "root": a.store.root, "defaultRoot": a.conf, "hasData": hasData(a.store.root), "picture": a.pictureStamp(), "played": a.playedNow(),
	}
	if a.crash != nil {
		s["crash"] = a.crash
	}
	if a.update != nil {
		s["update"] = map[string]string{"version": a.update.Version, "notes": a.update.Notes}
	}
	if a.acc != nil {
		s["account"] = a.acc.Name
	}
	if a.login != nil {
		s["login"] = map[string]string{"code": a.login.UserCode, "url": a.login.URL}
	}
	if a.job != nil {
		s["job"] = map[string]any{"id": a.job.ID, "play": a.job.Play, "stage": a.job.P.Stage,
			"done": a.job.P.Done.Load(), "total": a.job.P.Total.Load()}
	}
	installed := []string{}
	dirs, _ := os.ReadDir(a.store.path("versions"))
	for _, d := range dirs {
		if a.store.installed(d.Name()) {
			installed = append(installed, d.Name())
		}
	}
	s["installed"] = installed
	return s
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(v)
}

// handler serves the window. Any site open in a browser can reach a local
// port, so API calls need the token that only our own page is given.
func (a *app) handler() http.Handler {
	ui, _ := fs.Sub(uiFiles, "ui")
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(ui))
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) { reply(w, a.state()) })
	mux.HandleFunc("GET /api/versions", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		reply(w, map[string]any{"manifest": a.man, "demoSince": demoSince})
	})
	mux.HandleFunc("POST /api/do/{name}", func(w http.ResponseWriter, r *http.Request) {
		var b request
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&b); err != nil {
			http.Error(w, "bad request", 400)
			return
		}
		out := map[string]string{}
		if err := a.action(r.PathValue("name"), b.ID, b); err != nil {
			out["error"] = err.Error()
		}
		reply(w, out)
	})
	mux.HandleFunc("GET /api/picture", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, a.picturePath())
	})
	mux.HandleFunc("POST /api/picture", func(w http.ResponseWriter, r *http.Request) {
		out := map[string]string{}
		if err := a.savePicture(r.Body); err != nil {
			out["error"] = err.Error()
		}
		reply(w, out)
	})
	mux.HandleFunc("POST /api/pick-folder", func(w http.ResponseWriter, r *http.Request) {
		opts := []zenity.Option{zenity.Directory(), zenity.Title("Папка для версий"), zenity.Filename(a.files().root + string(filepath.Separator))}
		if a.window != 0 {
			opts = append(opts, zenity.Attach(a.window))
		}
		path, err := zenity.SelectFile(opts...)
		out := map[string]string{"path": path}
		if err != nil && !errors.Is(err, zenity.ErrCanceled) {
			out["error"] = "окно выбора не открылось, впишите путь вручную"
		}
		reply(w, out)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.Host)
		if host != "127.0.0.1" || strings.HasPrefix(r.URL.Path, "/api/") && r.Header.Get("X-Torch") != a.token {
			http.Error(w, "forbidden", 403)
			return
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' blob:; frame-ancestors 'none'")
		mux.ServeHTTP(w, r)
	})
}

func (a *app) serve() (string, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	go http.Serve(l, a.handler())
	os.Remove(a.exe + ".old")
	go a.loadManifest(context.Background())
	go a.keepUpdated()
	return "http://" + l.Addr().String() + "/#" + a.token, nil
}

// waitUnused returns once the page has been closed and nothing is going on.
func (a *app) waitUnused() {
	for range time.Tick(5 * time.Second) {
		a.mu.Lock()
		idle := a.job == nil && a.running == "" && time.Since(a.lastSeen) > 3*time.Minute
		a.mu.Unlock()
		if idle {
			return
		}
	}
}
