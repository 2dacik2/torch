package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// releasesURL is where new versions are published, each with latest.json and
// the program. A variable so that tests can stand in for GitHub.
var releasesURL = "https://github.com/2dacik2/torch/releases/"

const updateProgram = "Torch.exe"

const restartFlag = "--updated"

type release struct {
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
	Notes   string `json:"notes"`
}

// newer compares versions such as 1.10.0 and 1.9.2 number by number.
// Anything that is not three numbers is never newer.
func newer(a, b string) bool {
	x, y := strings.Split(a, "."), strings.Split(b, ".")
	if len(x) != 3 || len(y) != 3 {
		return false
	}
	var n, m [3]int
	for i := range x {
		var err1, err2 error
		n[i], err1 = strconv.Atoi(x[i])
		m[i], err2 = strconv.Atoi(y[i])
		if err1 != nil || err2 != nil {
			return false
		}
	}
	return slices.Compare(n[:], m[:]) > 0
}

func latestRelease(ctx context.Context) (r release, err error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res, err := get(ctx, releasesURL+"latest/download/latest.json")
	if err != nil {
		return r, err
	}
	defer res.Body.Close()
	return r, json.NewDecoder(io.LimitReader(res.Body, 1<<16)).Decode(&r)
}

// putUpdate downloads r next to the running program and swaps the two.
// Windows lets a running program be renamed but not overwritten, so the old
// one steps aside as .old and is deleted on the next start.
func putUpdate(ctx context.Context, r release, exe string) error {
	next, old := exe+".new", exe+".old"
	defer os.Remove(next)
	var n atomic.Int64
	// Taken by version, so that a release published this very moment cannot
	// mix the description of one version with the program of another.
	url := releasesURL + "download/v" + r.Version + "/" + updateProgram
	if err := fetch(ctx, file{URL: url, Path: next, Exec: true}, &n); err != nil {
		return err
	}
	b, err := os.ReadFile(next)
	if err != nil {
		return err
	}
	if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != strings.ToLower(r.SHA256) {
		return errors.New("файл скачался повреждённым")
	}
	os.Remove(old)
	if err := os.Rename(exe, old); err != nil {
		return err
	}
	if err := os.Rename(next, exe); err != nil {
		return errors.Join(err, os.Rename(old, exe))
	}
	return nil
}

func (a *app) checkUpdate(ctx context.Context) error {
	a.updating.Lock()
	defer a.updating.Unlock()
	r, err := latestRelease(ctx)
	if err != nil {
		return errors.New("не удалось проверить обновления. Проверьте интернет и попробуйте позже")
	}
	a.mu.Lock()
	have := appVersion
	if a.update != nil {
		have = a.update.Version
	}
	a.mu.Unlock()
	if !newer(r.Version, have) {
		return nil
	}
	if err := putUpdate(ctx, r, a.exe); err != nil {
		return fmt.Errorf("не удалось обновить Torch: %w", err)
	}
	a.mu.Lock()
	a.update = &r
	a.mu.Unlock()
	return nil
}

// keepUpdated looks for a new version now and then while Torch is open. It
// stays quiet about failures: the check in the settings reports them.
func (a *app) keepUpdated() {
	for {
		a.checkUpdate(context.Background())
		time.Sleep(time.Hour)
	}
}

func (a *app) restart() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.job != nil || a.running != "" {
		return errors.New("сначала дождитесь конца установки и закройте игру")
	}
	if err := exec.Command(a.exe, restartFlag).Start(); err != nil {
		return err
	}
	go a.quit()
	return nil
}
