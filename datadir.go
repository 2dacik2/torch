package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// dataDirs is everything that moves with the chosen folder. Settings and the
// account stay in the launcher's own folder.
var dataDirs = []string{"versions", "instances", "libraries", "assets", "runtime"}

var rename = os.Rename // replaced in tests to act like another drive

func hasData(dir string) bool {
	for _, d := range dataDirs {
		if l, err := os.ReadDir(filepath.Join(dir, d)); err == nil && len(l) > 0 {
			return true
		}
	}
	return false
}

// dataRoot turns the folder the person picked into the one to use: a folder
// with other things in it gets a Torch folder inside, so nothing is mixed up.
func dataRoot(picked, current string) (string, error) {
	picked = strings.TrimSpace(picked)
	if !filepath.IsAbs(picked) {
		return "", errors.New(`укажите полный путь к папке, например D:\Games`)
	}
	picked = filepath.Clean(picked)
	if same(picked, current) {
		return current, nil
	}
	l, err := os.ReadDir(picked)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", errors.New("эту папку не получается открыть")
	}
	if len(l) > 0 && !hasData(picked) {
		picked = filepath.Join(picked, "Torch")
	}
	if same(picked, current) {
		return current, nil
	}
	for _, d := range dataDirs {
		rel, err := filepath.Rel(filepath.Join(current, d), picked)
		if err == nil && filepath.IsLocal(rel) {
			return "", errors.New("эта папка внутри данных самого лаунчера, выберите другую")
		}
	}
	return picked, writable(picked)
}

func same(a, b string) bool {
	x, err1 := os.Stat(a)
	y, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(x, y)
}

func writable(dir string) error {
	err := os.MkdirAll(dir, 0o755)
	if err == nil {
		var f *os.File
		if f, err = os.CreateTemp(dir, ".torch-*"); err == nil {
			f.Close()
			err = os.Remove(f.Name())
		}
	}
	if err != nil {
		return fmt.Errorf("в папку %s нельзя записывать файлы, выберите другую", dir)
	}
	return nil
}

// moveData brings the data folders from one place to another. On an error
// everything is put back. The returned function deletes what was left behind
// on the old drive; call it once the new place is saved.
func moveData(ctx context.Context, from, to string, p *progress) (cleanup, undo func(), err error) {
	if hasData(to) {
		return nil, nil, errors.New("в этой папке уже есть данные Torch: снимите галочку переноса, чтобы просто переключиться на неё")
	}
	var renamed, copied []string
	undo = func() {
		for _, d := range copied {
			os.RemoveAll(filepath.Join(to, d))
		}
		for _, d := range renamed {
			os.Rename(filepath.Join(to, d), filepath.Join(from, d))
		}
	}
	var pending []string
	for _, d := range dataDirs {
		src, dst := filepath.Join(from, d), filepath.Join(to, d)
		if _, err := os.Stat(src); err != nil {
			continue
		}
		os.Remove(dst) // an empty one would be in the way
		if rename(src, dst) == nil {
			renamed = append(renamed, d)
			continue
		}
		pending = append(pending, d)
		filepath.WalkDir(src, func(_ string, e fs.DirEntry, err error) error {
			if err == nil && e.Type().IsRegular() {
				if i, err := e.Info(); err == nil {
					p.Total.Add(i.Size())
				}
			}
			return nil
		})
	}
	for _, d := range pending {
		copied = append(copied, d)
		if err := copyTree(ctx, filepath.Join(from, d), filepath.Join(to, d), p); err != nil {
			undo()
			if ctx.Err() != nil {
				return nil, nil, ctx.Err()
			}
			return nil, nil, fmt.Errorf("не удалось перенести файлы, всё осталось на прежнем месте: %w", err)
		}
	}
	return func() {
		for _, d := range copied {
			os.RemoveAll(filepath.Join(from, d))
		}
	}, undo, nil
}

func copyTree(ctx context.Context, from, to string, p *progress) error {
	return filepath.WalkDir(from, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		dst := filepath.Join(to, rel)
		switch {
		case e.IsDir():
			return os.MkdirAll(dst, 0o755)
		case e.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(target, dst)
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
		if err != nil {
			return err
		}
		n, err := io.Copy(out, in)
		if err = errors.Join(err, out.Close()); err != nil {
			return err
		}
		p.Done.Add(n)
		return os.Chtimes(dst, info.ModTime(), info.ModTime())
	})
}

// setDataDir switches to another folder, moving what is there when asked.
// An empty path means the launcher's own folder.
func (a *app) setDataDir(picked string, move bool) error {
	if strings.TrimSpace(picked) == "" {
		picked = a.conf
	}
	cur := a.files().root
	var to string
	var err error
	if same(picked, a.conf) || filepath.Clean(picked) == a.conf {
		to = a.conf // has settings in it, but is ours
	} else if to, err = dataRoot(picked, cur); err != nil {
		return err
	}
	if to == cur {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.job != nil {
		cancel()
		return errBusy
	}
	if a.running != "" {
		cancel()
		return errors.New("сначала закройте игру")
	}
	if !move {
		cancel()
		return a.useDataDir(to)
	}
	p := &progress{Stage: "Переношу файлы"}
	a.job = &job{P: p, cancel: cancel}
	go func() {
		defer cancel()
		cleanup, undo, err := moveData(ctx, cur, to, p)
		a.mu.Lock()
		if err == nil {
			if err = a.useDataDir(to); err != nil {
				undo()
			}
		}
		a.mu.Unlock()
		if err == nil {
			cleanup()
		}
		a.mu.Lock()
		a.job = nil
		a.mu.Unlock()
		a.fail(err)
	}()
	return nil
}

// useDataDir is called with the lock held.
func (a *app) useDataDir(dir string) error {
	old := a.settings.DataDir
	a.settings.DataDir = dir
	if dir == a.conf {
		a.settings.DataDir = ""
	}
	if err := a.saveSettings(); err != nil {
		a.settings.DataDir = old
		return err
	}
	a.store.root = dir
	return nil
}

func (a *app) files() store {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.store
}
